package collections

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDisabledAndPinnedReturnCopies(t *testing.T) {
	store := &fakeStore{values: map[string]string{}}
	seedState(t, store, persistedState{
		Disabled: []string{CommunityMySQL, CommunityDocker},
		Pinned:   map[string]string{CommunityGeneral: "13.5.0"},
	})
	m := New(t.TempDir())
	m.SetStateStore(store)

	disabled := m.Disabled()
	if strings.Join(disabled, ",") != CommunityDocker+","+CommunityMySQL {
		t.Fatalf("Disabled() = %v, want the sorted opt-outs", disabled)
	}

	pinned := m.Pinned()
	if pinned[CommunityGeneral] != "13.5.0" {
		t.Fatalf("Pinned() = %v", pinned)
	}
	pinned[CommunityGeneral] = "mutated"
	if version, _ := m.PinnedVersion(CommunityGeneral); version != "13.5.0" {
		t.Fatal("Pinned() must return a copy")
	}
}

func TestSetDisabledIsIdempotent(t *testing.T) {
	m := New(t.TempDir())

	if err := m.SetDisabled("  ", true); err != nil {
		t.Fatal(err)
	}
	if got := m.Disabled(); len(got) != 0 {
		t.Fatalf("a blank name must not be stored: %v", got)
	}

	if err := m.SetDisabled(CommunityDocker, true); err != nil {
		t.Fatal(err)
	}
	if err := m.SetDisabled(CommunityDocker, true); err != nil {
		t.Fatal(err)
	}
	if got := m.Disabled(); len(got) != 1 || got[0] != CommunityDocker {
		t.Fatalf("Disabled() = %v, want one entry", got)
	}

	if err := m.SetDisabled(CommunityGeneral, false); err != nil {
		t.Fatal(err)
	}
	if got := m.Disabled(); len(got) != 1 {
		t.Fatalf("enabling an absent entry must be a no-op: %v", got)
	}
}

func TestUnpinReleasesAPin(t *testing.T) {
	m := New(t.TempDir())
	if _, err := m.Pin(context.Background(), CommunityGeneral, "13.5.0"); err != nil {
		t.Fatal(err)
	}
	if err := m.Unpin(CommunityGeneral); err != nil {
		t.Fatal(err)
	}
	if _, pinned := m.PinnedVersion(CommunityGeneral); pinned {
		t.Fatal("Unpin must remove the pin")
	}
	if err := m.Unpin(CommunityGeneral); err != nil {
		t.Fatalf("unpinning an absent pin must be a no-op: %v", err)
	}
}

func TestPinRejectsInvalidNamesAndUnknownInstalls(t *testing.T) {
	m := New(t.TempDir())
	if _, err := m.Pin(context.Background(), "  ", "1.0.0"); err == nil {
		t.Fatal("an empty name must be rejected")
	}
	if _, err := m.Pin(context.Background(), "ansible.builtin", "1.0.0"); err == nil {
		t.Fatal("ansible.builtin must be rejected")
	}

	m.SetGalaxyRunner(func(context.Context, ...string) (string, error) {
		return "", errors.New("offline")
	})
	if _, err := m.Pin(context.Background(), CommunityGeneral, ""); err == nil {
		t.Fatal("a failed installed list must surface")
	}

	m.SetGalaxyRunner(func(context.Context, ...string) (string, error) {
		return `{}`, nil
	})
	if _, err := m.Pin(context.Background(), CommunityGeneral, ""); err == nil {
		t.Fatal("pinning an uninstalled collection must fail")
	}
}

func TestCorruptOrEmptyPersistedStateIsIgnored(t *testing.T) {
	for _, raw := range []string{`"{not json"`, `""`, `"   "`} {
		store := &fakeStore{values: map[string]string{statePage + ".state": raw}}
		m := New(t.TempDir())
		m.SetStateStore(store)
		if got := m.Disabled(); len(got) != 0 {
			t.Fatalf("state %q must be ignored, got disabled=%v", raw, got)
		}
		if m.AutoUpdateEnabled() {
			t.Fatalf("state %q must be ignored, auto-update stayed off", raw)
		}
	}
}

// failingStore is a StateStore whose writes always fail.
type failingStore struct{ err error }

func (f failingStore) Value(string, string) (string, bool) { return "", false }
func (f failingStore) Save(string, map[string]any) error   { return f.err }

