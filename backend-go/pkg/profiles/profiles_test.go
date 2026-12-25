package profiles

import (
	"air-traffic-control/backend/pkg/drift"
	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/plugin"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

var _ CacheReader = (*hostcache.Store)(nil)

func must(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}
func fixedNow() time.Time  { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }
func boolPtr(b bool) *bool { return &b }
func newStore(t *testing.T, now func() time.Time) *Store {
	t.Helper()
	s, err := OpenStore(filepath.Join(t.TempDir(), "profiles.sqlite"), now)
	must(t, err == nil, "OpenStore: %v", err)
	t.Cleanup(func() { _ = s.Close() })
	return s
}
func fullProfile(name string) Profile {
	return Profile{Name: name,
		Packages: map[string]string{"git": "present", "telnet": "absent"},
		Services: map[string]drift.ServiceRule{"sshd": {State: "active", Enabled: boolPtr(true)}, "chrony": {State: "inactive", Enabled: boolPtr(false)}},
		Mounts:   []drift.MountRule{{Target: "/var/log/", FSType: "XFS"}, {Target: "/data"}},
		Sysctls:  map[string]string{"vm.swappiness": " 10 ", "net.ipv4.ip_forward": "1"},
	}
}

type fakeCache struct {
	hosts      []hostcache.NodeRecord
	sections   map[string]json.RawMessage
	hostsErr   error
	sectionErr error
}

func (f *fakeCache) GetAllHosts() ([]hostcache.NodeRecord, error) {
	if f.hostsErr != nil {
		return nil, f.hostsErr
	}
	return f.hosts, nil
}
func (f *fakeCache) GetHostSection(id, sec string) (hostcache.SectionEntry, bool, error) {
	if f.sectionErr != nil {
		return hostcache.SectionEntry{}, false, f.sectionErr
	}
	raw, ok := f.sections[id+"/"+sec]
	if !ok {
		return hostcache.SectionEntry{}, false, nil
	}
	return hostcache.SectionEntry{DataJSON: raw}, true, nil
}
func compliantCache(hostID string) *fakeCache {
	return &fakeCache{
		hosts: []hostcache.NodeRecord{{ID: hostID, Name: hostID}},
		sections: map[string]json.RawMessage{
			hostID + "/packages": json.RawMessage(`{"packages":["git"]}`),
			hostID + "/service":  json.RawMessage(`{"service":{"services":[{"unit":"sshd.service","active":"active","enabled":true},{"name":"chrony","state":"inactive","unitFileState":"disabled"}]}}`),
			hostID + "/disks":    json.RawMessage(`{"disks":[{"target":"/var/log","fstype":"xfs"},{"mountpoint":"/data"}]}`),
			hostID + "/kernel":   json.RawMessage(`{"kernel":{"sysctls":{"vm.swappiness":10,"net.ipv4.ip_forward":"1"}}}`),
		},
	}
}

func TestStoreLifecycle(t *testing.T) {
	ctx := context.Background()
	if _, err := OpenStore("   ", nil); !errors.Is(err, ErrValidation) {
		t.Fatalf("empty path error = %v", err)
	}
	if _, err := OpenStore(t.TempDir(), nil); err == nil {
		t.Fatal("expected error opening a directory as database")
	}
	badURI := "file:" + filepath.Join(t.TempDir(), "missing", "db.sqlite") + "?mode=rw"
	if _, err := OpenStore(badURI, nil); err == nil {
		t.Fatal("expected schema error for missing file URI")
	}
	now := fixedNow()
	path := filepath.Join(t.TempDir(), "profiles.sqlite")
	s, err := OpenStore(path, func() time.Time { return now })
	must(t, err == nil, "OpenStore: %v", err)
	info, err := os.Stat(path)
	must(t, err == nil, "stat: %v", err)
	must(t, info.Mode().Perm() == 0o600, "permissions = %o", info.Mode().Perm())
	var journal string
	must(t, s.db.QueryRow(`PRAGMA journal_mode`).Scan(&journal) == nil, "journal query")
	must(t, strings.EqualFold(journal, "wal"), "journal_mode = %q", journal)
	empty, err := s.Create(ctx, Profile{Name: "  empty  "})
	must(t, err == nil, "create empty: %v", err)
	must(t, strings.HasPrefix(empty.ID, "prof_") && empty.Name == "empty" && empty.CreatedAt.Equal(now) && empty.UpdatedAt.Equal(now), "empty = %+v", empty)
	must(t, empty.Packages != nil && empty.Services != nil && empty.Mounts != nil && empty.Sysctls != nil, "nil collections: %+v", empty)
	var rawPk, rawMt string
	must(t, s.db.QueryRow(`SELECT packages, mounts FROM host_profiles WHERE id=?`, empty.ID).Scan(&rawPk, &rawMt) == nil, "raw JSON")
	must(t, rawPk == "{}" && rawMt == "[]", "raw JSON = %q/%q", rawPk, rawMt)
	p, err := s.Create(ctx, fullProfile("  Web  "))
	must(t, err == nil, "create: %v", err)
	must(t, p.Name == "Web" && p.Mounts[0].Target == "/var/log" && p.Mounts[0].FSType == "xfs" && p.Sysctls["vm.swappiness"] == "10", "normalized = %+v", p)
	_, err = s.Create(ctx, Profile{Name: "WEB"})
	must(t, errors.Is(err, ErrConflict), "duplicate name = %v", err)
	list, err := s.List(ctx)
	must(t, err == nil && len(list) == 2 && list[0].Name == "empty" && list[1].Name == "Web", "list = %+v, %v", list, err)
	now = now.Add(time.Hour)
	updated, err := s.Update(ctx, p.ID, Profile{Name: "web-updated", Packages: map[string]string{"curl": "present"}})
	must(t, err == nil && updated.Name == "web-updated" && updated.Packages["curl"] == "present" && updated.UpdatedAt.Equal(now) && updated.CreatedAt.Equal(fixedNow()), "updated = %+v, %v", updated, err)
	_, err = s.Update(ctx, empty.ID, Profile{Name: "web-updated"})
	must(t, errors.Is(err, ErrConflict), "update duplicate = %v", err)
	_, err = s.Update(ctx, "missing", Profile{Name: "x"})
	must(t, errors.Is(err, ErrNotFound), "update missing = %v", err)
	_, err = s.Get(ctx, "missing")
	must(t, errors.Is(err, ErrNotFound), "get missing = %v", err)
	_, err = s.Get(ctx, "   ")
	must(t, errors.Is(err, ErrNotFound), "get blank = %v", err)
	if err := s.Delete(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete missing = %v", err)
	}
	must(t, s.Delete(ctx, empty.ID) == nil, "delete failed")
	must(t, s.Close() == nil, "close failed")
	mem, err := OpenStore(":memory:", nil)
	must(t, err == nil, "memory store: %v", err)
	defer mem.Close()
	list, err = mem.List(ctx)
	must(t, err == nil && len(list) == 0, "memory list = %v, %v", list, err)
}

func TestStoreValidationAndAssignments(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, fixedNow)
	bad := []Profile{
		{Name: ""}, {Name: strings.Repeat("a", 129)}, {Name: "bad name"},
		{Name: "ok", Description: strings.Repeat("d", 1025)}, {Name: "ok", Description: "bad\x01"},
		{Name: "ok", Packages: map[string]string{"bad pkg": "present"}}, {Name: "ok", Packages: map[string]string{"git": "latest"}},
		{Name: "ok", Services: map[string]drift.ServiceRule{"bad pkg": {State: "active"}}}, {Name: "ok", Services: map[string]drift.ServiceRule{"sshd": {State: "running"}}},
		{Name: "ok", Mounts: []drift.MountRule{{Target: "var/log"}}}, {Name: "ok", Mounts: []drift.MountRule{{Target: "/../etc"}}},
		{Name: "ok", Mounts: []drift.MountRule{{Target: "/data", FSType: "bad fs"}}}, {Name: "ok", Mounts: []drift.MountRule{{Target: "/data\x02"}}},
		{Name: "ok", Sysctls: map[string]string{"bad key": "1"}}, {Name: "ok", Sysctls: map[string]string{"vm.swappiness": "   "}},
		{Name: "ok", Sysctls: map[string]string{"vm.swappiness": strings.Repeat("1", 129)}}, {Name: "ok", Sysctls: map[string]string{"vm.swappiness": "1\x01"}},
		{Name: "ok", Mounts: []drift.MountRule{{Target: "/x"}, {Target: "/x/"}}, Packages: map[string]string{"git": "present"}},
	}
	for i, in := range bad {
		_, err := s.Create(ctx, in)
		if i == len(bad)-1 {
			must(t, err == nil, "duplicate mount target should be accepted: %v", err)
			continue
		}
		must(t, errors.Is(err, ErrValidation), "case %d error = %v", i, err)
		must(t, !strings.Contains(err.Error(), "bad name") && !strings.Contains(err.Error(), "bad pkg"), "case %d echoed input: %v", i, err)
	}
	p1, err := s.Create(ctx, fullProfile("p1"))
	must(t, err == nil, "create p1: %v", err)
	p2, err := s.Create(ctx, Profile{Name: "p2", Packages: map[string]string{"git": "present"}})
	must(t, err == nil, "create p2: %v", err)
	_, err = s.AssignHost(ctx, p1.ID, "bad host")
	must(t, errors.Is(err, ErrValidation), "assign invalid host = %v", err)
	_, err = s.AssignHost(ctx, "missing", "h1")
	must(t, errors.Is(err, ErrNotFound), "assign missing profile = %v", err)
	as, err := s.AssignHost(ctx, p1.ID, "h1")
	must(t, err == nil && as.ProfileID == p1.ID && as.HostID == "h1" && as.AssignedAt.Equal(fixedNow()), "assign = %+v, %v", as, err)
	_, err = s.AssignHost(ctx, p1.ID, "h1")
	must(t, errors.Is(err, ErrConflict), "duplicate assign = %v", err)
	_, err = s.AssignHost(ctx, p1.ID, "h2")
	must(t, err == nil, "assign p1 h2 = %v", err)
	_, err = s.AssignHost(ctx, p2.ID, "h1")
	must(t, err == nil, "assign p2 h1 = %v", err)
	assignments, err := s.ListAssignments(ctx)
	must(t, err == nil && len(assignments) == 3, "assignments = %+v, %v", assignments, err)
	want := []Assignment{assignments[0], assignments[1], assignments[2]}
	sort.Slice(want, func(i, j int) bool {
		if want[i].ProfileID != want[j].ProfileID {
			return want[i].ProfileID < want[j].ProfileID
		}
		return want[i].HostID < want[j].HostID
	})
	must(t, reflect.DeepEqual(assignments, want), "assignment order not deterministic: %+v", assignments)
	if err := s.UnassignHost(ctx, p1.ID, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unassign missing = %v", err)
	}
	must(t, s.UnassignHost(ctx, p1.ID, "h1") == nil, "unassign failed")
	assignments, err = s.ListAssignments(ctx)
	must(t, err == nil && len(assignments) == 2, "assignments after unassign = %+v, %v", assignments, err)
	must(t, s.Delete(ctx, p2.ID) == nil, "delete p2 failed")
	assignments, err = s.ListAssignments(ctx)
	must(t, err == nil && len(assignments) == 1 && assignments[0].ProfileID == p1.ID && assignments[0].HostID == "h2", "assignments after delete = %+v, %v", assignments, err)
}

