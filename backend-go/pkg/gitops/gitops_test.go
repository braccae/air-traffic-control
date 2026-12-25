package gitops

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/drift"
	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/plugin"
)

const manifestHeader = "apiVersion: atc.homelab/v1\nkind: HomelabState\nmetadata:\n  name: lab\n"

func must(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

func fixedNow() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }

func host(id, name, group string) hostcache.NodeRecord {
	return hostcache.NodeRecord{ID: id, Name: name, Group: group}
}

func mustParse(t *testing.T, body string) Manifest {
	t.Helper()
	m, err := ParseManifest([]byte(body))
	must(t, err == nil, "ParseManifest: %v", err)
	return m
}

type fakeCache struct {
	hosts      []hostcache.NodeRecord
	sections   map[string]json.RawMessage
	hostsErr   error
	sectionErr error
	onHosts    func()
	onSection  func()
}

func (c *fakeCache) GetAllHosts() ([]hostcache.NodeRecord, error) {
	if c.onHosts != nil {
		c.onHosts()
	}
	if c.hostsErr != nil {
		return nil, c.hostsErr
	}
	return c.hosts, nil
}

func (c *fakeCache) GetHostSection(hostID, section string) (hostcache.SectionEntry, bool, error) {
	if c.onSection != nil {
		c.onSection()
	}
	if c.sectionErr != nil {
		return hostcache.SectionEntry{}, false, c.sectionErr
	}
	raw, ok := c.sections[hostID+"/"+section]
	if !ok {
		return hostcache.SectionEntry{}, false, nil
	}
	return hostcache.SectionEntry{DataJSON: raw}, true, nil
}

func findItem(t *testing.T, hp HostPlan, kind, name string) drift.DriftItem {
	t.Helper()
	for _, it := range hp.Items {
		if it.Kind == kind && it.Name == name {
			return it
		}
	}
	t.Fatalf("missing item %s/%s in %+v", kind, name, hp.Items)
	return drift.DriftItem{}
}

func findAction(t *testing.T, hp HostPlan, module, name string) plugin.TaskStep {
	t.Helper()
	for _, st := range hp.Actions {
		if st.Module == module && st.Params["name"] == name || st.Module == module && st.Params["path"] == name {
			return st
		}
	}
	t.Fatalf("missing action %s/%s in %+v", module, name, hp.Actions)
	return plugin.TaskStep{}
}

func TestParseManifestAndMerge(t *testing.T) {
	raw := manifestHeader + "defaults:\n  packages: { git: present, telnet: absent }\n  services:\n    sshd: { state: active, enabled: true }\n  mounts:\n    - target: /var/log/\n      fstype: XFS\n  sysctls:\n    vm.swappiness: \"10\"\n  cronSchedules:\n    - name: nightly\n      schedule: \"0 3 * * *\"\n      command: /usr/local/bin/nightly.sh\ngroups:\n  web:\n    packages: { nginx: present }\n    services:\n      sshd: { enabled: false }\n    cronSchedules:\n      - name: nightly\n        schedule: \"0 4 * * *\"\n        command: /usr/local/bin/web.sh\nhosts:\n  Web-1:\n    services:\n      sshd: { state: inactive }\n    packages:\n      - name: htop\n      - curl\n      - name: vim\n        state: absent\n    sysctls:\n      net.ipv4.ip_forward: 1\n    cronSchedules:\n      - name: backup\n        schedule: \"*/5 * * * *\"\n        command: /usr/local/bin/backup.sh\n"
	m := mustParse(t, raw)
	sum := sha256.Sum256([]byte(raw))
	must(t, m.SHA256 == hex.EncodeToString(sum[:]), "digest = %s", m.SHA256)
	m2 := mustParse(t, raw)
	must(t, m.SHA256 == m2.SHA256, "digest not deterministic")
	m3 := mustParse(t, raw+"\n")
	must(t, m.SHA256 != m3.SHA256, "digest ignored content")
	h := host("id-1", "Web-1", "web")
	rs, err := m.ResolveHost(h)
	must(t, err == nil, "ResolveHost: %v", err)
	must(t, rs.Packages["git"] == "present" && rs.Packages["telnet"] == "absent" && rs.Packages["nginx"] == "present" && rs.Packages["htop"] == "present" && rs.Packages["curl"] == "present" && rs.Packages["vim"] == "absent", "merged packages = %+v", rs.Packages)
	sr := rs.Services["sshd"]
	must(t, sr.State == "inactive" && sr.Enabled != nil && !*sr.Enabled, "merged sshd = %+v", sr)
	must(t, len(rs.Mounts) == 1 && rs.Mounts[0].Target == "/var/log" && rs.Mounts[0].FSType == "xfs", "merged mounts = %+v", rs.Mounts)
	must(t, rs.Sysctls["vm.swappiness"] == "10" && rs.Sysctls["net.ipv4.ip_forward"] == "1", "merged sysctls = %+v", rs.Sysctls)
	must(t, len(rs.CronSchedules) == 2 && rs.CronSchedules[0].Name == "backup" && rs.CronSchedules[1].Name == "nightly" && rs.CronSchedules[1].Schedule == "0 4 * * *" && rs.CronSchedules[1].Command == "/usr/local/bin/web.sh", "merged cron = %+v", rs.CronSchedules)
	must(t, rs.RuleCount() == 12, "RuleCount = %d", rs.RuleCount())
	rs2, err := m.ResolveHost(host("id-2", "Unknown", "WEB"))
	must(t, err == nil && rs2.Packages["nginx"] == "present" && rs2.Packages["htop"] == "", "case-insensitive group = %+v, %v", rs2, err)
	rs3, err := m.ResolveHost(host("WEB-1", "Other", ""))
	must(t, err == nil && rs3.Packages["htop"] == "present", "id fallback = %+v, %v", rs3, err)
	rs4, err := m.ResolveHost(host("x", "Web-1", "none"))
	must(t, err == nil && rs4.Packages["htop"] == "present", "name fallback = %+v, %v", rs4, err)
	rm, ok := lookupRuleSet(map[string]RuleSet{"Alpha": {Sysctls: map[string]string{"a": "1"}}, "alpha": {Sysctls: map[string]string{"a": "2"}}}, "ALPHA")
	must(t, ok && rm.Sysctls["a"] == "1", "lookup tie = %+v, %v", rm, ok)
	_, ok = lookupRuleSet(map[string]RuleSet{}, " ")
	must(t, !ok, "empty key matched")
	_, ok = lookupRuleSet(map[string]RuleSet{}, "missing")
	must(t, !ok, "missing key matched")
}

func packageMapWith(n, indent int, prefix string) string {
	var sb strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&sb, "%s%s%03d: present\n", strings.Repeat(" ", indent), prefix, i)
	}
	return sb.String()
}

func packageMap(n int) string { return packageMapWith(n, 4, "p") }

func TestParseManifestNormalizesGroupAndHost(t *testing.T) {
	m := mustParse(t, manifestHeader+"groups:\n  web:\n    services:\n      sshd: { state: \" Active \" }\n    sysctls: { vm.swappiness: \" 10 \" }\nhosts:\n  alpha:\n    services:\n      nginx: { state: \" INACTIVE \" }\n    sysctls: { net.ipv4.ip_forward: \" 1 \" }\n")
	g := m.Groups["web"]
	must(t, g.Services["sshd"].State == "active" && g.Sysctls["vm.swappiness"] == "10", "group not normalized after ParseManifest: %+v", g)
	h := m.Hosts["alpha"]
	must(t, h.Services["nginx"].State == "inactive" && h.Sysctls["net.ipv4.ip_forward"] == "1", "host not normalized after ParseManifest: %+v", h)
	rs, err := m.ResolveHost(host("h1", "alpha", "web"))
	must(t, err == nil && rs.Services["sshd"].State == "active" && rs.Services["nginx"].State == "inactive" && rs.Sysctls["vm.swappiness"] == "10" && rs.Sysctls["net.ipv4.ip_forward"] == "1", "resolved rules not normalized: %+v, %v", rs, err)
}

