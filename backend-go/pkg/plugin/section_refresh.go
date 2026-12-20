package plugin

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// SectionRefreshInterval is the default minimum age of a cached section
// before the background cache manager re-reads it.
const SectionRefreshInterval = 5 * time.Minute

// MinSectionRefreshInterval is the smallest non-zero interval an operator may
// configure. Below it the background sweep would re-read sections almost as
// often as the sweep itself runs, so shorter values are rejected instead of
// quietly accepted.
const MinSectionRefreshInterval = 30 * time.Second

// sectionRefreshSettings holds the operator-tunable background section
// refresh configuration. intervalSet distinguishes "never configured" (use
// SectionRefreshInterval) from an explicit 0 (refresh disabled entirely).
//
// It is written only by ConfigureSectionRefresh, which is startup-only, so it
// needs no lock: the cache manager reads it after the daemon has finished
// wiring. Do not mutate it from a request handler.
type sectionRefreshSettings struct {
	interval    time.Duration
	intervalSet bool
	disabled    map[string]struct{}
}

// effectiveInterval returns the configured interval, or the default when it
// was never configured. 0 means the background refresh is disabled.
func (s sectionRefreshSettings) effectiveInterval() time.Duration {
	if !s.intervalSet {
		return SectionRefreshInterval
	}
	return s.interval
}

// sectionDisabled reports whether the background refresh of section is
// switched off by the operator.
func (s sectionRefreshSettings) sectionDisabled(section string) bool {
	if len(s.disabled) == 0 {
		return false
	}
	_, ok := s.disabled[section]
	return ok
}

// KnownSectionNames returns the section names fed by pluginSectionWriters,
// sorted and de-duplicated. It is derived from the mapping itself (the single
// source of truth) so a new section writer is accepted (and listed in errors)
// without a second list to update.
func KnownSectionNames() []string {
	seen := make(map[string]struct{}, len(pluginSectionWriters))
	for _, section := range pluginSectionWriters {
		seen[section] = struct{}{}
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// ValidateSectionRefresh validates and normalizes a background section
// refresh configuration without applying it. The interval must be 0 (refresh
// disabled) or at least MinSectionRefreshInterval; negative values and values
// below the floor are errors that name both the value and the floor. Section
// entries may be comma-separated, are trimmed, empty entries are ignored,
// duplicates are collapsed and unknown names are rejected with the known
// sections derived from pluginSectionWriters. It returns the interval and the
// normalized section names in first-seen order.
func ValidateSectionRefresh(interval time.Duration, disabled []string) (time.Duration, []string, error) {
	if interval < 0 || (interval > 0 && interval < MinSectionRefreshInterval) {
		return 0, nil, fmt.Errorf("section refresh interval %s is invalid: must be 0 (disabled) or at least %s",
			interval, MinSectionRefreshInterval)
	}

	known := KnownSectionNames()
	knownSet := make(map[string]struct{}, len(known))
	for _, name := range known {
		knownSet[name] = struct{}{}
	}

	seen := make(map[string]struct{}, len(disabled))
	normalized := make([]string, 0, len(disabled))
	for _, entry := range disabled {
		for _, name := range strings.Split(entry, ",") {
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			if _, ok := knownSet[name]; !ok {
				return 0, nil, fmt.Errorf("unknown section %q: known sections are %s",
					name, strings.Join(known, ", "))
			}
			if _, ok := seen[name]; ok {
				continue
			}
			seen[name] = struct{}{}
			normalized = append(normalized, name)
		}
	}

	return interval, normalized, nil
}

// ConfigureSectionRefresh sets the background section refresh interval and
// the sections whose background refresh is disabled.
//
// interval: 0 disables the background refresh entirely; any other value must
// be at least MinSectionRefreshInterval. A never-configured API uses
// SectionRefreshInterval (5m).
//
// disabled: section names (see pluginSectionWriters); comma-separated entries,
// whitespace, empty entries and duplicates are normalized. Passing no names
// clears the set.
//
// On error nothing changes: the previous settings stay in effect.
//
// It is startup-only and must be called before CacheManager.Start. It is not
// safe for concurrent use with CacheSectionRead; the daemon configures it once
// while wiring, so no lock is taken.
func (a *API) ConfigureSectionRefresh(interval time.Duration, disabled []string) error {
	normalizedInterval, sections, err := ValidateSectionRefresh(interval, disabled)
	if err != nil {
		return err
	}

	a.sectionRefresh = sectionRefreshSettings{
		interval:    normalizedInterval,
		intervalSet: true,
		disabled:    make(map[string]struct{}, len(sections)),
	}
	for _, section := range sections {
		a.sectionRefresh.disabled[section] = struct{}{}
	}
	return nil
}
