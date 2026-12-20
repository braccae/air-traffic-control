package plugin_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/system/ups"
)

// backdateSection moves a cached section's updated_at into the past so the
// background refresh freshness gate can be exercised without sleeping.
func backdateSection(t *testing.T, store *hostcache.Store, hostID, section string, age time.Duration) {
	t.Helper()
	res, err := store.SQLDB().Exec(
		`UPDATE host_section_cache SET updated_at = ? WHERE host_id = ? AND section = ?`,
		time.Now().Add(-age).UnixMilli(), hostID, section,
	)
	if err != nil {
		t.Fatalf("backdate %s/%s: %v", hostID, section, err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("backdate %s/%s: rows=%d err=%v, want exactly 1 row", hostID, section, n, err)
	}
}

// seedOldSection stores a cached payload and backdates it by age.
func seedOldSection(t *testing.T, store *hostcache.Store, hostID, section string, age time.Duration) {
	t.Helper()
	if err := store.UpsertHostSection(hostID, section, json.RawMessage(`{"state":"cached"}`)); err != nil {
		t.Fatalf("UpsertHostSection(%s): %v", section, err)
	}
	backdateSection(t, store, hostID, section, age)
}

// newCountedReader registers a Reader for pluginID that counts its reads.
func newCountedReader(t *testing.T, reg *plugin.Registry, pluginID string, reads *atomic.Int64) {
	t.Helper()
	kind, name, ok := strings.Cut(pluginID, "/")
	if !ok {
		t.Fatalf("plugin id %q is not <kind>/<name>", pluginID)
	}
	mustRegisterPlugin(t, reg, &fakeReaderPlugin{
		fakePlugin: fakePlugin{meta: plugin.Meta{ID: pluginID, Kind: plugin.Kind(kind), Name: name}},
		readFn: func(context.Context, plugin.Runner, plugin.HostFacts) (any, error) {
			reads.Add(1)
			return map[string]string{"plugin": pluginID}, nil
		},
	})
}

func TestAPI_CacheSectionReadDefaultInterval(t *testing.T) {
	t.Run("section older than five minutes is refreshed", func(t *testing.T) {
		store := newSectionCacheStore(t)
		const hostID = "host-interval-default-old"
		seedSectionHost(t, store, hostID)
		seedOldSection(t, store, hostID, "ups", 6*time.Minute)

		var reads atomic.Int64
		reg := plugin.NewRegistry()
		newCountedReader(t, reg, "system/ups", &reads)
		api := newSectionCacheAPI(t, reg, newMemoryNodeResolver(), upsCommandRunner{}, store)

		stored, err := api.CacheSectionRead(context.Background(), sectionHostFacts(hostID), upsCommandRunner{}, "system/ups")
		if err != nil {
			t.Fatalf("CacheSectionRead: %v", err)
		}
		if !stored {
			t.Fatal("CacheSectionRead = false, want true for a section older than the default interval")
		}
		if got := reads.Load(); got != 1 {
			t.Fatalf("reads = %d, want 1", got)
		}
	})

	t.Run("one minute old is skipped", func(t *testing.T) {
		store := newSectionCacheStore(t)
		const hostID = "host-interval-default-fresh"
		seedSectionHost(t, store, hostID)
		seedOldSection(t, store, hostID, "ups", time.Minute)

		var reads atomic.Int64
		reg := plugin.NewRegistry()
		newCountedReader(t, reg, "system/ups", &reads)
		api := newSectionCacheAPI(t, reg, newMemoryNodeResolver(), upsCommandRunner{}, store)

		stored, err := api.CacheSectionRead(context.Background(), sectionHostFacts(hostID), upsCommandRunner{}, "system/ups")
		if err != nil {
			t.Fatalf("CacheSectionRead: %v", err)
		}
		if stored {
			t.Fatal("CacheSectionRead = true, want false inside the default five-minute window")
		}
		if got := reads.Load(); got != 0 {
			t.Fatalf("reads = %d, want 0 inside the default window", got)
		}
	})
}

func TestAPI_CacheSectionReadConfiguredInterval(t *testing.T) {
	t.Run("ten minutes old is skipped with a one hour interval", func(t *testing.T) {
		store := newSectionCacheStore(t)
		const hostID = "host-interval-hour-fresh"
		seedSectionHost(t, store, hostID)
		seedOldSection(t, store, hostID, "ups", 10*time.Minute)

		var reads atomic.Int64
		reg := plugin.NewRegistry()
		newCountedReader(t, reg, "system/ups", &reads)
		api := newSectionCacheAPI(t, reg, newMemoryNodeResolver(), upsCommandRunner{}, store)
		if err := api.ConfigureSectionRefresh(time.Hour, nil); err != nil {
			t.Fatalf("ConfigureSectionRefresh: %v", err)
		}

		stored, err := api.CacheSectionRead(context.Background(), sectionHostFacts(hostID), upsCommandRunner{}, "system/ups")
		if err != nil {
			t.Fatalf("CacheSectionRead: %v", err)
		}
		if stored {
			t.Fatal("CacheSectionRead = true, want false for a 10m-old section with a 1h interval")
		}
		if got := reads.Load(); got != 0 {
			t.Fatalf("reads = %d, want 0", got)
		}
	})

	t.Run("sixty one minutes old is refreshed with a one hour interval", func(t *testing.T) {
		store := newSectionCacheStore(t)
		const hostID = "host-interval-hour-old"
		seedSectionHost(t, store, hostID)
		seedOldSection(t, store, hostID, "ups", 61*time.Minute)

		var reads atomic.Int64
		reg := plugin.NewRegistry()
		newCountedReader(t, reg, "system/ups", &reads)
		api := newSectionCacheAPI(t, reg, newMemoryNodeResolver(), upsCommandRunner{}, store)
		if err := api.ConfigureSectionRefresh(time.Hour, nil); err != nil {
			t.Fatalf("ConfigureSectionRefresh: %v", err)
		}

		stored, err := api.CacheSectionRead(context.Background(), sectionHostFacts(hostID), upsCommandRunner{}, "system/ups")
		if err != nil {
			t.Fatalf("CacheSectionRead: %v", err)
		}
		if !stored {
			t.Fatal("CacheSectionRead = false, want true for a 61m-old section with a 1h interval")
		}
		if got := reads.Load(); got != 1 {
			t.Fatalf("reads = %d, want 1", got)
		}
	})
}

func TestAPI_CacheSectionReadZeroIntervalDisables(t *testing.T) {
	store := newSectionCacheStore(t)
	const hostID = "host-interval-zero"
	seedSectionHost(t, store, hostID)
	seedOldSection(t, store, hostID, "ups", time.Hour)
	seedOldSection(t, store, hostID, "service", time.Hour)

	var upsReads, serviceReads atomic.Int64
	reg := plugin.NewRegistry()
	newCountedReader(t, reg, "system/ups", &upsReads)
	newCountedReader(t, reg, "system/service", &serviceReads)
	api := newSectionCacheAPI(t, reg, newMemoryNodeResolver(), upsCommandRunner{}, store)
	if err := api.ConfigureSectionRefresh(0, nil); err != nil {
		t.Fatalf("ConfigureSectionRefresh: %v", err)
	}

	for _, pluginID := range []string{"system/ups", "system/service"} {
		stored, err := api.CacheSectionRead(context.Background(), sectionHostFacts(hostID), upsCommandRunner{}, pluginID)
		if err != nil {
			t.Fatalf("CacheSectionRead(%s): %v", pluginID, err)
		}
		if stored {
			t.Fatalf("CacheSectionRead(%s) = true, want false with a zero interval", pluginID)
		}
	}
	if got := upsReads.Load(); got != 0 {
		t.Fatalf("ups reads = %d, want 0", got)
	}
	if got := serviceReads.Load(); got != 0 {
		t.Fatalf("service reads = %d, want 0", got)
	}
	for _, section := range []string{"ups", "service"} {
		entry, ok, err := store.GetHostSection(hostID, section)
		if err != nil || !ok {
			t.Fatalf("GetHostSection(%s): ok=%v err=%v", section, ok, err)
		}
		if string(entry.DataJSON) != `{"state":"cached"}` {
			t.Fatalf("%s section was rewritten with refresh disabled: %s", section, entry.DataJSON)
		}
	}
}

func TestAPI_CacheSectionReadDisabledSection(t *testing.T) {
	store := newSectionCacheStore(t)
	const hostID = "host-section-disabled"
	seedSectionHost(t, store, hostID)
	seedOldSection(t, store, hostID, "ups", time.Hour)
	seedOldSection(t, store, hostID, "service", time.Hour)

	var upsReads, serviceReads atomic.Int64
	reg := plugin.NewRegistry()
	newCountedReader(t, reg, "system/ups", &upsReads)
	newCountedReader(t, reg, "system/service", &serviceReads)
	api := newSectionCacheAPI(t, reg, newMemoryNodeResolver(), upsCommandRunner{}, store)
	if err := api.ConfigureSectionRefresh(plugin.SectionRefreshInterval, []string{"ups"}); err != nil {
		t.Fatalf("ConfigureSectionRefresh: %v", err)
	}

	stored, err := api.CacheSectionRead(context.Background(), sectionHostFacts(hostID), upsCommandRunner{}, "system/ups")
	if err != nil {
		t.Fatalf("CacheSectionRead(system/ups): %v", err)
	}
	if stored || upsReads.Load() != 0 {
		t.Fatalf("disabled ups section was refreshed: stored=%v reads=%d", stored, upsReads.Load())
	}

	stored, err = api.CacheSectionRead(context.Background(), sectionHostFacts(hostID), upsCommandRunner{}, "system/service")
	if err != nil {
		t.Fatalf("CacheSectionRead(system/service): %v", err)
	}
	if !stored || serviceReads.Load() != 1 {
		t.Fatalf("service section was not refreshed: stored=%v reads=%d", stored, serviceReads.Load())
	}
}

func TestAPI_ConfigureSectionRefreshNormalizesDisabledSections(t *testing.T) {
	_, sections, err := plugin.ValidateSectionRefresh(plugin.SectionRefreshInterval, []string{" ups,ups "})
	if err != nil {
		t.Fatalf("ValidateSectionRefresh: %v", err)
	}
	if len(sections) != 1 || sections[0] != "ups" {
		t.Fatalf("normalized sections = %v, want [ups]", sections)
	}

	store := newSectionCacheStore(t)
	const hostID = "host-section-normalized"
	seedSectionHost(t, store, hostID)
	seedOldSection(t, store, hostID, "ups", time.Hour)

	var reads atomic.Int64
	reg := plugin.NewRegistry()
	newCountedReader(t, reg, "system/ups", &reads)
	api := newSectionCacheAPI(t, reg, newMemoryNodeResolver(), upsCommandRunner{}, store)
	if err := api.ConfigureSectionRefresh(plugin.SectionRefreshInterval, []string{" ups,ups "}); err != nil {
		t.Fatalf("ConfigureSectionRefresh: %v", err)
	}

	stored, err := api.CacheSectionRead(context.Background(), sectionHostFacts(hostID), upsCommandRunner{}, "system/ups")
	if err != nil {
		t.Fatalf("CacheSectionRead: %v", err)
	}
	if stored || reads.Load() != 0 {
		t.Fatalf("normalized disabled ups section was refreshed: stored=%v reads=%d", stored, reads.Load())
	}
}

func TestAPI_ConfigureSectionRefreshUnknownSectionKeepsPrevious(t *testing.T) {
	store := newSectionCacheStore(t)
	const hostID = "host-section-unknown"
	seedSectionHost(t, store, hostID)
	seedOldSection(t, store, hostID, "ups", 2*time.Hour)
	seedOldSection(t, store, hostID, "service", 10*time.Minute)

	var upsReads, serviceReads atomic.Int64
	reg := plugin.NewRegistry()
	newCountedReader(t, reg, "system/ups", &upsReads)
	newCountedReader(t, reg, "system/service", &serviceReads)
	api := newSectionCacheAPI(t, reg, newMemoryNodeResolver(), upsCommandRunner{}, store)
	if err := api.ConfigureSectionRefresh(time.Hour, []string{"ups"}); err != nil {
		t.Fatalf("ConfigureSectionRefresh: %v", err)
	}

	err := api.ConfigureSectionRefresh(plugin.SectionRefreshInterval, []string{"bogus"})
	if err == nil {
		t.Fatal("ConfigureSectionRefresh(unknown section) = nil, want an error")
	}
	for _, want := range []string{"bogus", "ups", "service"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q does not mention %q", err, want)
		}
	}

	// The previous settings must still apply: ups stays disabled and service
	// stays under the one hour interval (a 10m-old section would refresh under
	// the default five minutes).
	if stored, err := api.CacheSectionRead(context.Background(), sectionHostFacts(hostID), upsCommandRunner{}, "system/ups"); err != nil || stored || upsReads.Load() != 0 {
		t.Fatalf("ups after failed configure: stored=%v reads=%d err=%v", stored, upsReads.Load(), err)
	}
	if stored, err := api.CacheSectionRead(context.Background(), sectionHostFacts(hostID), upsCommandRunner{}, "system/service"); err != nil || stored || serviceReads.Load() != 0 {
		t.Fatalf("service after failed configure: stored=%v reads=%d err=%v", stored, serviceReads.Load(), err)
	}
}