func TestParseManifestErrors(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"empty", "   \n", "manifest is required"},
		{"missing api", "kind: HomelabState\nmetadata: {name: x}\n", "apiVersion must be"},
		{"wrong api", "apiVersion: v2\nkind: HomelabState\nmetadata: {name: x}\n", "apiVersion must be"},
		{"wrong kind", "apiVersion: atc.homelab/v1\nkind: Other\nmetadata: {name: x}\n", "kind must be"},
		{"missing name", "apiVersion: atc.homelab/v1\nkind: HomelabState\nmetadata: {}\n", "metadata.name is required"},
		{"bad name", "apiVersion: atc.homelab/v1\nkind: HomelabState\nmetadata: {name: \"a\\nb\"}\n", "metadata.name is required"},
		{"long name", "apiVersion: atc.homelab/v1\nkind: HomelabState\nmetadata: {name: " + strings.Repeat("a", 129) + "}\n", "metadata.name is required"},
		{"unknown top", manifestHeader + "TOPSECRET: nope\n", "unknown field"},
		{"unknown nested", manifestHeader + "defaults:\n  TOPSECRET: nope\n", "unknown field"},
		{"unknown cron field", manifestHeader + "defaults:\n  cronSchedules:\n    - {name: a, schedule: b, command: c, TOPSECRET: d}\n", "unknown field"},
		{"malformed", manifestHeader + "defaults: [TOPSECRET\n", "malformed YAML"},
		{"multiple docs", manifestHeader + "defaults: {}\n---\ndefaults: {}\n", "multiple YAML documents"},
		{"bad packages type", manifestHeader + "defaults: {packages: true}\n", "packages must be a map or list"},
		{"bad package entry", manifestHeader + "defaults: {packages: [{name: git, state: [present]}]}\n", "invalid package entry"},
		{"bad package list", manifestHeader + "defaults: {packages: [[git]]}\n", "invalid package list entry"},
		{"bad package state", manifestHeader + "defaults: {packages: {git: maybe}}\n", "invalid package rule"},
		{"unknown package field", manifestHeader + "defaults: {packages: [{name: git, bogus: x}]}\n", "unknown field in package entry"},
		{"duplicate package list", manifestHeader + "defaults: {packages: [git, git]}\n", "duplicate package rule"},
		{"bad package name", manifestHeader + "defaults: {packages: {'bad name': present}}\n", "invalid package rule"},
		{"service empty", manifestHeader + "defaults: {services: {sshd: {}}}\n", "invalid service rule"},
		{"service bad state", manifestHeader + "defaults: {services: {sshd: {state: failed}}}\n", "invalid service rule"},
		{"service bad name", manifestHeader + "defaults: {services: {'bad name': {state: active}}}\n", "invalid service rule"},
		{"mount traversal", manifestHeader + "defaults: {mounts: [{target: /a/../b}]}\n", "invalid mount rule"},
		{"mount relative", manifestHeader + "defaults: {mounts: [{target: var/log}]}\n", "invalid mount rule"},
		{"mount bad fstype", manifestHeader + "defaults: {mounts: [{target: /a, fstype: 'bad type'}]}\n", "invalid mount rule"},
		{"duplicate mount", manifestHeader + "defaults: {mounts: [{target: /a}, {target: /a/}]}\n", "duplicate mount target"},
		{"sysctl empty value", manifestHeader + "defaults: {sysctls: {vm.swappiness: ' '}}\n", "invalid sysctl entry"},
		{"sysctl bad key", manifestHeader + "defaults: {sysctls: {'bad key': 1}}\n", "invalid sysctl entry"},
		{"sysctl ctrl", manifestHeader + "defaults: {sysctls: {vm.swappiness: \"a\\nb\"}}\n", "invalid sysctl entry"},
		{"cron missing name", manifestHeader + "defaults: {cronSchedules: [{schedule: '* * * * *', command: /x}]}\n", "invalid cron schedule"},
		{"cron missing schedule", manifestHeader + "defaults: {cronSchedules: [{name: a, command: /x}]}\n", "invalid cron schedule"},
		{"cron missing command", manifestHeader + "defaults: {cronSchedules: [{name: a, schedule: '* * * * *'}]}\n", "invalid cron schedule"},
		{"cron ctrl", manifestHeader + "defaults: {cronSchedules: [{name: a, schedule: \"* *\\n* * *\", command: /x}]}\n", "invalid cron schedule"},
		{"cron long name", manifestHeader + "defaults: {cronSchedules: [{name: " + strings.Repeat("a", 129) + ", schedule: '* * * * *', command: /x}]}\n", "invalid cron schedule"},
		{"cron long schedule", manifestHeader + "defaults: {cronSchedules: [{name: a, schedule: " + strings.Repeat("a", 129) + ", command: /x}]}\n", "invalid cron schedule"},
		{"cron long command", manifestHeader + "defaults: {cronSchedules: [{name: a, schedule: '* * * * *', command: " + strings.Repeat("a", 2049) + "}]}\n", "invalid cron schedule"},
		{"cron duplicate", manifestHeader + "defaults: {cronSchedules: [{name: a, schedule: '* * * * *', command: /x}, {name: a, schedule: '* * * * *', command: /y}]}\n", "duplicate cron schedule"},
		{"host empty key", manifestHeader + "hosts: { '': {} }\n", "invalid host or group key"},
		{"host long key", manifestHeader + "hosts: { " + strings.Repeat("a", 129) + ": {} }\n", "invalid host or group key"},
		{"host ctrl key", manifestHeader + "hosts: { \"a\\nb\": {} }\n", "invalid host or group key"},
	}
	for _, tc := range cases {
		_, err := ParseManifest([]byte(tc.in))
		must(t, err != nil && errors.Is(err, ErrInvalidManifest), "%s: err = %v", tc.name, err)
		must(t, strings.Contains(err.Error(), tc.want), "%s: err = %q, want %q", tc.name, err.Error(), tc.want)
		must(t, !strings.Contains(err.Error(), "TOPSECRET"), "%s echoed secret: %v", tc.name, err)
	}
	var hosts, groups strings.Builder
	for i := 0; i <= MaxHosts; i++ {
		fmt.Fprintf(&hosts, "  h%d: {}\n", i)
		fmt.Fprintf(&groups, "  g%d: {}\n", i)
	}
	_, err := ParseManifest([]byte(manifestHeader + "hosts:\n" + hosts.String()))
	must(t, err != nil && strings.Contains(err.Error(), "exceeds 200"), "host cap err = %v", err)
	_, err = ParseManifest([]byte(manifestHeader + "groups:\n" + groups.String()))
	must(t, err != nil && strings.Contains(err.Error(), "exceeds 200"), "group cap err = %v", err)
	_, err = ParseManifest([]byte(strings.Repeat("a", MaxManifestBytes+1)))
	must(t, err != nil && strings.Contains(err.Error(), "256 KiB"), "size cap err = %v", err)
	mergeYAML := manifestHeader + "defaults:\n  packages:\n" + packageMap(300) + "groups:\n  g:\n    packages:\n" + packageMapWith(201, 6, "q") + "hosts:\n  alpha: {}\n"
	m := mustParse(t, mergeYAML)
	_, err = m.ResolveHost(host("h1", "alpha", "g"))
	must(t, err != nil && errors.Is(err, ErrInvalidManifest) && strings.Contains(err.Error(), "500"), "merge cap err = %v", err)
}

