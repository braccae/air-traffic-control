package drift

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
)

// Evaluate compares cached host state in store against baseline without probing hosts.
func Evaluate(ctx context.Context, store CacheReader, b Baseline, now func() time.Time) (Report, error) {
	if now == nil {
		now = time.Now
	}
	rep := Report{GeneratedAt: now().UTC().Format(time.RFC3339), ReadOnly: true, Hosts: []HostDrift{}, Warnings: []string{}}
	if err := ctx.Err(); err != nil {
		return rep, err
	}
	if b.Defaults.RuleCount() == 0 && len(b.Groups) == 0 && len(b.Hosts) == 0 {
		return rep, nil
	}
	if store == nil {
		return Report{}, fmt.Errorf("host cache store is required")
	}
	hosts, err := store.GetAllHosts()
	if err != nil {
		return Report{}, fmt.Errorf("read hosts: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return Report{}, err
	}
	for _, h := range hosts {
		if err := ctx.Err(); err != nil {
			return Report{}, err
		}
		rules, err := b.ResolveHostRules(h)
		if err != nil {
			return Report{}, err
		}
		if rules.RuleCount() == 0 {
			continue
		}
		hd, err := evalHost(ctx, store, h, rules)
		if err != nil {
			return Report{}, err
		}
		rep.Hosts = append(rep.Hosts, hd)
	}
	sort.Slice(rep.Hosts, func(i, j int) bool {
		if rep.Hosts[i].Hostname != rep.Hosts[j].Hostname {
			return rep.Hosts[i].Hostname < rep.Hosts[j].Hostname
		}
		return rep.Hosts[i].HostID < rep.Hosts[j].HostID
	})
	for _, hd := range rep.Hosts {
		rep.Summary.Hosts++
		rep.Summary.MatchedItems += hd.MatchedCount
		rep.Summary.DriftedItems += hd.DriftedCount
		rep.Summary.UnknownItems += hd.UnknownCount
		switch hd.Status {
		case StatusDrifted:
			rep.Summary.Drifted++
		case StatusUnknown:
			rep.Summary.Unknown++
		default:
			rep.Summary.InSync++
		}
		for _, w := range hd.Warnings {
			rep.Warnings = append(rep.Warnings, hd.Hostname+": "+w)
		}
	}
	rep.Warnings = cleanStrings(rep.Warnings)
	return rep, nil
}

func evalHost(ctx context.Context, store CacheReader, h hostcache.NodeRecord, r RuleSet) (HostDrift, error) {
	hd := HostDrift{HostID: h.ID, Hostname: firstStr(h.Name, h.ShortName, h.ID), Group: strings.TrimSpace(h.Group),
		Items: make([]DriftItem, 0, r.RuleCount()), Warnings: []string{}}
	cats := []struct {
		sec string
		on  bool
		fn  func([]byte, string) ([]DriftItem, string)
	}{
		{"packages", len(r.Packages) > 0, func(b []byte, w string) ([]DriftItem, string) { return evalPackages(r.Packages, b, w) }},
		{"service", len(r.Services) > 0, func(b []byte, w string) ([]DriftItem, string) { return evalServices(r.Services, b, w) }},
		{"disks", len(r.Mounts) > 0, func(b []byte, w string) ([]DriftItem, string) { return evalMounts(r.Mounts, b, w) }},
		{"kernel", len(r.Sysctls) > 0, func(b []byte, w string) ([]DriftItem, string) { return evalSysctls(r.Sysctls, b, w) }},
	}
	for _, c := range cats {
		if !c.on {
			continue
		}
		if err := ctx.Err(); err != nil {
			return HostDrift{}, err
		}
		e, ok, err := store.GetHostSection(h.ID, c.sec)
		if err != nil {
			return HostDrift{}, fmt.Errorf("read %s section: %w", c.sec, err)
		}
		if err := ctx.Err(); err != nil {
			return HostDrift{}, err
		}
		items, warn := c.fn(unwrapSection(e.DataJSON, ok, c.sec))
		hd.Items = append(hd.Items, items...)
		if warn != "" {
			hd.Warnings = append(hd.Warnings, warn)
		}
	}
	sort.Slice(hd.Items, func(i, j int) bool {
		if hd.Items[i].Kind != hd.Items[j].Kind {
			return hd.Items[i].Kind < hd.Items[j].Kind
		}
		return hd.Items[i].Name < hd.Items[j].Name
	})
	hd.Warnings = cleanStrings(hd.Warnings)
	for _, it := range hd.Items {
		switch it.Status {
		case StatusDrifted:
			hd.DriftedCount++
		case StatusUnknown:
			hd.UnknownCount++
		default:
			hd.MatchedCount++
		}
	}
	hd.Status = StatusInSync
	if hd.DriftedCount > 0 {
		hd.Status = StatusDrifted
	} else if hd.UnknownCount > 0 {
		hd.Status = StatusUnknown
	}
	return hd, nil
}

// unwrapSection accepts bare arrays/objects, {"<section>": ...} and {"data": ...} envelopes.
func unwrapSection(raw json.RawMessage, found bool, sec string) ([]byte, string) {
	if !found {
		return nil, sec + " section missing"
	}
	b := bytes.TrimSpace(raw)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		return nil, sec + " section is empty"
	}
	if b[0] == '[' {
		return b, ""
	}
	if b[0] != '{' {
		return nil, "malformed " + sec + " section"
	}
	var env map[string]json.RawMessage
	if json.Unmarshal(b, &env) != nil {
		return nil, "malformed " + sec + " section"
	}
	for _, k := range []string{sec, "data"} {
		if in := bytes.TrimSpace(env[k]); len(in) > 0 && (in[0] == '{' || in[0] == '[') {
			return in, ""
		}
	}
	return b, ""
}

