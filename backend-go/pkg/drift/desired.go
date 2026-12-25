package drift

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"air-traffic-control/backend/pkg/hostcache"
)

// ErrInvalidBaseline marks parsing or validation failures on desired-state input.
var ErrInvalidBaseline = errors.New("invalid drift baseline")

func bad(reason string) error { return fmt.Errorf("%w: %s", ErrInvalidBaseline, reason) }

// RuleCount returns the number of desired rules in the set.
func (r RuleSet) RuleCount() int {
	return len(r.Packages) + len(r.Services) + len(r.Mounts) + len(r.Sysctls)
}

// ParseBaseline parses desired-state YAML with strict field checks, caps, and non-echoing errors.
func ParseBaseline(raw []byte) (Baseline, error) {
	if len(raw) > MaxYAMLBytes {
		return Baseline{}, bad("YAML exceeds 256 KiB limit")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return Baseline{}, nil
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	var b Baseline
	if err := dec.Decode(&b); err != nil {
		if errors.Is(err, io.EOF) {
			return Baseline{}, nil
		}
		if errors.Is(err, ErrInvalidBaseline) {
			return Baseline{}, err
		}
		if strings.Contains(err.Error(), "not found in type") {
			return Baseline{}, bad("unknown field")
		}
		return Baseline{}, bad("malformed YAML")
	}
	var extra any
	if !errors.Is(dec.Decode(&extra), io.EOF) {
		return Baseline{}, bad("multiple YAML documents are not allowed")
	}
	return b, validateBaseline(&b)
}

// UnmarshalYAML accepts packages as a map (pkg: present|absent) or a list of names/{name,state}.
func (p *PackageRules) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == 0 || (n.Kind == yaml.ScalarNode && n.Tag == "!!null") {
		return nil
	}
	out := PackageRules{}
	switch n.Kind {
	case yaml.MappingNode:
		var m map[string]string
		if n.Decode(&m) != nil {
			return bad("invalid packages map")
		}
		for k, v := range m {
			out[k] = strings.ToLower(strings.TrimSpace(v))
		}
	case yaml.SequenceNode:
		for _, it := range n.Content {
			name, st := it.Value, "present"
			if it.Kind == yaml.MappingNode {
				var m map[string]string
				if it.Decode(&m) != nil {
					return bad("invalid package entry")
				}
				for k := range m {
					if k != "name" && k != "state" {
						return bad("unknown field in package entry")
					}
				}
				name = m["name"]
				if v, ok := m["state"]; ok {
					st = v
				}
			} else if it.Kind != yaml.ScalarNode {
				return bad("invalid package list entry")
			}
			if _, dup := out[name]; dup {
				return bad("duplicate package rule")
			}
			out[name] = strings.ToLower(strings.TrimSpace(st))
		}
	default:
		return bad("packages must be a map or list")
	}
	*p = out
	return nil
}

func validateBaseline(b *Baseline) error {
	if len(b.Hosts) > MaxHosts || len(b.Groups) > MaxHosts {
		return bad("host or group count exceeds 200 limit")
	}
	if err := validateRuleSet(&b.Defaults); err != nil {
		return err
	}
	for _, scope := range []map[string]RuleSet{b.Groups, b.Hosts} {
		for k, rs := range scope {
			if t := strings.TrimSpace(k); t == "" || len(t) > 128 || hasCtrl(t) {
				return bad("invalid host or group key")
			}
			if err := validateRuleSet(&rs); err != nil {
				return err
			}
			scope[k] = rs
			if mergeRuleSets(b.Defaults, rs).RuleCount() > MaxRulesPerHost {
				return bad("rules exceed 500 per host limit")
			}
		}
	}
	return nil
}

func validateRuleSet(rs *RuleSet) error {
	if rs.RuleCount() > MaxRulesPerHost {
		return bad("rules exceed 500 per host limit")
	}
	for k, st := range rs.Packages {
		if !validTok(k) || (st != "present" && st != "absent") {
			return bad("invalid package rule")
		}
	}
	for k, r := range rs.Services {
		st := strings.ToLower(strings.TrimSpace(r.State))
		if !validTok(k) || (st != "" && st != "active" && st != "inactive") || (st == "" && r.Enabled == nil) {
			return bad("invalid service rule")
		}
		rs.Services[k] = ServiceRule{State: st, Enabled: r.Enabled}
	}
	seen := map[string]struct{}{}
	for i, m := range rs.Mounts {
		t, fs := strings.TrimSpace(m.Target), strings.ToLower(strings.TrimSpace(m.FSType))
		if !strings.HasPrefix(t, "/") || hasCtrl(t) || strings.Contains("/"+t+"/", "/../") || (fs != "" && !validTok(fs)) {
			return bad("invalid mount rule")
		}
		target := path.Clean(t)
		if _, dup := seen[target]; dup {
			return bad("duplicate mount target")
		}
		seen[target], rs.Mounts[i] = struct{}{}, MountRule{Target: target, FSType: fs}
	}
	for k, v := range rs.Sysctls {
		val := strings.TrimSpace(v)
		if !validTok(k) || val == "" || hasCtrl(val) {
			return bad("invalid sysctl entry")
		}
		rs.Sysctls[k] = val
	}
	return nil
}

// ResolveHostRules merges defaults < group < host for a cached host record.
func (b Baseline) ResolveHostRules(h hostcache.NodeRecord) (RuleSet, error) {
	sets := []RuleSet{b.Defaults}
	if rs, ok := lookupRuleSet(b.Groups, h.Group); ok {
		sets = append(sets, rs)
	}
	for _, c := range []string{h.Name, h.ID, h.ShortName} {
		if rs, ok := lookupRuleSet(b.Hosts, c); ok {
			sets = append(sets, rs)
			break
		}
	}
	merged := mergeRuleSets(sets...)
	if merged.RuleCount() > MaxRulesPerHost {
		return RuleSet{}, bad("merged rules exceed 500 per host limit")
	}
	return merged, nil
}

func lookupRuleSet(m map[string]RuleSet, key string) (RuleSet, bool) {
	k := strings.TrimSpace(key)
	if k == "" {
		return RuleSet{}, false
	}
	if rs, ok := m[k]; ok {
		return rs, true
	}
	best := ""
	for name := range m {
		if strings.EqualFold(name, k) && (best == "" || name < best) {
			best = name
		}
	}
	return m[best], best != ""
}

func mergeRuleSets(sets ...RuleSet) RuleSet {
	out := RuleSet{Packages: PackageRules{}, Services: map[string]ServiceRule{}, Sysctls: map[string]string{}}
	mounts := map[string]MountRule{}
	for _, s := range sets {
		for k, v := range s.Packages {
			out.Packages[k] = v
		}
		for k, v := range s.Services {
			cur := out.Services[k]
			if v.State != "" {
				cur.State = v.State
			}
			if v.Enabled != nil {
				cp := *v.Enabled
				cur.Enabled = &cp
			}
			out.Services[k] = cur
		}
		for _, m := range s.Mounts {
			mounts[m.Target] = m
		}
		for k, v := range s.Sysctls {
			out.Sysctls[k] = v
		}
	}
	for _, m := range mounts {
		out.Mounts = append(out.Mounts, m)
	}
	sort.Slice(out.Mounts, func(i, j int) bool { return out.Mounts[i].Target < out.Mounts[j].Target })
	return out
}

func hasCtrl(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0
}
func validTok(s string) bool {
	return s != "" && len(s) <= 128 && !hasCtrl(s) && !strings.ContainsAny(s, " \t\r\n")
}