func planFixture(t *testing.T) (Manifest, *fakeCache) {
	t.Helper()
	m := mustParse(t, manifestHeader+"defaults:\n  packages: { git: present, telnet: absent, vim: present }\n  services:\n    nginx: { state: active, enabled: true }\n    legacy: { state: inactive }\n    enabledonly: { enabled: true }\n  mounts:\n    - target: /data\n      fstype: ext4\n    - target: /raw\n  sysctls:\n    vm.swappiness: \"10\"\n    missing.key: \"1\"\n  cronSchedules:\n    - name: backup\n      schedule: \"0 3 * * *\"\n      command: /usr/bin/backup\n")
	cache := &fakeCache{
		hosts: []hostcache.NodeRecord{host("h2", "beta", ""), host("h1", "alpha", "web")},
		sections: map[string]json.RawMessage{
			"h1/packages": []byte(`{"installed":["git"]}`),
			"h1/service":  []byte(`{"services":[{"unit":"nginx.service","active":"active","enabled":false,"scope":"system"},{"unit":"legacy.service","active":"inactive"},{"unit":"enabledonly.service","active":"active","unitFileState":"disabled"}]}`),
			"h1/disks":    []byte(`{"disks":[{"fstype":"xfs","mountpoint":"/data"}]}`),
			"h1/kernel":   []byte(`{"sysctls":{"vm.swappiness":5}}`),
		},
	}
	return m, cache
}

func TestBuildPlanAndActions(t *testing.T) {
	m, cache := planFixture(t)
	plan, err := BuildPlan(context.Background(), cache, m, fixedNow)
	must(t, err == nil, "BuildPlan: %v", err)
	must(t, plan.GeneratedAt == "2026-01-02T03:04:05Z" && plan.SHA256 == m.SHA256 && plan.ReadOnly && !plan.Apply, "plan meta = %+v", plan)
	must(t, len(plan.Hosts) == 2 && plan.Hosts[0].Hostname == "alpha" && plan.Hosts[1].Hostname == "beta", "host order = %+v", plan.Hosts)
	alpha := plan.Hosts[0]
	must(t, alpha.Status == StatusDrifted && alpha.DriftedCount == 6 && alpha.MatchedCount == 3 && alpha.UnknownCount == 2, "alpha counts = %+v", alpha)
	must(t, findItem(t, alpha, "package", "git").Status == StatusMatched && findItem(t, alpha, "package", "telnet").Status == StatusMatched, "alpha packages")
	must(t, findItem(t, alpha, "package", "vim").Status == StatusDrifted, "alpha vim drift")
	must(t, findItem(t, alpha, "service", "nginx").Status == StatusDrifted && findItem(t, alpha, "service", "legacy").Status == StatusMatched && findItem(t, alpha, "service", "enabledonly").Status == StatusDrifted, "alpha services")
	must(t, findItem(t, alpha, "mount", "/data").Status == StatusDrifted && findItem(t, alpha, "mount", "/raw").Status == StatusDrifted, "alpha mounts")
	must(t, findItem(t, alpha, "sysctl", "vm.swappiness").Status == StatusDrifted && findItem(t, alpha, "sysctl", "missing.key").Status == StatusUnknown, "alpha sysctls")
	cronItem := findItem(t, alpha, "cron", "backup")
	must(t, cronItem.Status == StatusDeclared && cronItem.Actual == StatusUnknown && cronItem.Desired == "0 3 * * * /usr/bin/backup", "cron item = %+v", cronItem)
	must(t, len(alpha.Actions) == 6, "alpha actions = %+v", alpha.Actions)
	pkg := findAction(t, alpha, "ansible.builtin.package", "vim")
	must(t, pkg.Params["state"] == "present", "package action = %+v", pkg)
	svc := findAction(t, alpha, "ansible.builtin.service", "nginx")
	must(t, svc.Params["state"] == "started" && svc.Params["enabled"] == true, "service action = %+v", svc)
	hpMap := HostPlan{Items: []drift.DriftItem{{Kind: "service", Name: "a", Status: StatusDrifted}, {Kind: "service", Name: "b", Status: StatusDrifted}, {Kind: "service", Name: "c", Status: StatusDrifted}}}
	en := false
	buildActions(&hpMap, RuleSet{RuleSet: drift.RuleSet{Services: map[string]drift.ServiceRule{"a": {State: "active"}, "b": {State: "inactive"}, "c": {Enabled: &en}}}})
	must(t, len(hpMap.Actions) == 3 && hpMap.Actions[0].Params["state"] == "started" && hpMap.Actions[1].Params["state"] == "stopped" && hpMap.Actions[2].Params["enabled"] == false, "service state mapping = %+v", hpMap.Actions)
	eo := findAction(t, alpha, "ansible.builtin.service", "enabledonly")
	_, hasState := eo.Params["state"]
	must(t, !hasState && eo.Params["enabled"] == true, "enabled-only service action = %+v", eo)
	mnt := findAction(t, alpha, "ansible.posix.mount", "/data")
	must(t, mnt.Params["state"] == "mounted" && mnt.Params["fstype"] == "ext4", "mount action = %+v", mnt)
	rawMnt := findAction(t, alpha, "ansible.posix.mount", "/raw")
	_, hasFSType := rawMnt.Params["fstype"]
	must(t, !hasFSType, "raw mount action = %+v", rawMnt)
	sys := findAction(t, alpha, "ansible.posix.sysctl", "vm.swappiness")
	must(t, sys.Params["value"] == "10" && sys.Params["state"] == "present" && sys.Params["reload"] == true, "sysctl action = %+v", sys)
	for _, st := range alpha.Actions {
		must(t, !strings.Contains(st.Module, "shell") && !strings.Contains(st.Module, "command"), "forbidden shell module: %+v", st)
		for _, v := range st.Params {
			must(t, fmt.Sprint(v) != "sh -c", "forbidden shell param: %+v", st)
		}
	}
	beta := plan.Hosts[1]
	must(t, beta.Status == StatusUnknown && beta.UnknownCount == 11 && len(beta.Actions) == 0, "beta = %+v", beta)
	must(t, len(plan.Warnings) > 0, "missing warnings")
	must(t, plan.Summary.Hosts == 2 && plan.Summary.Drifted == 1 && plan.Summary.Unknown == 1 && plan.Summary.MatchedItems == 3 && plan.Summary.DriftedItems == 6 && plan.Summary.UnknownItems == 13 && plan.Summary.Actions == 6, "summary = %+v", plan.Summary)
	plan2, err := BuildPlan(context.Background(), cache, m, fixedNow)
	must(t, err == nil, "BuildPlan second: %v", err)
	j1, _ := json.Marshal(plan)
	j2, _ := json.Marshal(plan2)
	must(t, string(j1) == string(j2), "plan not deterministic")
}

