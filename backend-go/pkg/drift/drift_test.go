package drift

import (
	"air-traffic-control/backend/pkg/hostcache"
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func must(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if ok {
		return
	}
	t.Fatalf(format, args...)
}

type fakeStore struct {
	hosts      []hostcache.NodeRecord
	sections   map[string]json.RawMessage
	hostsErr   error
	sectionErr error
	onHosts    func()
	onSection  func()
}

func (s *fakeStore) GetAllHosts() ([]hostcache.NodeRecord, error) {
	if s.onHosts != nil {
		s.onHosts()
	}
	if s.hostsErr != nil {
		return nil, s.hostsErr
	}
	return s.hosts, nil
}
func (s *fakeStore) GetHostSection(hostID, section string) (hostcache.SectionEntry, bool, error) {
	if s.onSection != nil {
		s.onSection()
	}
	if s.sectionErr != nil {
		return hostcache.SectionEntry{}, false, s.sectionErr
	}
	raw, ok := s.sections[hostID+"/"+section]
	if !ok {
		return hostcache.SectionEntry{}, false, nil
	}
	return hostcache.SectionEntry{DataJSON: raw}, true, nil
}
func mustParse(t *testing.T, yml string) Baseline {
	t.Helper()
	b, err := ParseBaseline([]byte(yml))
	must(t, !(err != nil), "ParseBaseline(%q): %v", yml, err)
	return b
}
func fixedNow() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }
func host(id, name, group string) hostcache.NodeRecord {
	return hostcache.NodeRecord{ID: id, Name: name, Group: group}
}
func itemBy(t *testing.T, h HostDrift, kind, name string) DriftItem {
	t.Helper()
	for _, it := range h.Items {
		if it.Kind == kind && it.Name == name {
			return it
		}
	}
	t.Fatalf("missing item %s/%s in %+v", kind, name, h.Items)
	return DriftItem{}
}
func evalOne(t *testing.T, b Baseline, h hostcache.NodeRecord, sections map[string]json.RawMessage) Report {
	t.Helper()
	keyed := map[string]json.RawMessage{}
	for k, v := range sections {
		keyed[h.ID+"/"+k] = v
	}
	rep, err := Evaluate(context.Background(), &fakeStore{hosts: []hostcache.NodeRecord{h}, sections: keyed}, b, fixedNow)
	must(t, !(err != nil), "Evaluate: %v", err)
	return rep
}
func TestParseBaselineValidAndMerge(t *testing.T) {
	b := mustParse(t, `
defaults:
  packages:
    git: present
    telnet: absent
  services:
    sshd: { state: active, enabled: true }
  mounts:
    - target: /var/log/
      fstype: XFS
  sysctls:
    vm.swappiness: "10"
groups:
  web:
    packages:
      nginx: present
    services:
      sshd: { enabled: false }
    mounts:
      - target: /srv
        fstype: ext4
hosts:
  Web-1:
    services:
      sshd: { state: inactive }
    packages:
      - name: htop
      - curl
      - name: vim
        state: absent
    sysctls:
      net.ipv4.ip_forward: 1
`)
	must(t, !(b.Defaults.RuleCount() != 5), "default rule count = %d", b.Defaults.RuleCount())
	h := host("id-1", "Web-1", "web")
	rs, err := b.ResolveHostRules(h)
	must(t, !(err != nil), "ResolveHostRules: %v", err)
	must(t, !(rs.Packages["nginx"] != "present" || rs.Packages["htop"] != "present" || rs.Packages["vim"] != "absent"), "packages = %+v", rs.Packages)
	must(t, !(rs.Services["sshd"].State != "inactive" || rs.Services["sshd"].Enabled == nil || *rs.Services["sshd"].Enabled), "merged service = %+v", rs.Services["sshd"])
	must(t, !(len(rs.Mounts) != 2 || rs.Mounts[0].Target != "/srv" || rs.Mounts[1].Target != "/var/log" || rs.Mounts[1].FSType != "xfs"), "mounts = %+v", rs.Mounts)
	must(t, !(rs.Sysctls["net.ipv4.ip_forward"] != "1" || rs.Sysctls["vm.swappiness"] != "10"), "sysctls = %+v", rs.Sysctls)
	h2 := hostcache.NodeRecord{ID: "Web-1", ShortName: "short", Group: "WEB"}
	rs2, err := b.ResolveHostRules(h2)
	must(t, !(err != nil || rs2.Packages["nginx"] != "present" || rs2.Packages["htop"] != "present"), "case-insensitive resolve = %+v, %v", rs2, err)
	rs3, _ := b.ResolveHostRules(host("x", "Web-1", "WEB"))
	must(t, !(*rs3.Services["sshd"].Enabled || rs3.Services["sshd"].State != "inactive"), "partial merge = %+v", rs3.Services["sshd"])
}
func TestParseBaselineEmptyAndErrors(t *testing.T) {
	for _, in := range []string{"", "  \n", "# only comment\n", "---\n"} {
		b, err := ParseBaseline([]byte(in))
		must(t, !(err != nil || b.Defaults.RuleCount() != 0 || len(b.Hosts) != 0), "ParseBaseline(%q) = %+v, %v", in, b, err)
	}
	cases := []struct{ name, in, want string }{
		{"too large", strings.Repeat("a", MaxYAMLBytes+1), "exceeds 256 KiB"},
		{"unknown top", "secret_token: nope\n", "unknown field"},
		{"unknown nested", "defaults:\n  secret_token: nope\n", "unknown field"},
		{"malformed", "defaults: [secret_token\n", "malformed YAML"},
		{"multiple docs", "defaults: {}\n---\ndefaults: {}\n", "multiple YAML documents"},
		{"bad packages type", "defaults: { packages: true }\n", "packages must be a map or list"},
		{"bad packages map", "defaults: { packages: { git: [present] } }\n", "invalid packages map"},
		{"bad package entry", "defaults: { packages: [{ name: git, state: [present] }] }\n", "invalid package entry"},
		{"unknown package field", "defaults: { packages: [{ name: git, bogus: x }] }\n", "unknown field in package entry"},
		{"bad package list entry", "defaults: { packages: [[git]] }\n", "invalid package list entry"},
		{"duplicate package", "defaults: { packages: [git, git] }\n", "duplicate package rule"},
		{"empty host key", "hosts: { '': {} }\n", "invalid host or group key"},
		{"long host key", "hosts: { " + strings.Repeat("a", 129) + ": {} }\n", "invalid host or group key"},
		{"invalid package state", "defaults: { packages: { git: maybe } }\n", "invalid package rule"},
		{"invalid package name", "defaults: { packages: { 'bad name': present } }\n", "invalid package rule"},
		{"invalid service both", "defaults: { services: { sshd: {} } }\n", "invalid service rule"},
		{"invalid service state", "defaults: { services: { sshd: { state: failed } } }\n", "invalid service rule"},
		{"invalid mount relative", "defaults: { mounts: [{ target: var/log }] }\n", "invalid mount rule"},
		{"invalid mount traversal", "defaults: { mounts: [{ target: /a/../b }] }\n", "invalid mount rule"},
		{"invalid mount fstype", "defaults: { mounts: [{ target: /a, fstype: 'bad type' }] }\n", "invalid mount rule"},
		{"duplicate mount", "defaults: { mounts: [{ target: /a }, { target: /a/ }] }\n", "duplicate mount target"},
		{"invalid sysctl key", "defaults: { sysctls: { 'bad key': 1 } }\n", "invalid sysctl entry"},
		{"empty sysctl value", "defaults: { sysctls: { vm.swappiness: ' ' } }\n", "invalid sysctl entry"},
		{"defaults over cap", "defaults:\n  packages:\n" + packageMap(501), "rules exceed 500"},
		{"group over cap", "defaults:\n  packages:\n" + packageMap(300) + "groups:\n  g:\n    packages:\n" + rulesYAML(201, 6, "q"), "rules exceed 500"},
	}
	for _, tc := range cases {
		_, err := ParseBaseline([]byte(tc.in))
		if err == nil || !errors.Is(err, ErrInvalidBaseline) {
			t.Errorf("%s: err = %v", tc.name, err)
			continue
		}
		must(t, !(!strings.Contains(err.Error(), tc.want)), "%s: err = %q, want %q", tc.name, err, tc.want)
		must(t, !(strings.Contains(err.Error(), "secret_token")), "%s: error echoed input: %v", tc.name, err)
	}
}
func packageMap(n int) string { return rulesYAML(n, 4, "p") }
func rulesYAML(n, indent int, prefix string) string {
	var sb strings.Builder
	pad := strings.Repeat(" ", indent)
	for i := 0; i < n; i++ {
		sb.WriteString(pad + prefix)
		sb.WriteString(strings.Repeat("x", i%3))
		sb.WriteString(string(rune('a' + i%26)))
		sb.WriteString(string(rune('a' + (i/26)%26)))
		sb.WriteString(string(rune('a' + (i/676)%26)))
		sb.WriteString(": present\n")
	}
	return sb.String()
}
func TestParseBaselineCapsAndHostKeys(t *testing.T) {
	_, err := ParseBaseline([]byte("hosts:\n" + hostKeys(MaxHosts+1)))
	must(t, !(err == nil || !strings.Contains(err.Error(), "exceeds 200")), "host cap err = %v", err)
	_, err = ParseBaseline([]byte("groups:\n" + hostKeys(MaxHosts+1)))
	must(t, !(err == nil || !strings.Contains(err.Error(), "exceeds 200")), "group cap err = %v", err)
	_, err = ParseBaseline([]byte("hosts:\n" + hostKeys(1) + "defaults:\n  packages:\n" + packageMap(400) + "groups:\n  g0:\n    packages:\n" + rulesYAML(200, 6, "q")))
	must(t, !(err == nil || !strings.Contains(err.Error(), "rules exceed 500")), "merged group cap err = %v", err)
	b := mustParse(t, "defaults:\n  packages:\n"+packageMap(300)+"groups:\n  g:\n    packages:\n"+rulesYAML(200, 6, "q")+"hosts:\n  web:\n    packages:\n"+rulesYAML(50, 6, "z"))
	_, err = b.ResolveHostRules(host("id", "web", "g"))
	must(t, !(err == nil || !errors.Is(err, ErrInvalidBaseline)), "resolve merge cap err = %v", err)
}
func hostKeys(n int) string {
	var sb strings.Builder
	for i := 0; i < n; i++ {
		sb.WriteString("  h" + string(rune('a'+i%26)) + string(rune('a'+(i/26)%26)) + string(rune('a'+(i/676)%26)) + ": {}\n")
	}
	return sb.String()
}
func TestLookupRuleSet(t *testing.T) {
	m := map[string]RuleSet{
		"Alpha": {Sysctls: map[string]string{"a": "1"}},
		"alpha": {Sysctls: map[string]string{"a": "2"}},
		"Beta":  {},
	}
	rs, ok := lookupRuleSet(m, "ALPHA")
	must(t, !(!ok || rs.Sysctls["a"] != "1"), "case-insensitive lookup = %+v, %v", rs, ok)
	rs, ok = lookupRuleSet(m, "Alpha")
	must(t, !(!ok || rs.Sysctls["a"] != "1"), "exact lookup = %+v, %v", rs, ok)
	if _, ok := lookupRuleSet(m, " "); ok {
		t.Fatal("empty key matched")
	}
	if _, ok := lookupRuleSet(m, "missing"); ok {
		t.Fatal("missing key matched")
	}
}
func TestDesiredPackageForms(t *testing.T) {
	b := mustParse(t, `
defaults:
  packages: null
  services:
    one: { state: ACTIVE }
  sysctls:
    vm.swappiness: " 5 "
hosts:
  h:
    packages:
      git: PRESENT
`)
	rs, err := b.ResolveHostRules(host("h", "h", ""))
	must(t, !(err != nil || rs.Packages["git"] != "present" || rs.Services["one"].State != "active" || rs.Sysctls["vm.swappiness"] != "5"), "rs = %+v, %v", rs, err)
}
func TestEvaluatePackages(t *testing.T) {
	b := mustParse(t, "defaults:\n  packages: { git: present, telnet: absent }\n")
	h := host("h1", "alpha", "")
	rep := evalOne(t, b, h, map[string]json.RawMessage{
		"packages": []byte(`{"installed":["git",{"name":"curl"}]}`),
	})
	hd := rep.Hosts[0]
	it := itemBy(t, hd, "package", "git")
	must(t, !(it.Status != StatusMatched || it.Actual != "present"), "git item = %+v", it)
	it = itemBy(t, hd, "package", "telnet")
	must(t, !(it.Status != StatusMatched || it.Actual != "absent"), "telnet item = %+v", it)
	must(t, !(hd.Status != StatusInSync || rep.Summary.MatchedItems != 2 || rep.Summary.InSync != 1), "report = %+v", rep)
	rep = evalOne(t, b, h, map[string]json.RawMessage{"packages": []byte(`["telnet",{"name":"git"}]`)})
	must(t, !(rep.Hosts[0].DriftedCount != 1 || rep.Hosts[0].Status != StatusDrifted), "bare array = %+v", rep.Hosts[0])
	rep = evalOne(t, b, h, map[string]json.RawMessage{
		"packages": []byte(`{"updates":[{"name":"git"},42]}`),
	})
	it = itemBy(t, rep.Hosts[0], "package", "git")
	must(t, !(it.Status != StatusMatched), "update-present = %+v", it)
	it = itemBy(t, rep.Hosts[0], "package", "telnet")
	must(t, !(it.Status != StatusUnknown || !strings.Contains(it.Detail, "updates only")), "update-absent = %+v", it)
	must(t, !(rep.Hosts[0].Warnings[0] != "packages section lacks complete installed inventory"), "warnings = %+v", rep.Hosts[0].Warnings)
	for _, body := range []string{`{"offline":true}`, `{"success":false}`} {
		rep = evalOne(t, b, h, map[string]json.RawMessage{"packages": []byte(body)})
		must(t, !(rep.Hosts[0].Status != StatusUnknown || !strings.Contains(rep.Hosts[0].Warnings[0], "offline or failed")), "offline body %s => %+v", body, rep.Hosts[0])
	}
	rep = evalOne(t, b, h, map[string]json.RawMessage{"packages": []byte(`[oops`)})
	it = itemBy(t, rep.Hosts[0], "package", "git")
	must(t, !(it.Status != StatusUnknown || !strings.Contains(it.Detail, "malformed")), "malformed = %+v", it)
	rep = evalOne(t, b, h, nil)
	it = itemBy(t, rep.Hosts[0], "package", "git")
	must(t, !(it.Status != StatusUnknown || it.Detail != "packages section missing"), "missing = %+v", it)
	rep = evalOne(t, b, h, map[string]json.RawMessage{
		"packages": []byte(`{"data":{"layeredPackages":["git"],"requested-packages":["curl"]}}`),
	})
	it = itemBy(t, rep.Hosts[0], "package", "git")
	must(t, !(it.Status != StatusMatched), "enveloped layered = %+v", it)
	rep = evalOne(t, b, h, map[string]json.RawMessage{"packages": []byte(`{"success":true}`)})
	must(t, !(rep.Hosts[0].Status != StatusUnknown), "success-only = %+v", rep.Hosts[0])
}
func TestEvaluateServices(t *testing.T) {
	b := mustParse(t, `
defaults:
  services:
    nginx: { state: active, enabled: true }
    cron: { state: active }
    legacy: { state: inactive }
    nodata: { state: active, enabled: false }
    missing: { state: inactive }
`)
	h := host("s1", "svc-host", "")
	rep := evalOne(t, b, h, map[string]json.RawMessage{
		"service": []byte(`{"services":[
			{"unit":"nginx.service","active":"active","enabled":true,"scope":"user"},
			{"unit":"nginx.service","active":"active","enabled":false,"scope":"system"},
			{"name":"cron","state":"active","unitFileState":"enabled"},
			{"unit":"legacy","active":"inactive"},
			{"unit":"nodata","active":"active"},
			{"unit":"","active":"active"},
			"bad"
		]}`),
	})
	hd := rep.Hosts[0]
	it := itemBy(t, hd, "service", "nginx")
	must(t, !(it.Status != StatusDrifted || !strings.Contains(it.Actual, "enabled=false")), "nginx (system scope preferred) = %+v", it)
	it = itemBy(t, hd, "service", "cron")
	must(t, !(it.Status != StatusMatched), "cron = %+v", it)
	it = itemBy(t, hd, "service", "legacy")
	must(t, !(it.Status != StatusMatched), "legacy = %+v", it)
	it = itemBy(t, hd, "service", "nodata")
	must(t, !(it.Status != StatusUnknown || !strings.Contains(it.Actual, "enabled=unknown")), "nodata = %+v", it)
	it = itemBy(t, hd, "service", "missing")
	must(t, !(it.Status != StatusMatched || it.Actual != "inactive (absent)"), "missing = %+v", it)
	must(t, !(len(hd.Warnings) == 0 || !strings.Contains(hd.Warnings[0], "skipped 2 malformed")), "warnings = %+v", hd.Warnings)
	rep = evalOne(t, b, h, map[string]json.RawMessage{"service": []byte(`{"services":[{"nope":1}]}`)})
	it = itemBy(t, rep.Hosts[0], "service", "nginx")
	must(t, !(it.Status != StatusUnknown), "all malformed = %+v", it)
	rep = evalOne(t, b, h, map[string]json.RawMessage{"service": []byte(`{"other":[]}`)})
	must(t, !(!strings.Contains(rep.Hosts[0].Warnings[0], "missing valid services list")), "missing key warnings = %+v", rep.Hosts[0].Warnings)
	rep = evalOne(t, b, h, map[string]json.RawMessage{
		"service": []byte(`[{"unit":"nginx.service","active":"active","enabled":false},{"unit":"cron.service","active":"active"},{"unit":"legacy.service","active":"inactive"},{"unit":"nodata.service","active":"active"},{"unit":"missing.service","active":"inactive"}]`),
	})
	it = itemBy(t, rep.Hosts[0], "service", "nginx")
	must(t, !(it.Status != StatusDrifted), "bare array nginx = %+v", it)
	onlyEnabled := mustParse(t, "defaults:\n  services:\n    a: { enabled: true }\n    b: { enabled: false }\n")
	rep = evalOne(t, onlyEnabled, h, map[string]json.RawMessage{
		"service": []byte(`{"services":[{"unit":"a","active":"active","unitFileState":"enabled"},{"unit":"b","active":"active","unitFileState":"disabled"}]}`),
	})
	must(t, !(itemBy(t, rep.Hosts[0], "service", "a").Status != StatusMatched || itemBy(t, rep.Hosts[0], "service", "b").Status != StatusMatched), "unitFileState = %+v", rep.Hosts[0])
	unk := mustParse(t, "defaults:\n  services:\n    x: { state: active }\n")
	rep = evalOne(t, unk, h, map[string]json.RawMessage{"service": []byte(`{"services":[{"unit":"x"}]}`)})
	must(t, !(itemBy(t, rep.Hosts[0], "service", "x").Status != StatusUnknown), "unknown active = %+v", rep.Hosts[0])
}
func TestEvaluateMounts(t *testing.T) {
	b := mustParse(t, `
defaults:
  mounts:
    - target: /
      fstype: ext4
    - target: /data
    - target: /slow
      fstype: xfs
    - target: /unknownfs
      fstype: ext4
    - target: /gone
`)
	h := host("m1", "mount-host", "")
	rep := evalOne(t, b, h, map[string]json.RawMessage{
		"disks": []byte(`{"disks":[
			{"name":"sda","fstype":"ext4","mountpoint":"/","children":[
				{"name":"sda1","fstype":"xfs","mountpoint":"/data, /extra"},
				{"name":"sda2","fstype":"ext4","mountpoints":["/slow"]},
				{"name":"sda3","mountpoint":"/unknownfs"}
			]},
			{"name":"bad","fstype":123}
		]}`),
	})
	hd := rep.Hosts[0]
	it := itemBy(t, hd, "mount", "/")
	must(t, !(it.Status != StatusMatched), "/ = %+v", it)
	it = itemBy(t, hd, "mount", "/data")
	must(t, !(it.Status != StatusMatched || it.Actual != "mounted (xfs)"), "/data = %+v", it)
	it = itemBy(t, hd, "mount", "/slow")
	must(t, !(it.Status != StatusDrifted), "/slow = %+v", it)
	it = itemBy(t, hd, "mount", "/unknownfs")
	must(t, !(it.Status != StatusUnknown), "/unknownfs = %+v", it)
	it = itemBy(t, hd, "mount", "/gone")
	must(t, !(it.Status != StatusDrifted || it.Actual != "unmounted"), "/gone = %+v", it)
	must(t, !(len(hd.Warnings) == 0 || !strings.Contains(hd.Warnings[0], "skipped 1 malformed")), "warnings = %+v", hd.Warnings)
	// blockdevices/mounts keys and bare array.
	for _, body := range []string{
		`{"blockdevices":[{"fstype":"ext4","mountpoint":"/"}]}`,
		`{"mounts":[{"fstype":"ext4","mountpoint":"/"}]}`,
		`[{"fstype":"ext4","mountpoint":"/"}]`,
	} {
		rep = evalOne(t, b, h, map[string]json.RawMessage{"disks": []byte(body)})
		must(t, !(itemBy(t, rep.Hosts[0], "mount", "/").Status != StatusMatched), "body %s failed", body)
	}
	// Malformed entries only -> unknown, bad list -> unknown.
	rep = evalOne(t, b, h, map[string]json.RawMessage{"disks": []byte(`{"disks":["bad"]}`)})
	it = itemBy(t, rep.Hosts[0], "mount", "/")
	must(t, !(it.Status != StatusUnknown), "all malformed disks = %+v", it)
	rep = evalOne(t, b, h, map[string]json.RawMessage{"disks": []byte(`{"disks":"nope"}`)})
	it = itemBy(t, rep.Hosts[0], "mount", "/")
	must(t, !(it.Status != StatusUnknown || !strings.Contains(it.Detail, "missing valid disks list")), "bad disks list = %+v", it)
}
func TestIndexMountsDepthLimitAndDuplicates(t *testing.T) {
	var node diskNode
	cur := &node
	for i := 0; i < 18; i++ {
		cur.Children = []diskNode{{FSType: "ext4", MountPoint: "/deep"}}
		cur = &cur.Children[0]
	}
	raw, err := json.Marshal(node)
	if err != nil {
		t.Fatal(err)
	}
	mounts, warn := indexMounts([]json.RawMessage{raw})
	must(t, !(warn != "" || len(mounts) == 0), "deep mounts = %+v, %q", mounts, warn)
	// Duplicate mount target with empty fstype first then real fstype, plus ignored relative target.
	entries := []json.RawMessage{
		json.RawMessage(`{"fstype":"","mountpoint":"/dup"}`),
		json.RawMessage(`{"fstype":"ext4","mountpoint":"/dup, relative"}`),
	}
	mounts, warn = indexMounts(entries)
	must(t, !(warn != "" || mounts["/dup"] != "ext4" || len(mounts) != 1), "duplicate mounts = %+v, %q", mounts, warn)
}
func TestEvaluateSysctls(t *testing.T) {
	b := mustParse(t, `
defaults:
  sysctls:
    vm.swappiness: "10"
    kernel.tainted: "0"
    randomize_va_space: "2"
    missing.key: "1"
`)
	h := host("k1", "kernel-host", "")
	rep := evalOne(t, b, h, map[string]json.RawMessage{
		"kernel": []byte(`{"sysctls":{"vm.swappiness":10,"randomize_va_space":2},"tainted":0}`),
	})
	hd := rep.Hosts[0]
	it := itemBy(t, hd, "sysctl", "vm.swappiness")
	must(t, !(it.Status != StatusMatched || it.Actual != "10"), "vm.swappiness = %+v", it)
	it = itemBy(t, hd, "sysctl", "kernel.tainted")
	must(t, !(it.Status != StatusMatched || it.Actual != "0"), "kernel.tainted = %+v", it)
	it = itemBy(t, hd, "sysctl", "randomize_va_space")
	must(t, !(it.Status != StatusMatched), "randomize_va_space = %+v", it)
	it = itemBy(t, hd, "sysctl", "missing.key")
	must(t, !(it.Status != StatusUnknown || !strings.Contains(it.Detail, "not present")), "missing = %+v", it)
	// List shape with Name/Key and mixed scalar types.
	rep = evalOne(t, b, h, map[string]json.RawMessage{
		"kernel": []byte(`{"sysctls":[{"name":"vm.swappiness","value":"10"},{"key":"randomize_va_space","value":true},{"name":"x","value":[]},7]}`),
	})
	must(t, !(itemBy(t, rep.Hosts[0], "sysctl", "vm.swappiness").Status != StatusMatched), "list sysctls = %+v", rep.Hosts[0])
	it = itemBy(t, rep.Hosts[0], "sysctl", "randomize_va_space")
	must(t, !(it.Actual != "true" || it.Status != StatusDrifted), "bool sysctl = %+v", it)
	// Drift on tainted and map key fallback.
	taint := mustParse(t, "defaults:\n  sysctls:\n    kernel.tainted: \"1\"\n")
	rep = evalOne(t, taint, h, map[string]json.RawMessage{"kernel": []byte(`{"tainted":0}`)})
	must(t, !(itemBy(t, rep.Hosts[0], "sysctl", "kernel.tainted").Status != StatusDrifted), "taint = %+v", rep.Hosts[0])
	// Existing sysctl value is not overwritten by tainted.
	rep = evalOne(t, taint, h, map[string]json.RawMessage{"kernel": []byte(`{"sysctls":{"kernel.tainted":1},"tainted":0}`)})
	must(t, !(itemBy(t, rep.Hosts[0], "sysctl", "kernel.tainted").Status != StatusMatched), "tainted merge = %+v", rep.Hosts[0])
	// Malformed shapes and no-data.
	for _, body := range []string{`{"sysctls":"bad"}`, `[not-json`, `{"tainted":"bad"}`, `{"modules":[]}`} {
		rep = evalOne(t, b, h, map[string]json.RawMessage{"kernel": []byte(body)})
		it = itemBy(t, rep.Hosts[0], "sysctl", "vm.swappiness")
		must(t, !(it.Status != StatusUnknown), "kernel body %s => %+v", body, it)
	}
	// Envelope data, malformed kernel object with no sysctls still gives warning.
	rep = evalOne(t, b, h, map[string]json.RawMessage{"kernel": []byte(`{"data":{"sysctls":[{"name":"vm.swappiness","value":"10"}]}}`)})
	must(t, !(itemBy(t, rep.Hosts[0], "sysctl", "vm.swappiness").Status != StatusMatched), "envelope kernel = %+v", rep.Hosts[0])
	// readList rejects null lists.
	if _, ok := readList([]byte(`{"sysctls":null}`), "sysctls"); ok {
		t.Fatal("null list accepted")
	}
}
func TestEvaluateOrderingStatusAndSummary(t *testing.T) {
	b := mustParse(t, `
defaults:
  packages: { git: present }
  services: { cron: { state: active } }
  sysctls: { vm.swappiness: "10" }
hosts:
  same2: { packages: { git: absent } }
  same1: {}
`)
	store := &fakeStore{
		hosts: []hostcache.NodeRecord{
			host("id-b", "beta", "g2"),
			host("id-a2", "alpha", "g1"),
			host("id-a1", "alpha", ""),
			host("id-c", "gamma", ""),
			host("id-same2", "same", ""),
			host("id-same1", "same", ""),
		},
		sections: map[string]json.RawMessage{
			"id-b/packages":     []byte(`["git"]`),
			"id-b/service":      []byte(`{"services":[{"unit":"cron.service","active":"active"}]}`),
			"id-b/kernel":       []byte(`{"sysctls":{"vm.swappiness":10}}`),
			"id-a2/packages":    []byte(`["git"]`),
			"id-a1/packages":    []byte(`[]`),
			"id-c/service":      []byte(`{"services":"bad"}`),
			"id-same1/packages": []byte(`["git"]`),
			"id-same2/packages": []byte(`[]`),
		},
	}
	rep1, err := Evaluate(context.Background(), store, b, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	rep2, err := Evaluate(context.Background(), store, b, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	j1, _ := json.Marshal(rep1)
	j2, _ := json.Marshal(rep2)
	must(t, !(string(j1) != string(j2)), "nondeterministic report:\n%s\n%s", j1, j2)
	must(t, !(rep1.GeneratedAt != "2026-01-02T03:04:05Z" || !rep1.ReadOnly), "metadata = %+v", rep1)
	wantHosts := []string{"alpha/id-a1", "alpha/id-a2", "beta/id-b", "gamma/id-c", "same/id-same1", "same/id-same2"}
	must(t, !(len(rep1.Hosts) != len(wantHosts)), "hosts = %d", len(rep1.Hosts))
	for i, want := range wantHosts {
		got := rep1.Hosts[i].Hostname + "/" + rep1.Hosts[i].HostID
		must(t, !(got != want), "host %d = %s, want %s", i, got, want)
	}
	// gamma has no cached sections: all categories unknown -> host unknown.
	must(t, !(rep1.Hosts[3].Status != StatusUnknown || !strings.Contains(strings.Join(rep1.Hosts[3].Warnings, "|"), "packages section missing")), "gamma = %+v", rep1.Hosts[3])
	// same2 has git absent desired -> drifted.
	must(t, !(rep1.Hosts[5].Status != StatusDrifted), "same2 = %+v", rep1.Hosts[5])
	must(t, !(rep1.Summary.Hosts != 6 || rep1.Summary.Drifted != 2 || rep1.Summary.Unknown != 3 || rep1.Summary.InSync != 1), "summary = %+v", rep1.Summary)
	must(t, !(rep1.Summary.MatchedItems == 0 || rep1.Summary.DriftedItems == 0 || rep1.Summary.UnknownItems == 0), "item summary = %+v", rep1.Summary)
	must(t, !(!strings.HasPrefix(rep1.Warnings[0], "alpha: ") || !strings.Contains(strings.Join(rep1.Warnings, "|"), "gamma: packages section missing")), "flat warnings = %+v", rep1.Warnings)
	// Hostname fallback to ShortName and ID.
	b2 := mustParse(t, "defaults:\n  packages: { git: present }\n")
	rep := evalOne(t, b2, hostcache.NodeRecord{ID: "only-id", ShortName: "short"}, map[string]json.RawMessage{
		"packages": []byte(`["git"]`),
	})
	must(t, !(rep.Hosts[0].Hostname != "short"), "shortname fallback = %+v", rep.Hosts[0])
	rep = evalOne(t, b2, hostcache.NodeRecord{ID: "only-id"}, map[string]json.RawMessage{
		"packages": []byte(`["git"]`),
	})
	must(t, !(rep.Hosts[0].Hostname != "only-id"), "id fallback = %+v", rep.Hosts[0])
}
func TestEvaluateEmptyBaselineAndErrors(t *testing.T) {
	nowCalled := false
	rep, err := Evaluate(context.Background(), nil, Baseline{}, func() time.Time { nowCalled = true; return fixedNow() })
	must(t, !(err != nil || !nowCalled || rep.Hosts == nil || rep.Warnings == nil || !rep.ReadOnly), "empty baseline rep = %+v, err = %v", rep, err)
	b := mustParse(t, "defaults:\n  packages: { git: present }\n")
	if _, err := Evaluate(context.Background(), nil, b, nil); err == nil {
		t.Fatal("nil store accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Evaluate(ctx, &fakeStore{}, b, nil); err == nil {
		t.Fatal("cancelled ctx accepted")
	}
	if _, err := Evaluate(context.Background(), &fakeStore{hostsErr: errors.New("boom")}, b, nil); err == nil {
		t.Fatal("hosts error ignored")
	}
	ctx, cancel = context.WithCancel(context.Background())
	_, err = Evaluate(ctx, &fakeStore{onHosts: cancel}, b, nil)
	must(t, !(!errors.Is(err, context.Canceled)), "cancel during hosts err = %v", err)
	ctx, cancel = context.WithCancel(context.Background())
	_, err = Evaluate(ctx, &fakeStore{hosts: []hostcache.NodeRecord{host("x", "x", "")}, onSection: cancel}, b, nil)
	must(t, !(!errors.Is(err, context.Canceled)), "cancel during section err = %v", err)
	_, err = Evaluate(context.Background(), &fakeStore{hosts: []hostcache.NodeRecord{host("x", "x", "")}, sectionErr: errors.New("db down")}, b, nil)
	if err == nil {
		t.Fatal("section error ignored")
	}
	mergeB := mustParse(t, "defaults:\n  packages:\n"+packageMap(300)+"groups:\n  g:\n    packages:\n"+rulesYAML(200, 6, "q")+"hosts:\n  x:\n    packages:\n"+rulesYAML(50, 6, "z"))
	_, err = Evaluate(context.Background(), &fakeStore{hosts: []hostcache.NodeRecord{host("x", "x", "g")}}, mergeB, nil)
	must(t, !(!errors.Is(err, ErrInvalidBaseline)), "merge error = %v", err)
	// Host with zero resolved rules is skipped.
	onlyHost := mustParse(t, "hosts:\n  other: { packages: { git: present } }\n")
	rep, err = Evaluate(context.Background(), &fakeStore{hosts: []hostcache.NodeRecord{host("x", "x", "")}}, onlyHost, nil)
	must(t, !(err != nil || len(rep.Hosts) != 0), "no-rules host = %+v, %v", rep, err)
}
func TestHelpersAndUnwrap(t *testing.T) {
	if condStatus(true) != StatusMatched || condStatus(false) != StatusDrifted {
		t.Fatal("condStatus")
	}
	if firstStr(" ", "", " x ") != "x" || firstStr(" ", "") != "" {
		t.Fatal("firstStr")
	}
	got := cleanStrings([]string{" b ", "a", "", "a", "b"})
	must(t, !(strings.Join(got, ",") != "a,b"), "cleanStrings = %+v", got)
	cases := []struct {
		raw   string
		found bool
		sec   string
		want  string
		warn  string
	}{
		{`{}`, false, "packages", "", "packages section missing"},
		{`  `, true, "service", "", "service section is empty"},
		{`null`, true, "disks", "", "disks section is empty"},
		{`{"a":1}`, true, "kernel", `{"a":1}`, ""},
		{`not json`, true, "kernel", "", "malformed kernel section"},
		{`[1,2]`, true, "packages", "[1,2]", ""},
		{`{"packages":[1]}`, true, "packages", "[1]", ""},
		{`{"data":{"x":1}}`, true, "packages", `{"x":1}`, ""},
		{`{"data":"x","y":1}`, true, "packages", `{"data":"x","y":1}`, ""},
	}
	for _, tc := range cases {
		got, warn := unwrapSection(json.RawMessage(tc.raw), tc.found, tc.sec)
		must(t, !(string(got) != tc.want || warn != tc.warn), "unwrap %s = %q, %q; want %q, %q", tc.raw, got, warn, tc.want, tc.warn)
	}
	for _, body := range []string{"", "{bad", `{"x":1}`, `{"x":null}`, `{"x":"bad"}`} {
		_, ok := readList([]byte(body), "x")
		must(t, !(ok), "readList(%q) accepted", body)
	}
	arr, ok := readList([]byte(`{"installed":["a"],"packages":[{"name":"b"}]}`), "installed", "packages")
	must(t, !(!ok || len(arr) != 2), "readList concat = %+v, %v", arr, ok)
	if _, ok := readList([]byte(`[bad`), "x"); ok {
		t.Fatal("readList bad array accepted")
	}
	// Direct decoder branches.
	if _, warn := decodeSysctls([]byte(`[1,2]`)); warn == "" {
		t.Fatal("decodeSysctls array should warn")
	}
	if _, warn := decodeSysctls([]byte(`{"sysctls":[{"name":"a","value":null}]}`)); warn == "" {
		t.Fatal("decodeSysctls no values should warn")
	}
}
func TestHTTPAPI(t *testing.T) {
	hosts := []hostcache.NodeRecord{host("h1", "alpha", "")}
	secs := map[string]json.RawMessage{"h1/packages": []byte(`["git"]`)}
	newAPI := func(opts Options) *http.ServeMux {
		if opts.Store == nil {
			opts.Store = &fakeStore{hosts: hosts, sections: secs}
		}
		if opts.Now == nil {
			opts.Now = fixedNow
		}
		mux := http.NewServeMux()
		NewAPI(opts).Register(mux)
		return mux
	}
	do := func(mux *http.ServeMux, method, path, ct, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	yellow := "defaults:\n  packages: { git: present }\n"
	// GET with no baseline and with configured baseline.
	mux := newAPI(Options{})
	rec := do(mux, http.MethodGet, "/api/drift", "", "")
	must(t, !(rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"success":true`)), "GET empty = %d %s", rec.Code, rec.Body.String())
	mux = newAPI(Options{BaselineYAML: []byte(yellow)})
	rec = do(mux, http.MethodGet, "/api/drift", "", "")
	must(t, !(rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"inSync":1`)), "GET baseline = %d %s", rec.Code, rec.Body.String())
	mux = newAPI(Options{LoadBaseline: func(context.Context) ([]byte, error) { return []byte(yellow), nil }})
	rec = do(mux, http.MethodGet, "/api/drift", "", "")
	must(t, !(rec.Code != http.StatusOK), "GET loader = %d %s", rec.Code, rec.Body.String())
	mux = newAPI(Options{LoadBaseline: func(context.Context) ([]byte, error) { return nil, errors.New("nope") }})
	rec = do(mux, http.MethodGet, "/api/drift", "", "")
	must(t, !(rec.Code != http.StatusInternalServerError), "GET loader err = %d %s", rec.Code, rec.Body.String())
	mux = newAPI(Options{BaselineYAML: []byte("secret_token: x\n")})
	rec = do(mux, http.MethodGet, "/api/drift", "", "")
	must(t, !(rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "secret_token")), "GET bad baseline = %d %s", rec.Code, rec.Body.String())
	rec = do(mux, http.MethodPost, "/api/drift", "text/plain", yellow)
	must(t, !(rec.Code != http.StatusMethodNotAllowed), "GET wrong method = %d", rec.Code)
	nilMux := http.NewServeMux()
	NewAPI(Options{Now: fixedNow}).Register(nilMux)
	rec = do(nilMux, http.MethodGet, "/api/drift", "", "")
	must(t, !(rec.Code != http.StatusServiceUnavailable), "GET nil store = %d", rec.Code)
	// POST raw YAML across accepted content types and empty content type.
	mux = newAPI(Options{})
	for _, ct := range []string{"", "application/x-yaml", "text/yaml", "text/plain", "text/yaml; charset=utf-8"} {
		rec = do(mux, http.MethodPost, "/api/drift/evaluate", ct, yellow)
		must(t, !(rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"success":true`)), "POST ct=%q = %d %s", ct, rec.Code, rec.Body.String())
	}
	// POST JSON.
	jsonBody, _ := json.Marshal(map[string]string{"yaml": yellow})
	rec = do(mux, http.MethodPost, "/api/drift/evaluate", "application/json; charset=utf-8", string(jsonBody))
	must(t, !(rec.Code != http.StatusOK), "POST JSON = %d %s", rec.Code, rec.Body.String())
	// POST bad requests.
	badRequests := []struct{ ct, body string }{
		{"application/xml", yellow},
		{"text/plain; bad", yellow},
		{"application/json", `{"yaml":`},
		{"application/json", `{"yaml":"x","extra":1}`},
		{"application/json", `{"yaml":"x"} trailing`},
		{"application/json", `{"yaml":""}`},
		{"text/plain", "   "},
		{"text/plain", "secret_token: x\n"},
		{"text/plain", "defaults: [secret\n"},
	}
	for _, tc := range badRequests {
		rec = do(mux, http.MethodPost, "/api/drift/evaluate", tc.ct, tc.body)
		must(t, !(rec.Code != http.StatusBadRequest), "POST ct=%q body=%q = %d %s", tc.ct, tc.body, rec.Code, rec.Body.String())
		must(t, !(strings.Contains(rec.Body.String(), "secret")), "POST echoed secret: %s", rec.Body.String())
	}
	// Oversized payload -> 413.
	big := strings.Repeat("a", MaxYAMLBytes+1)
	rec = do(mux, http.MethodPost, "/api/drift/evaluate", "text/plain", big)
	must(t, !(rec.Code != http.StatusRequestEntityTooLarge), "POST oversized = %d %s", rec.Code, rec.Body.String())
	// Body read error -> 400.
	req := httptest.NewRequest(http.MethodPost, "/api/drift/evaluate", errReader{})
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	must(t, !(rec.Code != http.StatusBadRequest), "POST read error = %d %s", rec.Code, rec.Body.String())
	// Wrong method and nil store.
	rec = do(mux, http.MethodGet, "/api/drift/evaluate", "", "")
	must(t, !(rec.Code != http.StatusMethodNotAllowed), "POST wrong method = %d", rec.Code)
	rec = do(nilMux, http.MethodPost, "/api/drift/evaluate", "text/plain", yellow)
	must(t, !(rec.Code != http.StatusServiceUnavailable), "POST nil store = %d", rec.Code)
	// Store failures -> 500.
	for _, st := range []*fakeStore{
		{hostsErr: errors.New("db down")},
		{hosts: hosts, sectionErr: errors.New("section down")},
	} {
		mux = newAPI(Options{Store: st})
		rec = do(mux, http.MethodPost, "/api/drift/evaluate", "text/plain", yellow)
		must(t, !(rec.Code != http.StatusInternalServerError), "POST store error = %d %s", rec.Code, rec.Body.String())
	}
	// Merge error during Evaluate -> 400 (ErrInvalidBaseline).
	mergeYAML := "defaults:\n  packages:\n" + packageMap(300) + "groups:\n  g:\n    packages:\n" + rulesYAML(200, 6, "q") + "hosts:\n  alpha:\n    packages:\n" + rulesYAML(50, 6, "z")
	mux = newAPI(Options{Store: &fakeStore{hosts: []hostcache.NodeRecord{host("h1", "alpha", "g")}, sections: secs}})
	rec = do(mux, http.MethodPost, "/api/drift/evaluate", "text/plain", mergeYAML)
	must(t, !(rec.Code != http.StatusBadRequest), "POST merge error = %d %s", rec.Code, rec.Body.String())
	// NewAPI default clock and cloned baseline.
	api := NewAPI(Options{Store: &fakeStore{hosts: hosts, sections: secs}, BaselineYAML: []byte(yellow)})
	must(t, !(api.Now == nil || len(api.BaselineYAML) == 0), "NewAPI defaults = %+v", api)
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }
func TestDriftNeverProbesHosts(t *testing.T) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		must(t, !(err != nil), "parse %s: %v", name, err)
		checked++
		ast.Inspect(f, func(n ast.Node) bool {
			imp, ok := n.(*ast.ImportSpec)
			if !ok {
				return true
			}
			path := strings.Trim(imp.Path.Value, `"`)
			for _, forbidden := range []string{"os/exec", "net", "air-traffic-control/backend/pkg/ssh", "golang.org/x/crypto/ssh"} {
				must(t, !(path == forbidden), "%s imports %s; drift must never probe hosts", name, forbidden)
			}
			return true
		})
	}
	if checked == 0 {
		t.Fatal("no non-test Go files checked")
	}
}

var _ CacheReader = (*fakeStore)(nil)
var _ io.Reader = errReader{}