func TestStoreCorruptionAndClosedPaths(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, fixedNow)
	_, err := s.db.ExecContext(ctx, `INSERT INTO host_profiles (id,name,description,packages,services,mounts,sysctls,createdAt,updatedAt) VALUES ('bad','bad','','not-json','{}','[]','{}',1,1)`)
	must(t, err == nil, "insert corrupt: %v", err)
	_, err = s.Get(ctx, "bad")
	must(t, err != nil && !errors.Is(err, ErrNotFound), "corrupt get = %v", err)
	_, err = s.List(ctx)
	must(t, err != nil, "corrupt list = %v", err)
	s2 := newStore(t, fixedNow)
	p, err := s2.Create(ctx, fullProfile("closed"))
	must(t, err == nil, "create: %v", err)
	_, err = s2.AssignHost(ctx, p.ID, "h1")
	must(t, err == nil, "assign: %v", err)
	must(t, s2.Close() == nil, "close: %v", err)
	_, err = s2.Create(ctx, Profile{Name: "x"})
	must(t, err != nil, "create on closed store")
	_, err = s2.Get(ctx, p.ID)
	must(t, err != nil, "get on closed store")
	_, err = s2.List(ctx)
	must(t, err != nil, "list on closed store")
	_, err = s2.Update(ctx, p.ID, Profile{Name: "y"})
	must(t, err != nil, "update on closed store")
	must(t, s2.Delete(ctx, p.ID) != nil, "delete on closed store")
	_, err = s2.AssignHost(ctx, p.ID, "h2")
	must(t, err != nil, "assign on closed store")
	must(t, s2.UnassignHost(ctx, p.ID, "h1") != nil, "unassign on closed store")
	_, err = s2.ListAssignments(ctx)
	must(t, err != nil, "list assignments on closed store")
}