func TestBuildPlanEdgeCases(t *testing.T) {
	m, _ := planFixture(t)
	if _, err := BuildPlan(context.Background(), nil, m, nil); err == nil || !strings.Contains(err.Error(), "host cache store is required") {
		t.Fatalf("nil cache err = %v", err)
	}
	if _, err := BuildPlan(context.Background(), &fakeCache{hostsErr: errors.New("boom")}, m, fixedNow); err == nil || !strings.Contains(err.Error(), "read hosts") {
		t.Fatalf("hosts err = %v", err)
	}
	if _, err := BuildPlan(context.Background(), &fakeCache{hosts: []hostcache.NodeRecord{host("h1", "alpha", "")}, sectionErr: errors.New("db down")}, m, fixedNow); err == nil {
		t.Fatal("section error ignored")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := BuildPlan(ctx, &fakeCache{}, m, fixedNow); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled ctx err = %v", err)
	}
	mergeYAML := manifestHeader + "defaults:\n  packages:\n" + packageMap(300) + "groups:\n  g:\n    packages:\n" + packageMapWith(201, 6, "q") + "hosts:\n  alpha: {}\n"
	mergeM := mustParse(t, mergeYAML)
	if _, err := BuildPlan(context.Background(), &fakeCache{hosts: []hostcache.NodeRecord{host("h1", "alpha", "g")}}, mergeM, fixedNow); err == nil || !errors.Is(err, ErrInvalidManifest) {
		t.Fatalf("merge error = %v", err)
	}
	empty := mustParse(t, manifestHeader+"defaults: {}\n")
	plan, err := BuildPlan(context.Background(), &fakeCache{}, empty, fixedNow)
	must(t, err == nil && len(plan.Hosts) == 0 && plan.ReadOnly, "empty plan = %+v, %v", plan, err)
	groupOnly := mustParse(t, manifestHeader+"groups:\n  web:\n    packages: {git: present}\n")
	plan, err = BuildPlan(context.Background(), &fakeCache{hosts: []hostcache.NodeRecord{host("h1", "alpha", "web"), host("h2", "beta", "")}}, groupOnly, fixedNow)
	must(t, err == nil && len(plan.Hosts) == 1 && plan.Hosts[0].HostID == "h1", "group-only plan = %+v, %v", plan, err)
	cronOnly := mustParse(t, manifestHeader+"hosts:\n  alpha:\n    cronSchedules: [{name: b, schedule: '* * * * *', command: /x}]\n")
	plan, err = BuildPlan(context.Background(), &fakeCache{hosts: []hostcache.NodeRecord{host("h1", "alpha", "")}}, cronOnly, fixedNow)
	must(t, err == nil && len(plan.Hosts) == 1 && plan.Hosts[0].HostID == "h1" && plan.Hosts[0].Status == StatusUnknown && len(plan.Hosts[0].Items) == 1, "cron-only plan = %+v, %v", plan, err)
	if _, err := BuildPlan(context.Background(), &fakeCache{onHosts: func() {}}, m, fixedNow); err != nil {
		t.Fatalf("plain plan failed: %v", err)
	}
	hp := HostPlan{Items: []drift.DriftItem{{Kind: "mount", Name: "/missing", Status: StatusDrifted}, {Kind: "sysctl", Name: "x.y", Desired: "42", Status: StatusDrifted}, {Kind: "unknown", Name: "z", Status: StatusDrifted}}}
	buildActions(&hp, RuleSet{})
	must(t, len(hp.Actions) == 2 && hp.Actions[1].Params["value"] == "42", "fallback actions = %+v", hp.Actions)
}

type stageRecorder struct {
	mu      sync.Mutex
	reqs    []StageRequest
	ids     map[string]string
	err     error
	onStage func()
}

func (s *stageRecorder) Stage(ctx context.Context, req StageRequest) (string, error) {
	s.mu.Lock()
	s.reqs = append(s.reqs, req)
	id := "task-" + req.HostID
	if s.ids != nil && s.ids[req.HostID] != "" {
		id = s.ids[req.HostID]
	}
	err, on := s.err, s.onStage
	s.mu.Unlock()
	if on != nil {
		on()
	}
	if err != nil {
		return "", err
	}
	return id, nil
}

func TestReconcileDryRunAndApply(t *testing.T) {
	m, cache := planFixture(t)
	stager := &stageRecorder{}
	r := NewReconciler(cache, stager, fixedNow)
	must(t, r.Cache == cache && r.Stager == stager, "NewReconciler = %+v", r)
	dry, err := r.Reconcile(context.Background(), m, "rev_1", false)
	must(t, err == nil && dry.Mode == ModeDryRun && dry.StagedTasks == 0 && !dry.Plan.Apply && dry.Plan.ReadOnly && dry.Plan.RevisionID == "rev_1" && len(stager.reqs) == 0, "dry run = %+v, err = %v", dry, err)
	applied, err := r.Reconcile(context.Background(), m, "rev_1", true)
	must(t, err == nil, "apply: %v", err)
	must(t, applied.Mode == ModeStaged && applied.Plan.Apply && !applied.Plan.ReadOnly && applied.StagedTasks == 1 && len(applied.StagedTaskIDs) == 1 && applied.StagedTaskIDs[0] == "task-h1", "apply = %+v", applied)
	must(t, len(stager.reqs) == 1 && stager.reqs[0].HostID == "h1" && stager.reqs[0].Hostname == "alpha" && stager.reqs[0].RevisionID == "rev_1" && len(stager.reqs[0].Steps) == 6, "stage request = %+v", stager.reqs)
	must(t, applied.Plan.Hosts[0].StagedTaskID == "task-h1" && applied.Plan.Hosts[1].StagedTaskID == "", "staged ids = %+v", applied.Plan.Hosts)
	nilStager := NewReconciler(cache, nil, fixedNow)
	if _, err := nilStager.Reconcile(context.Background(), m, "rev_1", true); !errors.Is(err, ErrStagerUnavailable) {
		t.Fatalf("nil stager err = %v", err)
	}
	if _, err := nilStager.Reconcile(context.Background(), m, "rev_1", false); err != nil {
		t.Fatalf("nil stager dry run err = %v", err)
	}
	failStager := &stageRecorder{err: errors.New("queue down")}
	if _, err := NewReconciler(cache, failStager, fixedNow).Reconcile(context.Background(), m, "rev_1", true); err == nil {
		t.Fatal("stager error ignored")
	}
	var nilR *Reconciler
	if _, err := nilR.Plan(context.Background(), m); err == nil {
		t.Fatal("nil reconciler plan accepted")
	}
	if _, err := nilR.Reconcile(context.Background(), m, "rev_1", false); err == nil {
		t.Fatal("nil reconciler reconcile accepted")
	}
	var fn StagerFunc = func(ctx context.Context, req StageRequest) (string, error) { return "fn-" + req.HostID, nil }
	if id, err := fn.Stage(context.Background(), StageRequest{HostID: "h1"}); err != nil || id != "fn-h1" {
		t.Fatalf("StagerFunc = %q, %v", id, err)
	}
}

func TestReconcileContextAndErrors(t *testing.T) {
	m, _ := planFixture(t)
	if _, err := NewReconciler(&fakeCache{hostsErr: errors.New("down")}, nil, fixedNow).Reconcile(context.Background(), m, "rev", false); err == nil {
		t.Fatal("plan error ignored")
	}
	ctx, cancel := context.WithCancel(context.Background())
	st := &stageRecorder{onStage: cancel}
	driftM := mustParse(t, manifestHeader+"defaults:\n  packages: { p: present }\nhosts:\n  alpha: {}\n  beta: {}\n")
	driftCache := &fakeCache{hosts: []hostcache.NodeRecord{host("h1", "alpha", ""), host("h2", "beta", "")}, sections: map[string]json.RawMessage{
		"h1/packages": []byte(`[]`),
		"h2/packages": []byte(`[]`),
	}}
	if _, err := NewReconciler(driftCache, st, fixedNow).Reconcile(ctx, driftM, "rev", true); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel during staging err = %v", err)
	}
}