func TestAPI_ConfigureSectionRefreshRejectsInvalidInterval(t *testing.T) {
	for _, interval := range []time.Duration{-time.Second, time.Second} {
		t.Run(interval.String(), func(t *testing.T) {
			store := newSectionCacheStore(t)
			const hostID = "host-section-invalid-interval"
			seedSectionHost(t, store, hostID)
			seedOldSection(t, store, hostID, "service", 10*time.Minute)

			var serviceReads atomic.Int64
			reg := plugin.NewRegistry()
			newCountedReader(t, reg, "system/service", &serviceReads)
			api := newSectionCacheAPI(t, reg, newMemoryNodeResolver(), upsCommandRunner{}, store)
			if err := api.ConfigureSectionRefresh(time.Hour, []string{"ups"}); err != nil {
				t.Fatalf("ConfigureSectionRefresh: %v", err)
			}

			err := api.ConfigureSectionRefresh(interval, nil)
			if err == nil {
				t.Fatalf("ConfigureSectionRefresh(%s) = nil, want an error", interval)
			}
			for _, want := range []string{interval.String(), plugin.MinSectionRefreshInterval.String()} {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error %q does not mention %q", err, want)
				}
			}

			// The one hour interval set before the failure must still apply.
			stored, readErr := api.CacheSectionRead(context.Background(), sectionHostFacts(hostID), upsCommandRunner{}, "system/service")
			if readErr != nil {
				t.Fatalf("CacheSectionRead: %v", readErr)
			}
			if stored || serviceReads.Load() != 0 {
				t.Fatalf("service after failed configure: stored=%v reads=%d, want the previous 1h interval", stored, serviceReads.Load())
			}
		})
	}
}