func TestComplianceEvaluation(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, fixedNow)
	pFull, err := s.Create(ctx, fullProfile("base"))
	must(t, err == nil, "create full: %v", err)
	pEmpty, err := s.Create(ctx, Profile{Name: "empty"})
	must(t, err == nil, "create empty: %v", err)
	for _, id := range []string{"h1", "h2", "h3"} {
		_, err = s.AssignHost(ctx, pFull.ID, id)
		must(t, err == nil, "assign %s: %v", id, err)
	}
	_, err = s.AssignHost(ctx, pEmpty.ID, "h4")
	must(t, err == nil, "assign h4: %v", err)
	cache := compliantCache("h1")
	cache.hosts = []hostcache.NodeRecord{{ID: "h1"}, {ID: "h2"}, {ID: "h3"}, {ID: "h4"}}
	cache.sections["h2/packages"] = json.RawMessage(`["curl"]`)
	cache.sections["h2/service"] = json.RawMessage(`[{"name":"sshd","active":"inactive","enabled":false}]`)
	cache.sections["h2/disks"] = json.RawMessage(`[{"mountPoint":"/var/log","fstype":"ext4"}]`)
	cache.sections["h2/kernel"] = json.RawMessage(`{"sysctls":{"vm.swappiness":"60","net.ipv4.ip_forward":"1"}}`)
	cache.sections["h3/packages"] = json.RawMessage(`{bad`)
	rep, err := EvaluateCompliance(ctx, s, cache, fixedNow)
	must(t, err == nil, "EvaluateCompliance: %v", err)
	must(t, rep.GeneratedAt == "2026-01-02T03:04:05Z", "generatedAt = %q", rep.GeneratedAt)
	must(t, rep.Summary == (ComplianceSummary{Hosts: 4, Compliant: 2, Drifted: 1, Unknown: 1}), "summary = %+v", rep.Summary)
	must(t, len(rep.Hosts) == 4 && rep.Hosts[0].HostID == "h1" && rep.Hosts[1].HostID == "h2" && rep.Hosts[2].HostID == "h3" && rep.Hosts[3].HostID == "h4", "host order = %+v", rep.Hosts)
	h1, h2, h3, h4 := rep.Hosts[0], rep.Hosts[1], rep.Hosts[2], rep.Hosts[3]
	must(t, h1.Status == StatusCompliant && h1.ProfileID == pFull.ID && len(h1.Warnings) == 0 && len(h1.Items) == 8, "h1 = %+v", h1)
	for _, it := range h1.Items {
		must(t, it.Status == StatusCompliant, "h1 item = %+v", it)
	}
	must(t, h2.Status == StatusDrifted && h2.DriftedCount > 0, "h2 = %+v", h2)
	foundDrift := map[string]bool{}
	for _, it := range h2.Items {
		if it.Status == StatusDrifted {
			foundDrift[it.Kind+"/"+it.Name] = true
		}
	}
	for _, key := range []string{"package/git", "service/sshd", "mount//var/log", "mount//data", "sysctl/vm.swappiness"} {
		must(t, foundDrift[key], "missing drifted item %s in %+v", key, h2.Items)
	}
	must(t, h3.Status == StatusUnknown && len(h3.Warnings) > 0 && h3.UnknownCount == 8, "h3 = %+v", h3)
	must(t, h4.Status == StatusCompliant && len(h4.Items) == 0 && h4.ProfileID == pEmpty.ID, "h4 = %+v", h4)
	rep2, err := EvaluateCompliance(ctx, s, cache, fixedNow)
	must(t, err == nil && reflect.DeepEqual(rep, rep2), "evaluation not deterministic")
}