func testStore(t *testing.T) *Store {
	t.Helper()
	st, err := OpenStore(filepath.Join(t.TempDir(), "sub", "gitops.sqlite"), StoreOptions{Now: fixedNow})
	must(t, err == nil, "OpenStore: %v", err)
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestStoreRevisionsAndRuns(t *testing.T) {
	var nilStore *Store
	must(t, nilStore.Close() == nil, "nil Close")
	if _, err := OpenStore(" ", StoreOptions{}); err == nil || !errors.Is(err, ErrValidation) {
		t.Fatalf("empty path err = %v", err)
	}
	filePath := filepath.Join(t.TempDir(), "a-file")
	must(t, os.WriteFile(filePath, []byte("x"), 0o600) == nil, "write temp file")
	if _, err := OpenStore(filepath.Join(filePath, "db.sqlite"), StoreOptions{}); err == nil {
		t.Fatal("mkdir under file should fail")
	}
	st := testStore(t)
	info, err := os.Stat(filepath.Join(filepath.Dir(st.dbPathForTest()), "gitops.sqlite"))
	must(t, err == nil && info.Mode().Perm() == 0o600, "db mode = %v, %v", info, err)
	var journal string
	must(t, st.db.QueryRow("PRAGMA journal_mode").Scan(&journal) == nil && strings.EqualFold(journal, "wal"), "journal mode = %q", journal)
	if _, err := st.LatestRevision(context.Background()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty LatestRevision err = %v", err)
	}
	if _, err := st.AddRevision(context.Background(), Revision{RawYAML: "  "}); !errors.Is(err, ErrValidation) {
		t.Fatalf("empty revision err = %v", err)
	}
	rev1, err := st.AddRevision(context.Background(), Revision{RawYAML: "a: 1\n"})
	must(t, err == nil, "AddRevision: %v", err)
	must(t, rev1.ID != "" && strings.HasPrefix(rev1.ID, "rev_") && rev1.SHA256 == Digest([]byte("a: 1\n")) && rev1.Actor == "api" && rev1.CreatedAt.Equal(fixedNow()), "rev1 = %+v", rev1)
	explicitTime := time.Date(2026, 2, 3, 4, 5, 6, 0, time.FixedZone("X", 3600))
	rev2, err := st.AddRevision(context.Background(), Revision{ID: "rev_fixed", SHA256: "abc", RawYAML: "b: 2\n", Actor: "alice", CreatedAt: explicitTime})
	must(t, err == nil && rev2.ID == "rev_fixed" && rev2.SHA256 == "abc" && rev2.Actor == "alice" && rev2.CreatedAt.Equal(explicitTime.UTC()) && rev2.CreatedAt.Location() == time.UTC, "rev2 = %+v, %v", rev2, err)
	latest, err := st.LatestRevision(context.Background())
	must(t, err == nil && latest.ID == "rev_fixed", "latest = %+v, %v", latest, err)
	all, err := st.ListRevisions(context.Background(), 0)
	must(t, err == nil && len(all) == 2 && all[0].ID == "rev_fixed" && all[1].ID == rev1.ID, "all = %+v, %v", all, err)
	one, err := st.ListRevisions(context.Background(), 1)
	must(t, err == nil && len(one) == 1 && one[0].ID == "rev_fixed", "limited = %+v, %v", one, err)
	if _, err := st.LatestRun(context.Background()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty LatestRun err = %v", err)
	}
	if _, err := st.AddRun(context.Background(), Run{Mode: ModeDryRun}); !errors.Is(err, ErrValidation) {
		t.Fatalf("missing revision run err = %v", err)
	}
	if _, err := st.AddRun(context.Background(), Run{RevisionID: "rev_fixed", Mode: "bogus"}); !errors.Is(err, ErrValidation) {
		t.Fatalf("invalid mode run err = %v", err)
	}
	run1, err := st.AddRun(context.Background(), Run{RevisionID: "rev_fixed", Mode: ModeDryRun, DriftedHosts: 2})
	must(t, err == nil && strings.HasPrefix(run1.ID, "run_") && run1.SummaryJSON == "{}" && run1.CreatedAt.Equal(fixedNow()), "run1 = %+v, %v", run1, err)
	run2Time := explicitTime.Add(time.Minute)
	run2, err := st.AddRun(context.Background(), Run{ID: "run_fixed", RevisionID: "rev_fixed", Mode: ModeStaged, DriftedHosts: 1, StagedTasks: 1, SummaryJSON: `{"x":1}`, CreatedAt: run2Time})
	must(t, err == nil && run2.ID == "run_fixed" && run2.CreatedAt.Equal(run2Time.UTC()) && run2.CreatedAt.Location() == time.UTC, "run2 = %+v, %v", run2, err)
	latestRun, err := st.LatestRun(context.Background())
	must(t, err == nil && latestRun.ID == "run_fixed" && latestRun.StagedTasks == 1 && latestRun.SummaryJSON == `{"x":1}`, "latest run = %+v, %v", latestRun, err)
	_, err = st.db.Exec("DROP TABLE gitops_revisions")
	must(t, err == nil, "drop revisions: %v", err)
	if _, err := st.LatestRevision(context.Background()); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("LatestRevision table error = %v", err)
	}
	if _, err := st.ListRevisions(context.Background(), 0); err == nil {
		t.Fatal("ListRevisions table error ignored")
	}
	if _, err := st.AddRevision(context.Background(), Revision{RawYAML: "x: 1"}); err == nil {
		t.Fatal("AddRevision table error ignored")
	}
	_, err = st.db.Exec("DROP TABLE gitops_runs")
	must(t, err == nil, "drop runs: %v", err)
	if _, err := st.LatestRun(context.Background()); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("LatestRun table error = %v", err)
	}
	if _, err := st.AddRun(context.Background(), Run{RevisionID: "r", Mode: ModeDryRun}); err == nil {
		t.Fatal("AddRun table error ignored")
	}
}

func (s *Store) dbPathForTest() string {
	var seq int
	var name, file string
	_ = s.db.QueryRow("PRAGMA database_list").Scan(&seq, &name, &file)
	return file
}

func TestStoreOpenErrorsAndDefaults(t *testing.T) {
	st, err := OpenStore(":memory:", StoreOptions{})
	must(t, err == nil, "memory store: %v", err)
	defer st.Close()
	rev, err := st.AddRevision(context.Background(), Revision{RawYAML: "k: v\n"})
	must(t, err == nil && !rev.CreatedAt.IsZero(), "memory revision = %+v, %v", rev, err)
	run, err := st.AddRun(context.Background(), Run{RevisionID: rev.ID, Mode: ModeStaged, CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.FixedZone("Y", -3600))})
	must(t, err == nil && run.CreatedAt.Location() == time.UTC, "memory run = %+v, %v", run, err)
}

const apiManifest = manifestHeader + "defaults:\n  packages:\n    git: present\n  services:\n    nginx: {state: active, enabled: true}\n  cronSchedules:\n    - name: backup\n      schedule: \"0 3 * * *\"\n      command: /usr/bin/backup\n"

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

