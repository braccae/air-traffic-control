package alertsapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

// fakeSettings is an in-memory Settings with injectable failures and a Save
// counter, so a rejected request can assert that nothing was persisted.
type fakeSettings struct {
	values  map[string]any
	loadErr error
	saveErr error
	saves   int
	saved   map[string]any
}

func (f *fakeSettings) Load(string) (map[string]any, error) {
	if f.loadErr != nil {
		return nil, f.loadErr
	}
	out := make(map[string]any, len(f.values))
	for key, value := range f.values {
		out[key] = value
	}
	return out, nil
}

func (f *fakeSettings) Save(_ string, values map[string]any) error {
	if f.saveErr != nil {
		return f.saveErr
	}
	f.saves++
	f.saved = values
	// Merge like the real store's upsert: fields not in values stay stored.
	if f.values == nil {
		f.values = make(map[string]any, len(values))
	}
	for key, value := range values {
		f.values[key] = value
	}
	return nil
}

func newSettingsAPI(t *testing.T, settings Settings) *API {
	t.Helper()
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	api, err := NewAPI(Options{Store: store, Settings: settings})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	return api
}

type settingsBody struct {
	Success        bool                          `json:"success"`
	Thresholds     map[string]float64            `json:"thresholds"`
	Defaults       map[string]float64            `json:"defaults"`
	HostThresholds map[string]map[string]float64 `json:"hostThresholds"`
	Error          string                        `json:"error"`
}

func callSettings(t *testing.T, api *API, method, body string) (*httptest.ResponseRecorder, settingsBody) {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(method, "/api/alerts/settings", strings.NewReader(body)))
	var decoded settingsBody
	if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return rec, decoded
}

func thresholdsOf(body settingsBody) Thresholds {
	return Thresholds{
		DiskWarning:  body.Thresholds["disk_warn"],
		DiskCritical: body.Thresholds["disk_crit"],
		PoolWarning:  body.Thresholds["pool_warn"],
		PoolCritical: body.Thresholds["pool_crit"],
		CPUWarning:   body.Thresholds["cpu_warn"],
		CPUCritical:  body.Thresholds["cpu_crit"],
	}
}

func assertSettings(t *testing.T, body settingsBody, want Thresholds) {
	t.Helper()
	if got := thresholdsOf(body); got != want {
		t.Fatalf("thresholds = %+v, want %+v (payload %+v)", got, want, body)
	}
	if body.Defaults["disk_warn"] != UsageWarningPercent || body.Defaults["disk_crit"] != UsageCriticalPercent ||
		body.Defaults["pool_warn"] != UsageWarningPercent || body.Defaults["pool_crit"] != UsageCriticalPercent ||
		body.Defaults["cpu_warn"] != CPUTempWarningC || body.Defaults["cpu_crit"] != CPUTempCriticalC {
		t.Fatalf("defaults = %+v, want the built-in set", body.Defaults)
	}
}

func TestAlertSettingsWithoutStore(t *testing.T) {
	api := newSettingsAPI(t, nil)

	rec, body := callSettings(t, api, http.MethodGet, "")
	if rec.Code != http.StatusOK || !body.Success {
		t.Fatalf("GET with nil settings = %d %+v", rec.Code, body)
	}
	assertSettings(t, body, DefaultThresholds())

	rec, body = callSettings(t, api, http.MethodPut, `{"disk_warn":80}`)
	if rec.Code != http.StatusServiceUnavailable || body.Error != "settings store unavailable" {
		t.Fatalf("PUT with nil settings = %d %+v, want 503", rec.Code, body)
	}

	rec, body = callSettings(t, api, http.MethodPut, `{"cpu_warn":80}`)
	if rec.Code != http.StatusServiceUnavailable || body.Error != "settings store unavailable" {
		t.Fatalf("PUT cpu_warn with nil settings = %d %+v, want 503", rec.Code, body)
	}

	// Every other method is rejected before the store is consulted.
	rec, body = callSettings(t, api, http.MethodPost, "")
	if rec.Code != http.StatusMethodNotAllowed || body.Error != "Method not allowed" {
		t.Fatalf("POST /api/alerts/settings = %d %+v, want 405", rec.Code, body)
	}
}