func TestComplianceErrorsAndDefaults(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, nil)
	p, err := s.Create(ctx, fullProfile("p"))
	must(t, err == nil, "create: %v", err)
	_, err = s.AssignHost(ctx, p.ID, "h1")
	must(t, err == nil, "assign: %v", err)
	rep, err := EvaluateCompliance(ctx, s, &fakeCache{hosts: []hostcache.NodeRecord{{ID: "h1"}}}, nil)
	must(t, err == nil && rep.GeneratedAt != "" && rep.Summary.Unknown == 1, "default now = %+v, %v", rep, err)
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	_, err = EvaluateCompliance(cctx, s, &fakeCache{}, fixedNow)
	must(t, errors.Is(err, context.Canceled), "canceled = %v", err)
	_, err = EvaluateCompliance(ctx, s, &fakeCache{hostsErr: errors.New("boom")}, fixedNow)
	must(t, err != nil, "hosts error should fail")
	_, err = EvaluateCompliance(ctx, s, &fakeCache{hosts: []hostcache.NodeRecord{{ID: "h1"}}, sectionErr: errors.New("boom")}, fixedNow)
	must(t, err != nil, "section error should fail")
	must(t, s.Close() == nil, "close")
	_, err = EvaluateCompliance(ctx, s, &fakeCache{}, fixedNow)
	must(t, err != nil, "closed store should fail")
	s2 := newStore(t, fixedNow)
	p2, err := s2.Create(ctx, fullProfile("p2"))
	must(t, err == nil, "create p2: %v", err)
	_, err = s2.db.ExecContext(ctx, `PRAGMA foreign_keys=OFF`)
	must(t, err == nil, "disable fk")
	_, err = s2.db.ExecContext(ctx, `INSERT INTO host_profile_assignments (profileID,hostID,assignedAt) VALUES ('missing','h1',1)`)
	must(t, err == nil, "insert orphan")
	_, err = EvaluateCompliance(ctx, s2, &fakeCache{hosts: []hostcache.NodeRecord{{ID: "h1"}}}, fixedNow)
	must(t, err != nil, "missing assigned profile should fail")
	_ = p2
}