type apiFixture struct {
	store  *Store
	cache  *fakeCache
	stager *stageRecorder
	api    *API
	mux    *http.ServeMux
}

func newAPIFixture(t *testing.T, withStager bool) *apiFixture {
	t.Helper()
	store := testStore(t)
	cache := &fakeCache{hosts: []hostcache.NodeRecord{host("h1", "alpha", "web")}, sections: map[string]json.RawMessage{"h1/packages": []byte(`[]`)}}
	var stager *stageRecorder
	var stagerIface QueueStager
	if withStager {
		stager = &stageRecorder{}
		stagerIface = stager
	}
	api := NewAPI(APIOptions{Store: store, Cache: cache, Stager: stagerIface, Now: fixedNow})
	mux := http.NewServeMux()
	api.Register(mux)
	return &apiFixture{store: store, cache: cache, stager: stager, api: api, mux: mux}
}

func doReq(mux http.Handler, method, path, ct, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func doRawReq(mux http.Handler, method, path, ct string, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, body)
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestHTTPManifestAndReconcileLifecycle(t *testing.T) {
	f := newAPIFixture(t, true)
	cases := []struct {
		method, path string
		status       int
	}{
		{http.MethodGet, "/api/gitops/manifest", http.StatusNotFound},
		{http.MethodGet, "/api/gitops/revisions", http.StatusOK},
		{http.MethodPost, "/api/gitops/plan", http.StatusNotFound},
		{http.MethodPost, "/api/gitops/reconcile", http.StatusNotFound},
		{http.MethodGet, "/api/gitops/status", http.StatusOK},
	}
	for _, tc := range cases {
		rec := doReq(f.mux, tc.method, tc.path, "", "")
		must(t, rec.Code == tc.status, "%s %s = %d %s", tc.method, tc.path, rec.Code, rec.Body.String())
	}
	rec := doReq(f.mux, http.MethodGet, "/api/gitops/status", "", "")
	must(t, strings.Contains(rec.Body.String(), `"configured":false`) && strings.Contains(rec.Body.String(), `"revisionCount":0`), "initial status = %s", rec.Body.String())
	rec = doReq(f.mux, http.MethodPut, "/api/gitops/manifest", "text/plain; charset=utf-8", apiManifest)
	must(t, rec.Code == http.StatusOK, "PUT manifest = %d %s", rec.Code, rec.Body.String())
	var putRes struct {
		Success  bool     `json:"success"`
		Revision Revision `json:"revision"`
		Manifest Manifest `json:"manifest"`
	}
	must(t, json.Unmarshal(rec.Body.Bytes(), &putRes) == nil && putRes.Success && strings.HasPrefix(putRes.Revision.ID, "rev_") && putRes.Revision.SHA256 == Digest([]byte(apiManifest)) && putRes.Revision.Actor == "api" && putRes.Revision.CreatedAt.Equal(fixedNow()) && putRes.Manifest.Metadata.Name == "lab", "PUT response = %+v", putRes)
	rec = doReq(f.mux, http.MethodGet, "/api/gitops/manifest", "", "")
	must(t, rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), `"yaml":`) && strings.Contains(rec.Body.String(), "git: present"), "GET manifest = %d %s", rec.Code, rec.Body.String())
	rawPut := []struct{ ct, body, actor string }{
		{"application/x-yaml", apiManifest, "api"},
		{"text/yaml", apiManifest, "api"},
		{"text/plain", apiManifest, "api"},
		{"", apiManifest, "api"},
		{"application/json; charset=utf-8", `{"yaml":` + fmt.Sprintf("%q", apiManifest) + `,"actor":"alice"}`, "alice"},
		{"application/json", `{"manifest":` + fmt.Sprintf("%q", apiManifest) + `,"actor":"bob"}`, "bob"},
	}
	for _, tc := range rawPut {
		rec = doReq(f.mux, http.MethodPut, "/api/gitops/manifest", tc.ct, tc.body)
		must(t, rec.Code == http.StatusOK, "PUT ct=%q = %d %s", tc.ct, rec.Code, rec.Body.String())
		var rr struct{ Revision Revision }
		_ = json.Unmarshal(rec.Body.Bytes(), &rr)
		must(t, rr.Revision.Actor == tc.actor, "actor = %q, want %q", rr.Revision.Actor, tc.actor)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/gitops/manifest?actor=query", strings.NewReader(apiManifest))
	req.Header.Set("X-ATC-Actor", "header")
	rec = httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	must(t, rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), `"actor":"header"`), "header actor = %d %s", rec.Code, rec.Body.String())
	rec = doReq(f.mux, http.MethodPut, "/api/gitops/manifest?actor=query", "", apiManifest)
	must(t, rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), `"actor":"query"`), "query actor = %d %s", rec.Code, rec.Body.String())
	rec = doReq(f.mux, http.MethodGet, "/api/gitops/revisions", "", "")
	var revs struct {
		Revisions []Revision `json:"revisions"`
		Count     int        `json:"count"`
	}
	must(t, json.Unmarshal(rec.Body.Bytes(), &revs) == nil && revs.Count == 9 && len(revs.Revisions) == 9 && revs.Revisions[0].Actor == "query", "revisions = %d %s", rec.Code, rec.Body.String())
	rec = doReq(f.mux, http.MethodPost, "/api/gitops/plan", "", "")
	must(t, rec.Code == http.StatusOK, "POST plan = %d %s", rec.Code, rec.Body.String())
	var planRes struct {
		Success bool `json:"success"`
		Plan
	}
	must(t, json.Unmarshal(rec.Body.Bytes(), &planRes) == nil && planRes.Success && !planRes.Apply && planRes.ReadOnly && planRes.Summary.Drifted == 1 && len(planRes.Hosts) == 1 && len(planRes.Hosts[0].Actions) == 1, "plan response = %+v", planRes)
	rec = doReq(f.mux, http.MethodPost, "/api/gitops/reconcile", "", "")
	must(t, rec.Code == http.StatusOK, "POST reconcile dry = %d %s", rec.Code, rec.Body.String())
	type reconcileRes struct {
		Success      bool   `json:"success"`
		Mode         string `json:"mode"`
		DriftedHosts int    `json:"driftedHosts"`
		StagedTasks  int    `json:"stagedTasks"`
		Run          Run    `json:"run"`
		Plan         Plan   `json:"plan"`
	}
	var dryRes reconcileRes
	must(t, json.Unmarshal(rec.Body.Bytes(), &dryRes) == nil && dryRes.Success && dryRes.Mode == ModeDryRun && dryRes.DriftedHosts == 1 && dryRes.StagedTasks == 0 && dryRes.Run.Mode == ModeDryRun && !dryRes.Plan.Apply && len(f.stager.reqs) == 0, "dry response = %+v", dryRes)
	rec = doReq(f.mux, http.MethodPost, "/api/gitops/reconcile", "application/json", `{"apply":false}`)
	must(t, rec.Code == http.StatusOK, "POST reconcile apply false = %d %s", rec.Code, rec.Body.String())
	rec = doReq(f.mux, http.MethodPost, "/api/gitops/reconcile", "application/json", `{"apply":true}`)
	must(t, rec.Code == http.StatusOK, "POST reconcile apply true = %d %s", rec.Code, rec.Body.String())
	var applyRes reconcileRes
	must(t, json.Unmarshal(rec.Body.Bytes(), &applyRes) == nil && applyRes.Success && applyRes.Mode == ModeStaged && applyRes.DriftedHosts == 1 && applyRes.StagedTasks == 1 && applyRes.Run.Mode == ModeStaged && applyRes.Run.StagedTasks == 1 && applyRes.Plan.Apply && !applyRes.Plan.ReadOnly && applyRes.Plan.Hosts[0].StagedTaskID != "", "apply response = %+v", applyRes)
	must(t, len(f.stager.reqs) == 1 && f.stager.reqs[0].HostID == "h1" && len(f.stager.reqs[0].Steps) == 1 && f.stager.reqs[0].Steps[0].Module == "ansible.builtin.package", "stager reqs = %+v", f.stager.reqs)
	rec = doReq(f.mux, http.MethodGet, "/api/gitops/status", "", "")
	must(t, rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), `"configured":true`) && strings.Contains(rec.Body.String(), `"latestRun":{`), "status = %d %s", rec.Code, rec.Body.String())
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/api/gitops/manifest"},
		{http.MethodPut, "/api/gitops/revisions"},
		{http.MethodGet, "/api/gitops/plan"},
		{http.MethodGet, "/api/gitops/reconcile"},
		{http.MethodPut, "/api/gitops/status"},
	} {
		rec = doReq(f.mux, tc.method, tc.path, "", "")
		must(t, rec.Code == http.StatusMethodNotAllowed && rec.Header().Get("Allow") != "", "%s %s = %d", tc.method, tc.path, rec.Code)
	}
}

