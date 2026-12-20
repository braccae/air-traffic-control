package plugin

import (
	"slices"
	"sort"
	"strings"
	"testing"
)

// TestValidateSectionRefreshUnknownSectionListsEveryWriter guards the error
// text against drift from pluginSectionWriters: every section a writer can
// feed must be named in the rejection, and knownSectionNames must stay the
// sorted, de-duplicated projection of the map's values. It reads the map
// directly so a new writer needs no second list to update.
func TestValidateSectionRefreshUnknownSectionListsEveryWriter(t *testing.T) {
	_, _, err := ValidateSectionRefresh(SectionRefreshInterval, []string{"bogus"})
	if err == nil {
		t.Fatal(`ValidateSectionRefresh(unknown section) = nil, want an error`)
	}
	msg := err.Error()
	for pluginID, section := range pluginSectionWriters {
		if !strings.Contains(msg, section) {
			t.Errorf("error %q does not list section %q from pluginSectionWriters[%q]", msg, section, pluginID)
		}
	}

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

	if got := knownSectionNames(); !slices.Equal(got, want) {
		t.Fatalf("knownSectionNames() = %v, want the sorted pluginSectionWriters values %v", got, want)
	}
}