func TestComplianceUsesCachedHostIdentity(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, fixedNow)
	p, err := s.Create(ctx, Profile{Name: "pkg-only", Packages: map[string]string{"git": "present"}})
	must(t, err == nil, "create: %v", err)
	empty, err := s.Create(ctx, Profile{Name: "empty"})
	must(t, err == nil, "create empty: %v", err)
	for _, hid := range []string{"h-name", "h-short", "h-id", "h-empty", "ghost"} {
		_, err = s.AssignHost(ctx, p.ID, hid)
		must(t, err == nil, "assign %s: %v", hid, err)
	}
	_, err = s.AssignHost(ctx, empty.ID, "h-name")
	must(t, err == nil, "assign empty: %v", err)
	cache := &fakeCache{hosts: []hostcache.NodeRecord{
		{ID: "h-name", Name: "web-01", ShortName: "web", Group: "web"},
		{ID: "h-short", ShortName: "db-01", Group: "db"},
		{ID: "h-id", Group: "edge"},
		{ID: "h-empty", Name: "cached-empty", Group: "empty"},
	}, sections: map[string]json.RawMessage{}}
	for _, hid := range []string{"h-name", "h-short", "h-id", "h-empty"} {
		cache.sections[hid+"/packages"] = json.RawMessage(`["git"]`)
	}
	rep, err := EvaluateCompliance(ctx, s, cache, fixedNow)
	must(t, err == nil, "evaluate: %v", err)
	must(t, len(rep.Hosts) == 6, "hosts = %+v", rep.Hosts)
	byKey := map[string]HostCompliance{}
	for _, h := range rep.Hosts {
		byKey[h.HostID+"/"+h.ProfileID] = h
	}
	for _, tc := range []struct{ id, pid, name, group string }{
		{"h-name", p.ID, "web-01", "web"},
		{"h-short", p.ID, "db-01", "db"},
		{"h-id", p.ID, "h-id", "edge"},
		{"h-empty", p.ID, "cached-empty", "empty"},
		{"ghost", p.ID, "ghost", ""},
		{"h-name", empty.ID, "web-01", "web"},
	} {
		h, ok := byKey[tc.id+"/"+tc.pid]
		must(t, ok && h.Hostname == tc.name && h.Group == tc.group, "%s host = %+v", tc.id, h)
	}
	must(t, rep.Hosts[0].Hostname == "cached-empty" && rep.Hosts[1].Hostname == "db-01" && rep.Hosts[2].Hostname == "ghost" && rep.Hosts[3].Hostname == "h-id", "order = %+v", rep.Hosts)
	must(t, byKey["ghost/"+p.ID].Status == StatusUnknown && len(byKey["ghost/"+p.ID].Warnings) > 0, "ghost = %+v", byKey["ghost/"+p.ID])
	must(t, byKey["h-name/"+empty.ID].Status == StatusCompliant, "empty-profile host = %+v", byKey["h-name/"+empty.ID])
}

func TestIdentifierAllowlists(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, fixedNow)
	bad := []Profile{
		{Name: "-web"}, {Name: "@web"}, {Name: ".web"}, {Name: "web/1"},
		{Name: "ok", Packages: map[string]string{"-pkg": "present"}},
		{Name: "ok", Packages: map[string]string{"@pkg": "present"}},
		{Name: "ok", Packages: map[string]string{"pkg/name": "present"}},
		{Name: "ok", Packages: map[string]string{".pkg": "present"}},
		{Name: "ok", Services: map[string]drift.ServiceRule{"-svc": {State: "active"}}},
		{Name: "ok", Services: map[string]drift.ServiceRule{"@svc": {State: "active"}}},
		{Name: "ok", Services: map[string]drift.ServiceRule{"svc/name": {State: "active"}}},
		{Name: "ok", Mounts: []drift.MountRule{{Target: "/data", FSType: "-ext4"}}},
		{Name: "ok", Mounts: []drift.MountRule{{Target: "/data", FSType: "@ext4"}}},
		{Name: "ok", Mounts: []drift.MountRule{{Target: "/data", FSType: "ext/4"}}},
		{Name: "ok", Mounts: []drift.MountRule{{Target: "/data", FSType: ".ext4"}}},
		{Name: "ok", Sysctls: map[string]string{"-net.ipv4": "1"}},
		{Name: "ok", Sysctls: map[string]string{"@net": "1"}},
		{Name: "ok", Sysctls: map[string]string{".net": "1"}},
		{Name: "ok", Sysctls: map[string]string{"/net": "1"}},
	}
	for i, in := range bad {
		_, err := s.Create(ctx, in)
		must(t, errors.Is(err, ErrValidation), "bad case %d err = %v", i, err)
		must(t, !strings.Contains(err.Error(), "-web") && !strings.Contains(err.Error(), "pkg/name"), "echoed input: %v", err)
	}
	p, err := s.Create(ctx, Profile{
		Name:     "web-01",
		Packages: map[string]string{"libstdc++6": "present", "python3.11": "absent", "pkg@2": "present"},
		Services: map[string]drift.ServiceRule{"foo@bar.service": {State: "active"}, "systemd-networkd.service": {State: "inactive"}},
		Mounts:   []drift.MountRule{{Target: "/data", FSType: "ntfs-3g"}},
		Sysctls:  map[string]string{"net/ipv4/ip_forward": "1", "net.ipv4.conf.all.rp_filter": "1"},
	})
	must(t, err == nil, "valid profile rejected: %v", err)
	for _, hid := range []string{"host-1", "100.64.0.1", "fd00::1", "node_1"} {
		_, err = s.AssignHost(ctx, p.ID, hid)
		must(t, err == nil, "valid host %s rejected: %v", hid, err)
	}
	for _, hid := range []string{"-host", "@host", ".host", "host/1"} {
		_, err = s.AssignHost(ctx, p.ID, hid)
		must(t, errors.Is(err, ErrValidation), "bad host %s err = %v", hid, err)
		_, err = Compile(p, hid)
		must(t, errors.Is(err, ErrValidation), "compile bad host %s err = %v", hid, err)
	}
	spec, err := Compile(p, "host-1")
	must(t, err == nil && len(spec.Steps) == 8, "compile: %+v, %v", spec, err)
	foundSlashSysctl := false
	for _, st := range spec.Steps {
		if st.Module == "ansible.posix.sysctl" && st.Params["name"] == "net/ipv4/ip_forward" {
			foundSlashSysctl = true
		}
	}
	must(t, foundSlashSysctl, "slash sysctl not compiled: %+v", spec.Steps)
}