func TestStateMutationsSurviveAFailingStore(t *testing.T) {
	m := New(t.TempDir())
	m.SetStateStore(failingStore{err: errors.New("disk full")})

	if err := m.SetDisabled(CommunityDocker, true); err != nil {
		t.Fatalf("SetDisabled: %v", err)
	}
	if !m.IsDisabled(CommunityDocker) {
		t.Fatal("the in-memory opt-out must still apply")
	}
	if _, err := m.Pin(context.Background(), CommunityGeneral, "13.5.0"); err != nil {
		t.Fatalf("Pin: %v", err)
	}
	if err := m.Unpin(CommunityGeneral); err != nil {
		t.Fatalf("Unpin: %v", err)
	}
	if err := m.SetAutoUpdate(true); err != nil {
		t.Fatalf("SetAutoUpdate: %v", err)
	}
	if !m.AutoUpdateEnabled() {
		t.Fatal("the in-memory setting must still apply")
	}
}

func TestLatestVersionForUsesFreshCache(t *testing.T) {
	store := &fakeStore{values: map[string]string{}}
	seedState(t, store, persistedState{Latest: map[string]LatestVersion{
		CommunityGeneral: {Version: "13.5.0", CheckedAt: time.Now().UnixMilli()},
	}})
	m := New(t.TempDir())
	m.SetStateStore(store)

	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer srv.Close()
	setGalaxyAPIBase(t, srv.URL)

	got, errs := m.LatestVersionFor([]string{CommunityGeneral})
	if len(errs) != 0 || got[CommunityGeneral].Version != "13.5.0" {
		t.Fatalf("LatestVersionFor = %v, %v", got, errs)
	}
	if called {
		t.Fatal("a fresh cache entry must not hit the network")
	}
}