func TestAPI_PluginReadCachesDisabledSection(t *testing.T) {
	store := newSectionCacheStore(t)
	const hostID = "host-section-disabled-explicit"
	seedSectionHost(t, store, hostID)

	reg := plugin.NewRegistry()
	mustRegisterPlugin(t, reg, ups.New())
	api := newSectionCacheAPI(t, reg, plugin.NewStoreNodeResolver(store), upsCommandRunner{}, store)
	if err := api.ConfigureSectionRefresh(0, []string{"ups"}); err != nil {
		t.Fatalf("ConfigureSectionRefresh: %v", err)
	}

	rec := getPluginRead(t, api, "/api/nodes/"+hostID+"/plugins/system/ups")
	if rec.Code != http.StatusOK {
		t.Fatalf("UPS read = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	entry, ok, err := store.GetHostSection(hostID, "ups")
	if err != nil {
		t.Fatalf("GetHostSection: %v", err)
	}
	if !ok {
		t.Fatal("explicit read of a disabled section was not cached")
	}
	var payload map[string]any
	if err := json.Unmarshal(entry.DataJSON, &payload); err != nil {
		t.Fatalf("decode cached ups section: %v", err)
	}
	if len(payload) == 0 {
		t.Fatalf("cached ups section is empty: %s", entry.DataJSON)
	}
}