func TestCompileDoesNotMutateSharedProfile(t *testing.T) {
	p := fullProfile("shared")
	origMounts := append([]drift.MountRule(nil), p.Mounts...)
	origSysctls := map[string]string{"vm.swappiness": " 10 ", "net.ipv4.ip_forward": "1"}
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			spec, err := Compile(p, fmt.Sprintf("host-%d", i))
			if err != nil {
				errs <- err
				return
			}
			if len(spec.Steps) != 8 {
				errs <- fmt.Errorf("steps = %d", len(spec.Steps))
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent compile error: %v", err)
	}
	must(t, reflect.DeepEqual(p.Mounts, origMounts), "caller mounts mutated: %+v", p.Mounts)
	must(t, reflect.DeepEqual(p.Sysctls, origSysctls), "caller sysctls mutated: %+v", p.Sysctls)
	must(t, p.Mounts[0].Target == "/var/log/" && p.Mounts[0].FSType == "XFS" && p.Sysctls["vm.swappiness"] == " 10 ", "caller profile changed: %+v", p)
}

func TestCompiler(t *testing.T) {
	p := fullProfile("baseline")
	spec, err := Compile(p, "host-1")
	must(t, err == nil, "Compile: %v", err)
	must(t, strings.Contains(spec.Name, "baseline") && strings.Contains(spec.Name, "host-1") && len(spec.Steps) == 8, "spec = %+v", spec)
	allowed := map[string]bool{"ansible.builtin.package": true, "ansible.builtin.service": true, "ansible.posix.mount": true, "ansible.posix.sysctl": true}
	byMod := map[string][]plugin.TaskStep{}
	for _, st := range spec.Steps {
		must(t, allowed[st.Module], "unexpected module %q", st.Module)
		byMod[st.Module] = append(byMod[st.Module], st)
	}
	must(t, len(byMod["ansible.builtin.package"]) == 2 && len(byMod["ansible.builtin.service"]) == 2 && len(byMod["ansible.posix.mount"]) == 2 && len(byMod["ansible.posix.sysctl"]) == 2, "module counts = %+v", byMod)
	pkg := byMod["ansible.builtin.package"]
	must(t, pkg[0].Params["name"] == "git" && pkg[0].Params["state"] == "present" && pkg[1].Params["name"] == "telnet" && pkg[1].Params["state"] == "absent", "packages = %+v", pkg)
	svc := byMod["ansible.builtin.service"]
	must(t, svc[0].Params["name"] == "chrony" && svc[0].Params["state"] == "stopped" && svc[0].Params["enabled"] == false, "svc0 = %+v", svc[0])
	must(t, svc[1].Params["name"] == "sshd" && svc[1].Params["state"] == "started" && svc[1].Params["enabled"] == true, "svc1 = %+v", svc[1])
	mnt := byMod["ansible.posix.mount"]
	must(t, mnt[0].Params["path"] == "/var/log" && mnt[0].Params["fstype"] == "xfs" && mnt[0].Params["state"] == "mounted", "mnt0 = %+v", mnt[0])
	_, hasFS := mnt[1].Params["fstype"]
	must(t, mnt[1].Params["path"] == "/data" && !hasFS && mnt[1].Params["state"] == "mounted", "mnt1 = %+v", mnt[1])
	sys := byMod["ansible.posix.sysctl"]
	must(t, sys[0].Params["name"] == "net.ipv4.ip_forward" && sys[0].Params["value"] == "1" && sys[0].Params["state"] == "present" && sys[0].Params["sysctl_set"] == true, "sys0 = %+v", sys[0])
	must(t, sys[1].Params["name"] == "vm.swappiness" && sys[1].Params["value"] == "10", "sys1 = %+v", sys[1])
	raw, err := json.Marshal(spec)
	must(t, err == nil, "marshal spec: %v", err)
	low := strings.ToLower(string(raw))
	for _, forbidden := range []string{`"shell"`, `"command"`, `"raw"`, `"script"`, `sh -c`} {
		must(t, !strings.Contains(low, forbidden), "compiled spec contains %s: %s", forbidden, raw)
	}
	again, err := Compile(p, "host-1")
	must(t, err == nil && reflect.DeepEqual(spec, again), "compile not deterministic")
	_, err = Compile(p, "bad host")
	must(t, errors.Is(err, ErrValidation), "invalid host = %v", err)
	_, err = Compile(Profile{Name: "bad name"}, "host-1")
	must(t, errors.Is(err, ErrValidation), "invalid profile = %v", err)
	empty, err := Compile(Profile{Name: "empty"}, "host-1")
	must(t, err == nil && len(empty.Steps) == 0, "empty compile = %+v, %v", empty, err)
}