func readList(body []byte, keys ...string) ([]json.RawMessage, bool) {
	if len(body) == 0 {
		return nil, false
	}
	if body[0] == '[' {
		var arr []json.RawMessage
		if json.Unmarshal(body, &arr) != nil {
			return nil, false
		}
		return arr, true
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(body, &obj) != nil {
		return nil, false
	}
	var out []json.RawMessage
	found := false
	for _, k := range keys {
		raw, ok := obj[k]
		if !ok {
			continue
		}
		raw = bytes.TrimSpace(raw)
		if bytes.Equal(raw, []byte("null")) {
			return nil, false
		}
		var arr []json.RawMessage
		if json.Unmarshal(raw, &arr) != nil {
			return nil, false
		}
		out, found = append(out, arr...), true
	}
	return out, found
}

func evalPackages(rules PackageRules, body []byte, warn string) ([]DriftItem, string) {
	var installed map[string]bool
	complete := false
	if warn == "" {
		var meta struct {
			Offline bool
			Success *bool
		}
		if body[0] == '{' && json.Unmarshal(body, &meta) == nil && (meta.Offline || (meta.Success != nil && !*meta.Success)) {
			warn = "packages section reports host offline or failed"
		} else if full, ok := readList(body, "installed", "packages"); !ok && body[0] == '[' {
			warn = "malformed packages section"
		} else {
			part, _ := readList(body, "updates", "layeredPackages", "requested-packages")
			installed, complete = packageNames(append(full, part...)), ok
			if !complete {
				warn = "packages section lacks complete installed inventory"
			}
		}
	}
	items := make([]DriftItem, 0, len(rules))
	for name, want := range rules {
		it := DriftItem{Kind: "package", Name: name, Desired: want, Actual: StatusUnknown, Status: StatusUnknown, Detail: warn}
		if installed != nil {
			if installed[name] {
				it.Actual, it.Status, it.Detail = "present", condStatus(want == "present"), ""
			} else if complete {
				it.Actual, it.Status, it.Detail = "absent", condStatus(want == "absent"), ""
			} else {
				it.Detail = "packages cache contains updates only"
			}
		}
		items = append(items, it)
	}
	return items, warn
}

func packageNames(entries []json.RawMessage) map[string]bool {
	out := map[string]bool{}
	for _, e := range entries {
		var s string
		var o struct{ Name string }
		if json.Unmarshal(e, &s) == nil {
			o.Name = s
		} else {
			_ = json.Unmarshal(e, &o)
		}
		if n := strings.TrimSpace(o.Name); n != "" {
			out[n] = true
		}
	}
	return out
}

type svcEntry struct {
	Unit, Name, Active, State, Scope, UnitFileState string
	Enabled                                         *bool
}

func evalServices(rules map[string]ServiceRule, body []byte, warn string) ([]DriftItem, string) {
	var byUnit map[string]svcEntry
	if warn == "" {
		if entries, ok := readList(body, "services"); !ok {
			warn = "service section missing valid services list"
		} else {
			byUnit, warn = indexServices(entries)
		}
	}
	fmtS := func(st string, en *bool, enStr string) string {
		var p []string
		if st != "" {
			p = append(p, st)
		}
		if en != nil {
			p = append(p, "enabled="+enStr)
		}
		return strings.Join(p, ", ")
	}
	items := make([]DriftItem, 0, len(rules))
	for name, r := range rules {
		desEn := ""
		if r.Enabled != nil {
			desEn = strconv.FormatBool(*r.Enabled)
		}
		it := DriftItem{Kind: "service", Name: name, Desired: fmtS(r.State, r.Enabled, desEn), Actual: StatusUnknown, Status: StatusUnknown, Detail: warn}
		if byUnit != nil {
			u, ex := findService(byUnit, name)
			active, en, hasEn := "inactive", false, true
			if ex {
				active = strings.ToLower(firstStr(u.Active, u.State, StatusUnknown))
				if u.Enabled != nil {
					en = *u.Enabled
				} else if ufs := strings.TrimSpace(u.UnitFileState); ufs != "" {
					en = strings.HasPrefix(strings.ToLower(ufs), "enabled")
				} else {
					hasEn = false
				}
			}
			actSt, enStr := "", strconv.FormatBool(en)
			if r.State != "" {
				actSt = active
				if !ex {
					actSt = "inactive (absent)"
				}
			}
			if ex && !hasEn {
				enStr = StatusUnknown
			}
			it.Actual, it.Detail = fmtS(actSt, r.Enabled, enStr), ""
			drifted := (r.State != "" && active != StatusUnknown && active != r.State) || (r.Enabled != nil && (!ex || hasEn) && en != *r.Enabled)
			unknown := (r.State != "" && active == StatusUnknown) || (r.Enabled != nil && ex && !hasEn)
			if it.Status = condStatus(!drifted); !drifted && unknown {
				it.Status = StatusUnknown
			}
		}
		items = append(items, it)
	}
	return items, warn
}

func findService(byUnit map[string]svcEntry, name string) (svcEntry, bool) {
	if u, ok := byUnit[name]; ok {
		return u, true
	}
	if strings.HasSuffix(name, ".service") {
		u, ok := byUnit[strings.TrimSuffix(name, ".service")]
		return u, ok
	}
	if !strings.Contains(name, ".") {
		u, ok := byUnit[name+".service"]
		return u, ok
	}
	return svcEntry{}, false
}

func indexServices(entries []json.RawMessage) (map[string]svcEntry, string) {
	byUnit, bad := map[string]svcEntry{}, 0
	for _, e := range entries {
		var u svcEntry
		if json.Unmarshal(e, &u) != nil || firstStr(u.Unit, u.Name) == "" {
			bad++
			continue
		}
		u.Unit = firstStr(u.Unit, u.Name)
		isSys := func(s string) bool { return s == "" || strings.EqualFold(s, "system") }
		if prev, has := byUnit[u.Unit]; !has || (isSys(u.Scope) && !isSys(prev.Scope)) {
			byUnit[u.Unit] = u
		}
	}
	if bad == 0 {
		return byUnit, ""
	}
	warn := fmt.Sprintf("service section skipped %d malformed entries", bad)
	if len(byUnit) == 0 {
		return nil, warn
	}
	return byUnit, warn
}

type diskNode struct {
	FSType, MountPoint, Target string
	MountPoints                []string
	Children                   []diskNode
}

func evalMounts(rules []MountRule, body []byte, warn string) ([]DriftItem, string) {
	var mounts map[string]string
	if warn == "" {
		entries, ok := readList(body, "disks", "blockdevices", "mounts")
		if !ok {
			warn = "disks section missing valid disks list"
		} else {
			mounts, warn = indexMounts(entries)
		}
	}
	items := make([]DriftItem, 0, len(rules))
	for _, r := range rules {
		des := "mounted"
		if r.FSType != "" {
			des = "mounted (" + r.FSType + ")"
		}
		it := DriftItem{Kind: "mount", Name: r.Target, Desired: des, Actual: StatusUnknown, Status: StatusUnknown, Detail: warn}
		if mounts != nil {
			it.Detail = ""
			if fs, ok := mounts[r.Target]; !ok {
				it.Actual, it.Status = "unmounted", StatusDrifted
			} else if r.FSType == "" {
				it.Actual, it.Status = "mounted", StatusMatched
				if fs != "" {
					it.Actual = "mounted (" + fs + ")"
				}
			} else if fs == "" {
				it.Actual, it.Status = "mounted (fstype unknown)", StatusUnknown
			} else {
				it.Actual, it.Status = "mounted ("+fs+")", condStatus(strings.EqualFold(fs, r.FSType))
			}
		}
		items = append(items, it)
	}
	return items, warn
}

func indexMounts(entries []json.RawMessage) (map[string]string, string) {
	mounts, bad := map[string]string{}, 0
	var walk func([]diskNode, int)
	walk = func(list []diskNode, depth int) {
		if depth > 16 {
			return
		}
		for _, d := range list {
			fs := strings.ToLower(strings.TrimSpace(d.FSType))
			raws := append(append([]string{d.Target}, d.MountPoints...), strings.Split(d.MountPoint, ",")...)
			for _, raw := range raws {
				t := strings.TrimSpace(raw)
				if !strings.HasPrefix(t, "/") {
					continue
				}
				c := path.Clean(t)
				if cur, ok := mounts[c]; !ok || cur == "" {
					mounts[c] = fs
				}
			}
			walk(d.Children, depth+1)
		}
	}
	for _, e := range entries {
		var d diskNode
		if json.Unmarshal(e, &d) != nil {
			bad++
			continue
		}
		walk([]diskNode{d}, 0)
	}
	if bad == 0 {
		return mounts, ""
	}
	warn := fmt.Sprintf("disks section skipped %d malformed entries", bad)
	if len(mounts) == 0 {
		return nil, warn
	}
	return mounts, warn
}

func evalSysctls(rules map[string]string, body []byte, warn string) ([]DriftItem, string) {
	var actual map[string]string
	if warn == "" {
		actual, warn = decodeSysctls(body)
	}
	items := make([]DriftItem, 0, len(rules))
	for k, want := range rules {
		it := DriftItem{Kind: "sysctl", Name: k, Desired: want, Actual: StatusUnknown, Status: StatusUnknown, Detail: warn}
		if actual != nil {
			val, ex := actual[k]
			if !ex && strings.HasPrefix(k, "kernel.") {
				val, ex = actual[strings.TrimPrefix(k, "kernel.")]
			}
			if !ex {
				it.Detail = "sysctl not present in cached kernel section"
			} else {
				it.Actual, it.Status, it.Detail = val, condStatus(val == want), ""
			}
		}
		items = append(items, it)
	}
	return items, warn
}

func decodeSysctls(body []byte) (map[string]string, string) {
	out := map[string]string{}
	toStr := func(v any) (string, bool) {
		switch v.(type) {
		case string, float64, bool:
			return strings.TrimSpace(fmt.Sprint(v)), true
		}
		return "", false
	}
	if entries, ok := readList(body, "sysctls"); ok {
		for _, e := range entries {
			var it struct {
				Name, Key string
				Value     any
			}
			if json.Unmarshal(e, &it) != nil {
				continue
			}
			k := firstStr(it.Name, it.Key)
			if s, ok := toStr(it.Value); k != "" && ok {
				out[k] = s
			}
		}
	} else if body[0] == '[' {
		return nil, "malformed kernel section"
	} else {
		var p struct {
			Sysctls json.RawMessage
			Tainted *int
		}
		if json.Unmarshal(body, &p) != nil {
			return nil, "malformed kernel section"
		}
		if st := bytes.TrimSpace(p.Sysctls); len(st) > 0 && !bytes.Equal(st, []byte("null")) {
			var m map[string]any
			if st[0] != '{' || json.Unmarshal(st, &m) != nil {
				return nil, "malformed kernel sysctls field"
			}
			for k, v := range m {
				if s, ok := toStr(v); ok {
					out[strings.TrimSpace(k)] = s
				}
			}
		}
		if p.Tainted != nil && out["kernel.tainted"] == "" {
			out["kernel.tainted"] = strconv.Itoa(*p.Tainted)
		}
	}
	if len(out) == 0 {
		return out, "kernel section has no sysctls data"
	}
	return out, ""
}

func condStatus(ok bool) string {
	if ok {
		return StatusMatched
	}
	return StatusDrifted
}

func firstStr(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func cleanStrings(in []string) []string {
	seen, out := map[string]struct{}{}, make([]string, 0, len(in))
	for _, s := range in {
		if v := strings.TrimSpace(s); v != "" {
			if _, dup := seen[v]; !dup {
				seen[v], out = struct{}{}, append(out, v)
			}
		}
	}
	sort.Strings(out)
	return out
}
