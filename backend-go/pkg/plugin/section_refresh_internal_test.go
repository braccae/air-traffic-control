package plugin

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

// TestKnownSectionNamesTracksSectionWriters guards the known-section list and
// the unknown-section error against drift from pluginSectionWriters. The list
// must be the sorted, de-duplicated projection of the writers' section names,
// every entry must be accepted, and a rejection must name exactly that list.
// Reading the map directly means a new section writer needs no second list to
// update: it is covered automatically, and a mismatch fails here instead of in
// a caller that pinned a snapshot.
func TestKnownSectionNamesTracksSectionWriters(t *testing.T) {
	want := make([]string, 0, len(pluginSectionWriters))
	seen := make(map[string]struct{}, len(pluginSectionWriters))
	for _, section := range pluginSectionWriters {
		if _, ok := seen[section]; ok {
			continue
		}
		seen[section] = struct{}{}
		want = append(want, section)
	}
	sort.Strings(want)

	got := knownSectionNames()
	if !slices.Equal(got, want) {
		t.Fatalf("knownSectionNames() = %v, want the sorted pluginSectionWriters values %v", got, want)
	}

	for _, section := range got {
		interval, disabled, err := ValidateSectionRefresh(SectionRefreshInterval, []string{section})
		if err != nil {
			t.Fatalf("ValidateSectionRefresh(%q) rejected a section fed by pluginSectionWriters: %v", section, err)
		}
		if interval != SectionRefreshInterval || !slices.Equal(disabled, []string{section}) {
			t.Fatalf("ValidateSectionRefresh(%q) = (%v, %v), want (%v, [%s])",
				section, interval, disabled, SectionRefreshInterval, section)
		}
	}

	_, _, err := ValidateSectionRefresh(SectionRefreshInterval, []string{"bogus"})
	if err == nil {
		t.Fatal("ValidateSectionRefresh(unknown section) = nil, want an error")
	}
	wantErr := fmt.Sprintf(`unknown section "bogus": known sections are %s`, strings.Join(got, ", "))
	if err.Error() != wantErr {
		t.Fatalf("ValidateSectionRefresh(unknown section) error = %q, want %q", err, wantErr)
	}
}

// TestSectionWritersIncludeSecurityAndClock pins system/security and
// system/clock as section writers. The drift test above derives its list from
// the map, so removing an entry would silently stop caching that section
// without failing it.
func TestSectionWritersIncludeSecurityAndClock(t *testing.T) {
	for pluginID, section := range map[string]string{
		"system/security": "security",
		"system/clock":    "clock",
	} {
		if got := pluginSectionWriters[pluginID]; got != section {
			t.Fatalf("pluginSectionWriters[%s] = %q, want %q", pluginID, got, section)
		}
	}
}

// TestSectionWritersIncludeJournaldLogs pins logs/journald as the writer of the
// "logs" section consumed by logapi. The drift test above derives its list from
// the map, so removing the entry would silently stop caching journal tails
// without failing it.
func TestSectionWritersIncludeJournaldLogs(t *testing.T) {
	if got := pluginSectionWriters["logs/journald"]; got != "logs" {
		t.Fatalf("pluginSectionWriters[logs/journald] = %q, want %q", got, "logs")
	}
}

// listenersReaderPlugin is a minimal Reader registered as network/listeners so
// the section-cache path can be exercised without importing the real plugin
// (which would be an import cycle from the internal test package).
type listenersReaderPlugin struct{ unitPlugin }

func (listenersReaderPlugin) Read(context.Context, Runner, HostFacts) (any, error) {
	return map[string]any{
		"source":    "ss",
		"listeners": []map[string]any{{"protocol": "tcp", "port": 22, "exposed": true}},
	}, nil
}

// TestSectionWritersIncludeListeners pins network/listeners as a section writer
// and proves its read lands in the "listeners" host-cache row. The drift test
// above derives its list from the map, so removing the entry would silently
// stop caching listening sockets without failing it.
func TestSectionWritersIncludeListeners(t *testing.T) {
	if got := pluginSectionWriters["network/listeners"]; got != "listeners" {
		t.Fatalf("pluginSectionWriters[network/listeners] = %q, want %q", got, "listeners")
	}

	store, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	if err != nil {
		t.Fatalf("hostcache.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	reg := NewRegistry()
	if err := reg.Register(&listenersReaderPlugin{
		unitPlugin: unitPlugin{meta: Meta{ID: "network/listeners", Kind: KindNetwork, Name: "listeners"}},
	}); err != nil {
		t.Fatalf("register network/listeners: %v", err)
	}

	api := &API{registry: reg, store: store}
	stored, err := api.CacheSectionRead(context.Background(), HostFacts{NodeID: "host-listeners-1"}, unitRunner{}, "network/listeners")
	if err != nil {
		t.Fatalf("CacheSectionRead: %v", err)
	}
	if !stored {
		t.Fatal("CacheSectionRead = false, want true for an absent listeners section")
	}

	entry, ok, err := store.GetHostSection("host-listeners-1", "listeners")
	if err != nil || !ok {
		t.Fatalf("listeners section not cached: ok=%v err=%v", ok, err)
	}
	if !strings.Contains(string(entry.DataJSON), `"port":22`) {
		t.Fatalf("cached listeners payload = %s, want the read payload", entry.DataJSON)
	}
}