func TestLatestVersionForRefreshesStaleEntries(t *testing.T) {
	store := &fakeStore{values: map[string]string{}}
	seedState(t, store, persistedState{Latest: map[string]LatestVersion{
		CommunityGeneral: {Version: "13.4.0", CheckedAt: time.Now().Add(-latestTTL - time.Hour).UnixMilli()},
	}})
	m := New(t.TempDir())
	m.SetStateStore(store)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"version":"13.5.0"}]}`))
	}))
	defer srv.Close()
	setGalaxyAPIBase(t, srv.URL)

	got, errs := m.LatestVersionFor([]string{CommunityGeneral})
	if len(errs) != 0 || got[CommunityGeneral].Version != "13.5.0" {
		t.Fatalf("LatestVersionFor = %v, %v", got, errs)
	}

	restarted := New(t.TempDir())
	restarted.SetStateStore(store)
	if cached, _ := restarted.LatestVersionFor([]string{CommunityGeneral}); cached[CommunityGeneral].Version != "13.5.0" {
		t.Fatalf("the refreshed version must be persisted, got %v", cached)
	}
}

func TestLatestVersionForReportsLookupErrors(t *testing.T) {
	m := New(t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close()
	setGalaxyAPIBase(t, url)

	got, errs := m.LatestVersionFor([]string{CommunityGeneral, "nodot"})
	if len(got) != 0 {
		t.Fatalf("no version may be invented: %v", got)
	}
	for _, name := range []string{CommunityGeneral, "nodot"} {
		if errs[name] == nil {
			t.Errorf("expected an error for %q", name)
		}
	}
}

func TestCheckUpdatesReportsAvailablePinnedAndErrors(t *testing.T) {
	store := &fakeStore{values: map[string]string{}}
	seedState(t, store, persistedState{Pinned: map[string]string{CommunityDocker: "5.4.0"}})
	m := New(t.TempDir())
	m.SetStateStore(store)
	m.SetGalaxyRunner(func(context.Context, ...string) (string, error) {
		return `{"path":{
			"community.general":{"version":"13.4.0"},
			"community.docker":{"version":"5.4.0"},
			"community.mysql":{"version":"5.0.0"}
		}}`, nil
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/community/general/"):
			_, _ = w.Write([]byte(`{"data":[{"version":"13.5.0"}]}`))
		case strings.Contains(r.URL.Path, "/community/docker/"):
			_, _ = w.Write([]byte(`{"data":[{"version":"5.5.0"}]}`))
		default:
			http.Error(w, "boom", http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	setGalaxyAPIBase(t, srv.URL)

	byName := map[string]UpdateStatus{}
	for _, status := range m.CheckUpdates(context.Background()) {
		byName[status.Name] = status
	}

	general := byName[CommunityGeneral]
	if general.Latest != "13.5.0" || !general.UpdateAvailable || general.CheckError != "" {
		t.Errorf("general = %+v", general)
	}
	docker := byName[CommunityDocker]
	if !docker.Pinned || docker.Latest != "5.4.0" || docker.UpdateAvailable {
		t.Errorf("docker = %+v", docker)
	}
	mysql := byName[CommunityMySQL]
	if mysql.CheckError == "" {
		t.Errorf("mysql = %+v, want a check error", mysql)
	}
}

func TestCheckUpdatesToleratesAListFailure(t *testing.T) {
	m := New(t.TempDir())
	m.SetGalaxyRunner(func(context.Context, ...string) (string, error) {
		return "", errors.New("boom")
	})
	if got := m.CheckUpdates(context.Background()); len(got) != 0 {
		t.Fatalf("CheckUpdates = %v, want none", got)
	}
}

func TestUpdateAllSkipsBuiltinsAndRecordsFailures(t *testing.T) {
	m := New(t.TempDir())
	listCalls := 0
	m.SetGalaxyRunner(func(_ context.Context, args ...string) (string, error) {
		if len(args) >= 2 && args[1] == "list" {
			listCalls++
			if listCalls == 1 {
				return `{"p":{
					"ansible.builtin":{"version":"2.21.0"},
					"ansible._internal":{"version":"1.0.0"},
					"community.general":{"version":"13.4.0"},
					"community.mysql":{"version":"5.0.0"}
				}}`, nil
			}
			return `{"p":{
				"ansible.builtin":{"version":"2.21.0"},
				"ansible._internal":{"version":"1.0.0"},
				"community.general":{"version":"13.5.0"},
				"community.mysql":{"version":"5.0.0"}
			}}`, nil
		}
		if args[len(args)-1] == CommunityMySQL {
			return "", errors.New("mysql failed")
		}
		return "upgraded", nil
	})

	results := m.Update(context.Background(), nil)
	if len(results) != 2 {
		t.Fatalf("results = %+v, want general and mysql only", results)
	}
	for _, result := range results {
		switch result.Name {
		case CommunityGeneral:
			if result.Error != "" || !result.Changed || result.To != "13.5.0" || result.From != "13.4.0" {
				t.Errorf("general = %+v", result)
			}
		case CommunityMySQL:
			if result.Error == "" {
				t.Errorf("mysql = %+v, want an error", result)
			}
		default:
			t.Errorf("unexpected collection in results: %+v", result)
		}
	}
}

func TestUpdateMarksOnlyRealUpgradesAsChanged(t *testing.T) {
	m := New(t.TempDir())
	listCalls := 0
	m.SetGalaxyRunner(func(_ context.Context, args ...string) (string, error) {
		if len(args) >= 2 && args[1] == "list" {
			listCalls++
			if listCalls == 1 {
				return `{"p":{"community.docker":{"version":"5.4.0"}}}`, nil
			}
			return `{"p":{"community.docker":{"version":"5.4.0"},"community.proxmox":{"version":"1.2.0"}}}`, nil
		}
		return "ok", nil
	})

	results := m.Update(context.Background(), []string{CommunityDocker, CommunityProxmox})
	byName := map[string]UpdateResult{}
	for _, result := range results {
		byName[result.Name] = result
	}
	if docker := byName[CommunityDocker]; docker.Changed || docker.To != "5.4.0" {
		t.Errorf("docker = %+v, want an unchanged result", docker)
	}
	if proxmox := byName[CommunityProxmox]; !proxmox.Changed || proxmox.From != "" || proxmox.To != "1.2.0" {
		t.Errorf("proxmox = %+v, want a first install marked changed", proxmox)
	}
}

func TestMaybeAutoUpdateSkipsWhenTheListFails(t *testing.T) {
	store := &fakeStore{values: map[string]string{}}
	seedState(t, store, persistedState{
		AutoUpdate:        true,
		AutoUpdateLastRun: time.Now().Add(-8 * 24 * time.Hour).UnixMilli(),
	})
	m := New(t.TempDir())
	m.SetStateStore(store)
	m.SetGalaxyRunner(func(context.Context, ...string) (string, error) {
		return "", errors.New("offline")
	})

	if ran, results := m.MaybeAutoUpdate(context.Background()); ran || results != nil {
		t.Fatalf("MaybeAutoUpdate = %v, %v; want false, nil", ran, results)
	}
}

func TestCompareVersionsEdgeCases(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"", "", 0},
		{"1.0.0", "1.0.0-rc1", 1},
		{"1.0.0-rc1", "1.0.0", -1},
		{"1.0.0-alpha", "1.0.0-beta", -1},
		{"1.0.0-beta", "1.0.0-alpha", 1},
		{"1.0", "1.0.0", -1},
		{"1.0.0", "1.0", 1},
		{"1.0.0+build", "1.0.0", -1},
		{"1.0.0", "1.0.0+build", 1},
		{"1.0.0-rc1", "1.0", 1},
		{"v2", "2.0.0", -1},
	}
	for _, tc := range cases {
		if got := CompareVersions(tc.a, tc.b); got != tc.want {
			t.Errorf("CompareVersions(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestAtoi(t *testing.T) {
	if _, ok := atoi(""); ok {
		t.Fatal("an empty string is not a number")
	}
	if n, ok := atoi("42"); !ok || n != 42 {
		t.Fatalf("atoi(42) = %d, %v", n, ok)
	}
	if _, ok := atoi("4x"); ok {
		t.Fatal("a mixed segment is not a number")
	}
}