func TestAlertSettingsGetMergesAndFallsBack(t *testing.T) {
	cases := []struct {
		name   string
		stored map[string]any
		want   Thresholds
	}{
		{"stored set", map[string]any{"disk_warn": 80.0, "disk_crit": 90.0, "pool_warn": 85.0, "pool_crit": 92.0},
			Thresholds{DiskWarning: 80, DiskCritical: 90, PoolWarning: 85, PoolCritical: 92, CPUWarning: 85, CPUCritical: 95}},
		{"stored cpu set", map[string]any{"cpu_warn": 70.0, "cpu_crit": 80.0},
			Thresholds{DiskWarning: 90, DiskCritical: 95, PoolWarning: 90, PoolCritical: 95, CPUWarning: 70, CPUCritical: 80}},
		{"json.Number", map[string]any{"disk_warn": json.Number("81.5")}, Thresholds{DiskWarning: 81.5, DiskCritical: 95, PoolWarning: 90, PoolCritical: 95, CPUWarning: 85, CPUCritical: 95}},
		{"int", map[string]any{"disk_warn": int(82)}, Thresholds{DiskWarning: 82, DiskCritical: 95, PoolWarning: 90, PoolCritical: 95, CPUWarning: 85, CPUCritical: 95}},
		{"int64", map[string]any{"disk_warn": int64(83)}, Thresholds{DiskWarning: 83, DiskCritical: 95, PoolWarning: 90, PoolCritical: 95, CPUWarning: 85, CPUCritical: 95}},
		{"numeric string", map[string]any{"disk_warn": " 84.5 "}, Thresholds{DiskWarning: 84.5, DiskCritical: 95, PoolWarning: 90, PoolCritical: 95, CPUWarning: 85, CPUCritical: 95}},
		{"unparseable field", map[string]any{"disk_warn": "oops"}, DefaultThresholds()},
		{"unparseable cpu field", map[string]any{"cpu_warn": "abc"}, DefaultThresholds()},
		{"wrong type", map[string]any{"pool_crit": true}, DefaultThresholds()},
		{"out of range", map[string]any{"disk_warn": 0.0}, DefaultThresholds()},
		{"cpu out of range", map[string]any{"cpu_warn": 0.0}, DefaultThresholds()},
		{"ordering", map[string]any{"disk_warn": 96.0, "disk_crit": 95.0}, DefaultThresholds()},
		{"cpu ordering", map[string]any{"cpu_warn": 90.0, "cpu_crit": 80.0}, DefaultThresholds()},
		{"partial valid set", map[string]any{"disk_warn": 80.0, "pool_crit": "bad"},
			Thresholds{DiskWarning: 80, DiskCritical: 95, PoolWarning: 90, PoolCritical: 95, CPUWarning: 85, CPUCritical: 95}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec, body := callSettings(t, newSettingsAPI(t, &fakeSettings{values: tc.stored}), http.MethodGet, "")
			if rec.Code != http.StatusOK {
				t.Fatalf("GET = %d: %s", rec.Code, rec.Body.String())
			}
			assertSettings(t, body, tc.want)
		})
	}
}

func TestAlertSettingsPutMergesPersistsAndReadsBack(t *testing.T) {
	settings := &fakeSettings{values: map[string]any{"disk_warn": 80.0}}
	api := newSettingsAPI(t, settings)

	rec, body := callSettings(t, api, http.MethodPut, `{"pool_crit":97}`)
	if rec.Code != http.StatusOK || !body.Success {
		t.Fatalf("PUT = %d %+v", rec.Code, body)
	}
	want := Thresholds{DiskWarning: 80, DiskCritical: 95, PoolWarning: 90, PoolCritical: 97, CPUWarning: 85, CPUCritical: 95}
	assertSettings(t, body, want)

	// Every value is persisted, not just the one in the body, plus the (empty)
	// per-host map.
	if settings.saves != 1 || len(settings.saved) != 7 {
		t.Fatalf("saved = %+v after %d saves, want all six global fields plus host_thresholds once", settings.saved, settings.saves)
	}

	_, got := callSettings(t, api, http.MethodGet, "")
	assertSettings(t, got, want)
}

