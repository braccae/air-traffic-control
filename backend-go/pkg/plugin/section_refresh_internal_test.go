package plugin

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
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