func TestNeverProbesHosts(t *testing.T) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	must(t, err == nil, "readdir: %v", err)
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
				must(t, p != forbidden, "%s imports %s; profiles must never probe hosts", name, forbidden)
			}
			return true
		})
	}
	must(t, checked >= 4, "checked %d files", checked)
}

func newMux(s *Store, c CacheReader) *http.ServeMux {
	mux := http.NewServeMux()
	NewAPI(s, c).Register(mux)
	return mux
}
func do(mux *http.ServeMux, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}
func decodeMap(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	must(t, json.Unmarshal(rec.Body.Bytes(), &out) == nil, "decode %q", rec.Body.String())
	return out
}

func TestHTTPSuccessAndStatusMatrix(t *testing.T) {
	s := newStore(t, fixedNow)
	mux := newMux(s, compliantCache("host-1"))
	body, _ := json.Marshal(fullProfile("api-base"))
	rec := do(mux, http.MethodPost, "/api/profiles", string(body))
	must(t, rec.Code == http.StatusCreated && rec.Header().Get("Content-Type") == "application/json", "create = %d %s", rec.Code, rec.Body.String())
	id, _ := decodeMap(t, rec)["id"].(string)
	must(t, strings.HasPrefix(id, "prof_"), "id = %q", id)
	rec = do(mux, http.MethodPost, "/api/profiles", string(body))
	must(t, rec.Code == http.StatusConflict, "duplicate create = %d", rec.Code)
	rec = do(mux, http.MethodGet, "/api/profiles", "")
	got := decodeMap(t, rec)
	must(t, rec.Code == http.StatusOK && got["count"].(float64) == 1, "list = %d %s", rec.Code, rec.Body.String())
	rec = do(mux, http.MethodGet, "/api/profiles/"+id, "")
	must(t, rec.Code == http.StatusOK && decodeMap(t, rec)["name"] == "api-base", "get = %d %s", rec.Code, rec.Body.String())
	upd, _ := json.Marshal(fullProfile("api-updated"))
	rec = do(mux, http.MethodPut, "/api/profiles/"+id, string(upd))
	must(t, rec.Code == http.StatusOK && decodeMap(t, rec)["name"] == "api-updated", "update = %d %s", rec.Code, rec.Body.String())
	rec = do(mux, http.MethodPost, "/api/profiles/"+id+"/hosts/host-1", "")
	must(t, rec.Code == http.StatusCreated && decodeMap(t, rec)["hostId"] == "host-1", "assign = %d %s", rec.Code, rec.Body.String())
	rec = do(mux, http.MethodPost, "/api/profiles/"+id+"/hosts/host-1", "")
	must(t, rec.Code == http.StatusConflict, "duplicate assign = %d", rec.Code)
	rec = do(mux, http.MethodGet, "/api/profiles/compliance", "")
	var comp ComplianceReport
	must(t, rec.Code == http.StatusOK && json.Unmarshal(rec.Body.Bytes(), &comp) == nil, "compliance = %d %s", rec.Code, rec.Body.String())
	must(t, comp.Summary == (ComplianceSummary{Hosts: 1, Compliant: 1}), "compliance summary = %+v", comp.Summary)
	rec = do(mux, http.MethodPost, "/api/profiles/"+id+"/compile/host-1", "")
	var compiled struct {
		ProfileID string          `json:"profileId"`
		HostID    string          `json:"hostId"`
		Task      plugin.TaskSpec `json:"task"`
	}
	must(t, rec.Code == http.StatusOK && json.Unmarshal(rec.Body.Bytes(), &compiled) == nil && compiled.ProfileID == id && compiled.HostID == "host-1" && len(compiled.Task.Steps) == 8, "compile = %d %s", rec.Code, rec.Body.String())
	rec = do(mux, http.MethodPut, "/api/profiles", "{}")
	must(t, rec.Code == http.StatusMethodNotAllowed && rec.Header().Get("Allow") != "", "405 = %d %q", rec.Code, rec.Header().Get("Allow"))
	rec = do(mux, http.MethodGet, "/api/profiles/missing", "")
	must(t, rec.Code == http.StatusNotFound, "get missing = %d", rec.Code)
	rec = do(mux, http.MethodPut, "/api/profiles/missing", string(upd))
	must(t, rec.Code == http.StatusNotFound, "put missing = %d", rec.Code)
	rec = do(mux, http.MethodDelete, "/api/profiles/missing", "")
	must(t, rec.Code == http.StatusNotFound, "delete missing = %d", rec.Code)
	rec = do(mux, http.MethodPost, "/api/profiles/missing/hosts/h1", "")
	must(t, rec.Code == http.StatusNotFound, "assign missing = %d", rec.Code)
	rec = do(mux, http.MethodDelete, "/api/profiles/"+id+"/hosts/missing", "")
	must(t, rec.Code == http.StatusNotFound, "unassign missing = %d", rec.Code)
	rec = do(mux, http.MethodPost, "/api/profiles/missing/compile/host-1", "")
	must(t, rec.Code == http.StatusNotFound, "compile missing = %d", rec.Code)
	rec = do(mux, http.MethodPost, "/api/profiles/"+id+"/compile/bad!host", "")
	must(t, rec.Code == http.StatusBadRequest, "compile invalid host = %d %s", rec.Code, rec.Body.String())
	rec = do(mux, http.MethodGet, "/api/profiles/a/b", "")
	must(t, rec.Code == http.StatusNotFound, "unknown route = %d", rec.Code)
	rec = do(mux, http.MethodDelete, "/api/profiles/"+id+"/hosts/host-1", "")
	must(t, rec.Code == http.StatusOK, "unassign = %d %s", rec.Code, rec.Body.String())
	rec = do(mux, http.MethodDelete, "/api/profiles/"+id, "")
	must(t, rec.Code == http.StatusOK, "delete = %d %s", rec.Code, rec.Body.String())
	rec = do(mux, http.MethodGet, "/api/profiles/"+id, "")
	must(t, rec.Code == http.StatusNotFound, "get deleted = %d", rec.Code)
	must(t, s.Close() == nil, "close")
	rec = do(mux, http.MethodGet, "/api/profiles", "")
	must(t, rec.Code == http.StatusInternalServerError, "500 = %d %s", rec.Code, rec.Body.String())
}