func TestHTTPRejectsInvalidBodies(t *testing.T) {
	f := newAPIFixture(t, true)
	badManifest := []struct{ ct, body string }{
		{"application/xml", apiManifest},
		{"text/plain; bad", apiManifest},
		{"application/json", `{"yaml":`},
		{"application/json", `{"yaml":"x","extra":1}`},
		{"application/json", `{"yaml":"x"} trailing`},
		{"application/json", `{"yaml":""}`},
		{"text/plain", "   "},
		{"text/plain", manifestHeader + "TOPSECRET: x\n"},
		{"text/plain", manifestHeader + "defaults: {packages: {git: maybe}}\n"},
		{"text/plain", strings.Repeat("a", MaxManifestBytes+1)},
	}
	for _, tc := range badManifest {
		rec := doReq(f.mux, http.MethodPut, "/api/gitops/manifest", tc.ct, tc.body)
		must(t, rec.Code == http.StatusBadRequest || rec.Code == http.StatusRequestEntityTooLarge, "PUT ct=%q = %d %s", tc.ct, rec.Code, rec.Body.String())
		must(t, !strings.Contains(rec.Body.String(), "TOPSECRET"), "PUT echoed secret: %s", rec.Body.String())
	}
	rec := doRawReq(f.mux, http.MethodPut, "/api/gitops/manifest", "text/plain", errReader{})
	must(t, rec.Code == http.StatusBadRequest, "PUT read error = %d", rec.Code)
	for _, actor := range []string{strings.Repeat("a", 129), "a%0Ab"} {
		rec = doReq(f.mux, http.MethodPut, "/api/gitops/manifest?actor="+actor, "", apiManifest)
		must(t, rec.Code == http.StatusBadRequest, "bad actor %q = %d %s", actor, rec.Code, rec.Body.String())
	}
	rec = doReq(f.mux, http.MethodPut, "/api/gitops/manifest", "text/plain", apiManifest)
	must(t, rec.Code == http.StatusOK, "PUT valid = %d %s", rec.Code, rec.Body.String())
	badApply := []string{`{"apply":`, `{"apply":true,"TOPSECRET":1}`, `{"apply":true} trailing`, `{"apply":"yes"}`}
	for _, body := range badApply {
		rec = doReq(f.mux, http.MethodPost, "/api/gitops/reconcile", "application/json", body)
		must(t, rec.Code == http.StatusBadRequest, "reconcile body %q = %d %s", body, rec.Code, rec.Body.String())
		must(t, !strings.Contains(rec.Body.String(), "TOPSECRET"), "reconcile echoed secret: %s", rec.Body.String())
	}
	rec = doReq(f.mux, http.MethodPost, "/api/gitops/reconcile", "application/json", strings.Repeat("a", MaxManifestBytes+1))
	must(t, rec.Code == http.StatusRequestEntityTooLarge, "reconcile oversized = %d", rec.Code)
	rec = doRawReq(f.mux, http.MethodPost, "/api/gitops/reconcile", "application/json", errReader{})
	must(t, rec.Code == http.StatusBadRequest, "reconcile read error = %d", rec.Code)
}