// TestAlertSettingsCPUThresholdsRoundTrip covers the CPU fields end to end: a
// PUT persists them next to the untouched disk/pool defaults, GET reads them
// back, and a later partial PUT that would break the ordering is rejected.
func TestAlertSettingsCPUThresholdsRoundTrip(t *testing.T) {
	settings := &fakeSettings{}
	api := newSettingsAPI(t, settings)

	want := Thresholds{DiskWarning: 90, DiskCritical: 95, PoolWarning: 90, PoolCritical: 95, CPUWarning: 70, CPUCritical: 80}
	rec, body := callSettings(t, api, http.MethodPut, `{"cpu_warn":70,"cpu_crit":80}`)
	if rec.Code != http.StatusOK || !body.Success {
		t.Fatalf("PUT cpu thresholds = %d %+v", rec.Code, body)
	}
	assertSettings(t, body, want)

	rec, got := callSettings(t, api, http.MethodGet, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d: %s", rec.Code, rec.Body.String())
	}
	assertSettings(t, got, want)

	// cpu_warn=90 merged over the stored cpu_crit=80 is invalid: it is
	// rejected and nothing new is saved.
	rec, body = callSettings(t, api, http.MethodPut, `{"cpu_warn":90}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(body.Error, "cpuWarning must be < cpuCritical") {
		t.Fatalf("PUT cpu_warn over stored cpu_crit = %d %+v, want 400 naming the ordering", rec.Code, body)
	}
	if settings.saves != 1 {
		t.Fatalf("saves = %d, want only the first PUT", settings.saves)
	}
}

// TestEvaluationThresholdsLogsOneCPUFallback pins the tolerant stored-value
// path: a stored cpu_warn that is not a number keeps the 85°C default and logs
// its reason exactly once, even across repeated evaluations.
func TestEvaluationThresholdsLogsOneCPUFallback(t *testing.T) {
	api := newSettingsAPI(t, &fakeSettings{values: map[string]any{"cpu_warn": "abc"}})

	for i := 0; i < 2; i++ {
		if got := api.evaluationThresholds(); got != DefaultThresholds() {
			t.Fatalf("evaluationThresholds call %d = %+v, want the defaults", i+1, got)
		}
	}
	if len(api.settingsLog.seen) != 1 {
		t.Fatalf("logged reasons = %v, want exactly one", api.settingsLog.seen)
	}
	if _, ok := api.settingsLog.seen["stored cpu_warn is not a number, using the default"]; !ok {
		t.Fatalf("logged reasons = %v, want the cpu_warn fallback", api.settingsLog.seen)
	}
}

func TestAlertSettingsPutRejectsInvalidBodiesWithoutSaving(t *testing.T) {
	for _, requestBody := range []string{
		`{"disk_warn":`,
		`not json`,
		`{"disk_warn":"high"}`,
		`{"disk_warn":0}`,
		`{"disk_warn":96,"disk_crit":95}`,
		`{"pool_warn":95,"pool_crit":95}`,
		`{"cpu_warn":"hot"}`,
		`{"cpu_warn":0}`,
		`{"cpu_crit":151}`,
		`{"cpu_warn":95,"cpu_crit":95}`,
	} {
		t.Run(requestBody, func(t *testing.T) {
			settings := &fakeSettings{}
			rec, body := callSettings(t, newSettingsAPI(t, settings), http.MethodPut, requestBody)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("PUT %s = %d, want 400: %s", requestBody, rec.Code, rec.Body.String())
			}
			if body.Error == "" {
				t.Fatalf("PUT %s returned no error text: %+v", requestBody, body)
			}
			if settings.saves != 0 || settings.saved != nil {
				t.Fatalf("PUT %s saved %+v (%d saves), want nothing", requestBody, settings.saved, settings.saves)
			}
		})
	}
}

func TestAlertSettingsStoreErrors(t *testing.T) {
	loadErr := &fakeSettings{loadErr: errors.New("db gone")}
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		rec, body := callSettings(t, newSettingsAPI(t, loadErr), method, `{"disk_warn":80}`)
		if rec.Code != http.StatusInternalServerError || !strings.Contains(body.Error, "db gone") {
			t.Fatalf("%s with a load error = %d %+v, want 500", method, rec.Code, body)
		}
	}
	if loadErr.saves != 0 {
		t.Fatalf("saves = %d, want none", loadErr.saves)
	}

	rec, body := callSettings(t, newSettingsAPI(t, &fakeSettings{saveErr: errors.New("disk full")}), http.MethodPut, `{"disk_warn":80}`)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(body.Error, "disk full") {
		t.Fatalf("PUT with a save error = %d %+v, want 500", rec.Code, body)
	}
}