func TestHTTPBodyValidationAndUnavailable(t *testing.T) {
	s := newStore(t, fixedNow)
	mux := newMux(s, &fakeCache{})
	for _, body := range []string{"", "{", `{"name":"x","unknown":1}`, `{"name":"x"} trailing`, `{"name":"x"}{"name":"y"}`} {
		rec := do(mux, http.MethodPost, "/api/profiles", body)
		must(t, rec.Code == http.StatusBadRequest, "body %q => %d %s", body, rec.Code, rec.Body.String())
	}
	big := `{"name":"` + strings.Repeat("a", 20000) + `"}`
	rec := do(mux, http.MethodPost, "/api/profiles", big)
	must(t, rec.Code == http.StatusRequestEntityTooLarge, "oversized = %d %s", rec.Code, rec.Body.String())
	rec = do(mux, http.MethodPost, "/api/profiles", `{"name":"bad name"}`)
	must(t, rec.Code == http.StatusBadRequest, "validation = %d %s", rec.Code, rec.Body.String())
	rec = do(mux, http.MethodPut, "/api/profiles/missing", "{")
	must(t, rec.Code == http.StatusBadRequest, "bad put body = %d", rec.Code)
	nilMux := newMux(nil, nil)
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/profiles"}, {http.MethodPost, "/api/profiles"}, {http.MethodGet, "/api/profiles/compliance"},
		{http.MethodGet, "/api/profiles/x"}, {http.MethodPost, "/api/profiles/x/hosts/h1"}, {http.MethodPost, "/api/profiles/x/compile/h1"},
	} {
		rec = do(nilMux, tc.method, tc.path, "{}")
		must(t, rec.Code == http.StatusServiceUnavailable, "%s %s nil store = %d %s", tc.method, tc.path, rec.Code, rec.Body.String())
	}
	noCacheMux := newMux(s, nil)
	rec = do(noCacheMux, http.MethodGet, "/api/profiles/compliance", "")
	must(t, rec.Code == http.StatusServiceUnavailable, "nil cache compliance = %d", rec.Code)
	rec = do(noCacheMux, http.MethodGet, "/api/profiles", "")
	must(t, rec.Code == http.StatusOK, "nil cache list = %d", rec.Code)
	var nilAPI *API
	nilAPI.Register(http.NewServeMux())
	(&API{}).Register(nil)
	NewAPI(nil, nil).Register(http.NewServeMux())
}

func TestConcurrentStoreAndEvaluation(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, nil)
	cache := compliantCache("h-0")
	for i := 1; i < 8; i++ {
		hid := fmt.Sprintf("h-%d", i)
		cache.hosts = append(cache.hosts, hostcache.NodeRecord{ID: hid, Name: hid})
		for k, v := range compliantCache(hid).sections {
			cache.sections[k] = v
		}
	}
	var wg sync.WaitGroup
	errs := make(chan error, 100)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := fmt.Sprintf("profile-%d", i)
			p, err := s.Create(ctx, fullProfile(name))
			if err != nil {
				errs <- err
				return
			}
			if _, err = s.Get(ctx, p.ID); err != nil {
				errs <- err
				return
			}
			if _, err = s.List(ctx); err != nil {
				errs <- err
				return
			}
			hid := fmt.Sprintf("h-%d", i)
			if _, err = s.AssignHost(ctx, p.ID, hid); err != nil {
				errs <- err
				return
			}
			if _, err = EvaluateCompliance(ctx, s, cache, nil); err != nil {
				errs <- err
				return
			}
			if _, err = s.Update(ctx, p.ID, fullProfile(name+"-u")); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent error: %v", err)
	}
	list, err := s.List(ctx)
	must(t, err == nil && len(list) == 8, "list after concurrency = %d, %v", len(list), err)
	assignments, err := s.ListAssignments(ctx)
	must(t, err == nil && len(assignments) == 8, "assignments after concurrency = %d, %v", len(assignments), err)
}