func TestHTTPFailClosedAndErrors(t *testing.T) {
	noStore := NewAPI(APIOptions{Cache: &fakeCache{}, Stager: &stageRecorder{}, Now: fixedNow})
	mux := http.NewServeMux()
	noStore.Register(mux)
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/gitops/manifest"},
		{http.MethodPut, "/api/gitops/manifest"},
		{http.MethodGet, "/api/gitops/revisions"},
		{http.MethodPost, "/api/gitops/plan"},
		{http.MethodPost, "/api/gitops/reconcile"},
		{http.MethodGet, "/api/gitops/status"},
	} {
		rec := doReq(mux, tc.method, tc.path, "", "")
		must(t, rec.Code == http.StatusServiceUnavailable, "nil store %s %s = %d %s", tc.method, tc.path, rec.Code, rec.Body.String())
	}
	rec := doReq(mux, http.MethodGet, "/api/gitops/plan", "", "")
	must(t, rec.Code == http.StatusMethodNotAllowed, "nil store wrong method = %d", rec.Code)
	f := newAPIFixture(t, true)
	noCache := NewAPI(APIOptions{Store: f.store, Cache: nil, Stager: f.stager, Now: fixedNow})
	mux = http.NewServeMux()
	noCache.Register(mux)
	rec = doReq(mux, http.MethodPut, "/api/gitops/manifest", "text/plain", apiManifest)
	must(t, rec.Code == http.StatusOK, "PUT no cache = %d", rec.Code)
	for _, tc := range []struct{ method, path string }{{http.MethodGet, "/api/gitops/manifest"}, {http.MethodGet, "/api/gitops/revisions"}, {http.MethodGet, "/api/gitops/status"}} {
		rec = doReq(mux, tc.method, tc.path, "", "")
		must(t, rec.Code == http.StatusOK, "nil cache %s %s = %d", tc.method, tc.path, rec.Code)
	}
	for _, path := range []string{"/api/gitops/plan", "/api/gitops/reconcile"} {
		rec = doReq(mux, http.MethodPost, path, "", "")
		must(t, rec.Code == http.StatusServiceUnavailable, "nil cache %s = %d", path, rec.Code)
	}
	noStager := NewAPI(APIOptions{Store: f.store, Cache: f.cache, Stager: nil, Now: fixedNow})
	mux = http.NewServeMux()
	noStager.Register(mux)
	rec = doReq(mux, http.MethodPost, "/api/gitops/reconcile", "", "")
	must(t, rec.Code == http.StatusOK, "nil stager dry run = %d %s", rec.Code, rec.Body.String())
	rec = doReq(mux, http.MethodPost, "/api/gitops/reconcile", "application/json", `{"apply":true}`)
	must(t, rec.Code == http.StatusServiceUnavailable, "nil stager apply = %d %s", rec.Code, rec.Body.String())
	fBadStage := newAPIFixture(t, true)
	fBadStage.stager.err = errors.New("queue down")
	rec = doReq(fBadStage.mux, http.MethodPut, "/api/gitops/manifest", "text/plain", apiManifest)
	must(t, rec.Code == http.StatusOK, "PUT bad stager = %d", rec.Code)
	rec = doReq(fBadStage.mux, http.MethodPost, "/api/gitops/reconcile", "application/json", `{"apply":true}`)
	must(t, rec.Code == http.StatusInternalServerError, "stager failure = %d %s", rec.Code, rec.Body.String())
	fBadCache := newAPIFixture(t, true)
	fBadCache.cache.hostsErr = errors.New("cache down")
	rec = doReq(fBadCache.mux, http.MethodPut, "/api/gitops/manifest", "text/plain", apiManifest)
	must(t, rec.Code == http.StatusOK, "PUT bad cache = %d", rec.Code)
	for _, path := range []string{"/api/gitops/plan", "/api/gitops/reconcile"} {
		rec = doReq(fBadCache.mux, http.MethodPost, path, "", "")
		must(t, rec.Code == http.StatusInternalServerError, "cache error %s = %d %s", path, rec.Code, rec.Body.String())
	}
	fMerge := newAPIFixture(t, true)
	fMerge.cache.hosts = []hostcache.NodeRecord{host("h1", "alpha", "g")}
	mergeYAML := manifestHeader + "defaults:\n  packages:\n" + packageMap(300) + "groups:\n  g:\n    packages:\n" + packageMapWith(201, 6, "q") + "hosts:\n  alpha: {}\n"
	rec = doReq(fMerge.mux, http.MethodPut, "/api/gitops/manifest", "text/plain", mergeYAML)
	must(t, rec.Code == http.StatusOK, "PUT merge manifest = %d %s", rec.Code, rec.Body.String())
	for _, path := range []string{"/api/gitops/plan", "/api/gitops/reconcile"} {
		rec = doReq(fMerge.mux, http.MethodPost, path, "", "")
		must(t, rec.Code == http.StatusBadRequest && strings.Contains(rec.Body.String(), "invalid gitops manifest"), "merge error %s = %d %s", path, rec.Code, rec.Body.String())
	}
	fCorrupt := newAPIFixture(t, true)
	rec = doReq(fCorrupt.mux, http.MethodPut, "/api/gitops/manifest", "text/plain", apiManifest)
	must(t, rec.Code == http.StatusOK, "PUT corrupt base = %d", rec.Code)
	_, err := fCorrupt.store.db.Exec(`UPDATE gitops_revisions SET raw_yaml='not: [valid'`)
	must(t, err == nil, "corrupt update: %v", err)
	rec = doReq(fCorrupt.mux, http.MethodGet, "/api/gitops/status", "", "")
	must(t, rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), `"manifest":null`), "status corrupt = %d %s", rec.Code, rec.Body.String())
	for _, tc := range []struct{ method, path string }{{http.MethodGet, "/api/gitops/manifest"}, {http.MethodPost, "/api/gitops/plan"}, {http.MethodPost, "/api/gitops/reconcile"}} {
		rec = doReq(fCorrupt.mux, tc.method, tc.path, "", "")
		must(t, rec.Code == http.StatusInternalServerError, "corrupt %s %s = %d %s", tc.method, tc.path, rec.Code, rec.Body.String())
	}
	fRunErr := newAPIFixture(t, true)
	rec = doReq(fRunErr.mux, http.MethodPut, "/api/gitops/manifest", "text/plain", apiManifest)
	must(t, rec.Code == http.StatusOK, "PUT run err base = %d", rec.Code)
	_, err = fRunErr.store.db.Exec(`DROP TABLE gitops_runs`)
	must(t, err == nil, "drop runs: %v", err)
	rec = doReq(fRunErr.mux, http.MethodGet, "/api/gitops/status", "", "")
	must(t, rec.Code == http.StatusInternalServerError, "status run error = %d %s", rec.Code, rec.Body.String())
	fStoreErr := newAPIFixture(t, true)
	_, err = fStoreErr.store.db.Exec(`DROP TABLE gitops_revisions`)
	must(t, err == nil, "drop revisions: %v", err)
	for _, tc := range []struct{ method, path, ct, body string }{
		{http.MethodGet, "/api/gitops/manifest", "", ""},
		{http.MethodPut, "/api/gitops/manifest", "text/plain", apiManifest},
		{http.MethodGet, "/api/gitops/revisions", "", ""},
		{http.MethodPost, "/api/gitops/plan", "", ""},
		{http.MethodPost, "/api/gitops/reconcile", "", ""},
		{http.MethodGet, "/api/gitops/status", "", ""},
	} {
		rec = doReq(fStoreErr.mux, tc.method, tc.path, tc.ct, tc.body)
		must(t, rec.Code == http.StatusInternalServerError, "store error %s %s = %d %s", tc.method, tc.path, rec.Code, rec.Body.String())
	}
	fRace := newAPIFixture(t, true)
	rec = doReq(fRace.mux, http.MethodPut, "/api/gitops/manifest", "text/plain", apiManifest)
	must(t, rec.Code == http.StatusOK, "PUT race base = %d", rec.Code)
	fRace.api.opts.Stager = StagerFunc(func(context.Context, StageRequest) (string, error) { return "", nil })
	fRace.api.rec.Stager = nil
	rec = doReq(fRace.mux, http.MethodPost, "/api/gitops/reconcile", "application/json", `{"apply":true}`)
	must(t, rec.Code == http.StatusServiceUnavailable, "late nil stager = %d %s", rec.Code, rec.Body.String())
	(*API)(nil).Register(http.NewServeMux())
	NewAPI(APIOptions{}).Register(nil)
}

func TestHTTPConcurrentRequests(t *testing.T) {
	f := newAPIFixture(t, true)
	rec := doReq(f.mux, http.MethodPut, "/api/gitops/manifest", "text/plain", apiManifest)
	must(t, rec.Code == http.StatusOK, "PUT = %d", rec.Code)
	var wg sync.WaitGroup
	errs := make(chan string, 32)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			reqs := []struct{ method, path, ct, body string }{
				{http.MethodPost, "/api/gitops/plan", "", ""},
				{http.MethodGet, "/api/gitops/status", "", ""},
				{http.MethodPost, "/api/gitops/reconcile", "application/json", `{"apply":false}`},
				{http.MethodGet, "/api/gitops/revisions", "", ""},
			}
			for _, q := range reqs {
				resp := doReq(f.mux, q.method, q.path, q.ct, q.body)
				if resp.Code != http.StatusOK {
					errs <- fmt.Sprintf("worker %d %s %s = %d %s", i, q.method, q.path, resp.Code, resp.Body.String())
				}
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Fatal(msg)
	}
}

func TestGitOpsNeverProbesHosts(t *testing.T) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	must(t, err == nil, "ReadDir: %v", err)
	checked := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		must(t, err == nil, "parse %s: %v", name, err)
		checked++
		ast.Inspect(f, func(n ast.Node) bool {
			imp, ok := n.(*ast.ImportSpec)
			if !ok {
				return true
			}
			p := strings.Trim(imp.Path.Value, `"`)
			for _, forbidden := range []string{"os/exec", "net", "air-traffic-control/backend/pkg/ssh", "golang.org/x/crypto/ssh"} {
				must(t, p != forbidden, "%s imports %s; gitops must never probe hosts", name, p)
			}
			return true
		})
	}
	must(t, checked > 0, "no non-test Go files checked")
}
