package collections

import (
	"context"
	"testing"
	"time"
)

// TestAutoUpdateCountsUpgradedCollections covers the changed-result counter in
// MaybeAutoUpdate: the pass must tally an upgraded collection.
func TestAutoUpdateCountsUpgradedCollections(t *testing.T) {
	store := &fakeStore{values: map[string]string{}}
	seedState(t, store, persistedState{
		AutoUpdate:        true,
		AutoUpdateLastRun: time.Now().Add(-8 * 24 * time.Hour).UnixMilli(),
	})

	m := New(t.TempDir())
	m.SetStateStore(store)

	listCalls := 0
	m.SetGalaxyRunner(func(_ context.Context, args ...string) (string, error) {
		if len(args) >= 2 && args[1] == "list" {
			listCalls++
			version := "5.4.0"
			if listCalls >= 3 {
				version = "5.5.0"
			}
			return `{"p":{"community.docker":{"version":"` + version + `"}}}`, nil
		}
		return "upgraded", nil
	})

	ran, results := m.MaybeAutoUpdate(context.Background())
	if !ran {
		t.Fatal("a due weekly pass must run")
	}
	if len(results) != 1 || !results[0].Changed || results[0].To != "5.5.0" {
		t.Fatalf("results = %+v, want one changed upgrade to 5.5.0", results)
	}
}

// TestUpdateSkipsBlankAndBuiltinNames covers the name guard in Update.
func TestUpdateSkipsBlankAndBuiltinNames(t *testing.T) {
	m := New(t.TempDir())
	var installs [][]string
	m.SetGalaxyRunner(func(_ context.Context, args ...string) (string, error) {
		if len(args) >= 2 && args[1] == "list" {
			return `{}`, nil
		}
		installs = append(installs, args)
		return "", nil
	})

	results := m.Update(context.Background(), []string{"  ", "ansible.builtin", "ansible._internal"})
	if len(results) != 0 {
		t.Fatalf("results = %+v, want none", results)
	}
	if len(installs) != 0 {
		t.Fatalf("no install may run for skipped names: %v", installs)
	}
}

// TestCompareVersionsNumericAgainstLabel covers the mixed-segment branches and
// the equal-segments fallthrough where only the separators differ.
func TestCompareVersionsNumericAgainstLabel(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.0.0", "1.0.rc1", 1},
		{"1.0.rc1", "1.0.0", -1},
		{"1.0-0", "1.0.0", 0},
	}
	for _, tc := range cases {
		if got := CompareVersions(tc.a, tc.b); got != tc.want {
			t.Errorf("CompareVersions(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}
