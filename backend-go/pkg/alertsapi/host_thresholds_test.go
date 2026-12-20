package alertsapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

// hostSettingsValues wraps a raw per-host map as the settings page field.
func hostSettingsValues(hosts map[string]any) map[string]any {
	return map[string]any{hostThresholdsField: hosts}
}

// assertHostThresholds compares the decoded per-host map with want.
func assertHostThresholds(t *testing.T, got, want map[string]map[string]float64) {
	t.Helper()
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("hostThresholds = %+v, want %+v", got, want)
	}
}

// assertIssues checks that got carries want (in order), each as a substring.
func assertIssues(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("issues = %q, want %q", got, want)
	}
	for i := range want {
		if !strings.Contains(got[i], want[i]) {
			t.Fatalf("issue %d = %q, want it to contain %q (all: %q)", i, got[i], want[i], got)
		}
	}
}

func TestResolveStoredHostThresholds(t *testing.T) {
	longID := strings.Repeat("a", 129)
	cases := []struct {
		name string
		raw  any
		want hostThresholdOverrides
		// issues are matched as substrings, in order.
		issues []string
	}{
		{name: "absent", raw: nil, want: hostThresholdOverrides{}},
		{
			name:   "wrong container",
			raw:    "nope",
			want:   hostThresholdOverrides{},
			issues: []string{"stored host_thresholds is not an object"},
		},
		{
			name:   "host entry is not an object",
			raw:    map[string]any{"hosts": "nope"},
			want:   hostThresholdOverrides{},
			issues: []string{`entry for "hosts" is not an object`},
		},
		{
			name:   "non-numeric value",
			raw:    map[string]any{"h1": map[string]any{"disk_warn": "high"}},
			want:   hostThresholdOverrides{},
			issues: []string{"disk_warn is not a number"},
		},
		{
			name:   "wrong value type",
			raw:    map[string]any{"h1": map[string]any{"disk_warn": true}},
			want:   hostThresholdOverrides{},
			issues: []string{"disk_warn is not a number"},
		},
		{
			name:   "unknown key keeps known ones",
			raw:    map[string]any{"h1": map[string]any{"bogus": 80.0, "disk_warn": 80.0}},
			want:   hostThresholdOverrides{"h1": {"disk_warn": 80}},
			issues: []string{`unknown threshold "bogus"`},
		},
		{
			name: "numeric string",
			raw:  map[string]any{"h1": map[string]any{"disk_warn": " 84.5 "}},
			want: hostThresholdOverrides{"h1": {"disk_warn": 84.5}},
		},
		{
			name: "json Number",
			raw:  map[string]any{"h1": map[string]any{"disk_warn": json.Number("81.5")}},
			want: hostThresholdOverrides{"h1": {"disk_warn": 81.5}},
		},
		{
			name:   "out of range",
			raw:    map[string]any{"h1": map[string]any{"disk_warn": 101.0}},
			want:   hostThresholdOverrides{},
			issues: []string{"must be in (0, 100]"},
		},
		{
			name:   "invalid merged set",
			raw:    map[string]any{"h1": map[string]any{"disk_warn": 99.0}},
			want:   hostThresholdOverrides{},
			issues: []string{`stored host_thresholds for "h1" is invalid (diskWarning must be < diskCritical)`},
		},
		{
			name:   "blank host id",
			raw:    map[string]any{" ": map[string]any{"disk_warn": 80.0}},
			want:   hostThresholdOverrides{},
			issues: []string{"blank host ID"},
		},
		{
			name:   "long host id",
			raw:    map[string]any{longID: map[string]any{"disk_warn": 80.0}},
			want:   hostThresholdOverrides{},
			issues: []string{"longer than 128 characters"},
		},
		{
			name: "duplicate after trim",
			raw: map[string]any{
				"h1":   map[string]any{"disk_warn": 80.0},
				" h1 ": map[string]any{"disk_warn": 80.0},
			},
			want:   hostThresholdOverrides{"h1": {"disk_warn": 80}},
			issues: []string{`duplicate host ID "h1"`},
		},
		{
			name: "typed map",
			raw:  hostThresholdOverrides{"h1": {"cpu_warn": 70}},
			want: hostThresholdOverrides{"h1": {"cpu_warn": 70}},
		},
		{
			name: "plain typed map",
			raw:  map[string]map[string]float64{"h1": {"cpu_warn": 70}},
			want: hostThresholdOverrides{"h1": {"cpu_warn": 70}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, issues := resolveStoredHostThresholds(tc.raw, DefaultThresholds())
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("hosts = %+v, want %+v (issues %q)", got, tc.want, issues)
			}
			assertIssues(t, issues, tc.issues)
		})
	}
}

// TestResolveStoredHostThresholdsCapsHosts pins the 200-host ceiling on the
// tolerant read: 201 stored hosts keep the first 200 sorted entries and report
// one issue.
func TestResolveStoredHostThresholdsCapsHosts(t *testing.T) {
	raw := map[string]any{}
	for i := 0; i <= maxHostThresholdHosts; i++ {
		raw[fmt.Sprintf("h%03d", i)] = map[string]any{"disk_warn": 80.0}
	}
	got, issues := resolveStoredHostThresholds(raw, DefaultThresholds())
	if len(got) != maxHostThresholdHosts {
		t.Fatalf("hosts = %d, want %d", len(got), maxHostThresholdHosts)
	}
	assertIssues(t, issues, []string{"has 201 hosts (max 200)"})
	if _, ok := got["h200"]; ok {
		t.Fatal("h200 should be beyond the cap")
	}
}

func TestAlertSettingsHostThresholdsGET(t *testing.T) {
	// No store entries: hostThresholds is {} on the wire, never null.
	rec, body := callSettings(t, newSettingsAPI(t, &fakeSettings{}), http.MethodGet, "")
	if rec.Code != http.StatusOK || !body.Success {
		t.Fatalf("GET = %d %+v", rec.Code, body)
	}
	if body.HostThresholds == nil || len(body.HostThresholds) != 0 {
		t.Fatalf("hostThresholds = %+v, want an empty map", body.HostThresholds)
	}
	if !strings.Contains(rec.Body.String(), `"hostThresholds":{}`) {
		t.Fatalf("empty hostThresholds is not {}: %s", rec.Body.String())
	}

	// Stored partials are returned as stored, numeric strings decoded.
	settings := &fakeSettings{values: hostSettingsValues(map[string]any{
		"node-a": map[string]any{"disk_warn": 80.0},
		"node-b": map[string]any{"cpu_warn": "70"},
	})}
	_, body = callSettings(t, newSettingsAPI(t, settings), http.MethodGet, "")
	assertHostThresholds(t, body.HostThresholds, map[string]map[string]float64{
		"node-a": {"disk_warn": 80},
		"node-b": {"cpu_warn": 70},
	})

	// A wrong stored container degrades to {} instead of failing the GET.
	settings = &fakeSettings{values: hostSettingsValues(map[string]any{"hosts": "nope"})}
	rec, body = callSettings(t, newSettingsAPI(t, settings), http.MethodGet, "")
	if rec.Code != http.StatusOK || len(body.HostThresholds) != 0 {
		t.Fatalf("GET with a malformed stored entry = %d %+v, want 200 and {}", rec.Code, body)
	}
}

func TestAlertSettingsHostThresholdsPutRoundTrip(t *testing.T) {
	settings := &fakeSettings{}
	api := newSettingsAPI(t, settings)

	rec, body := callSettings(t, api, http.MethodPut, `{"hostThresholds":{"node-a":{"disk_warn":80},"node-b":{"cpu_warn":70}}}`)
	if rec.Code != http.StatusOK || !body.Success {
		t.Fatalf("PUT hostThresholds = %d %+v", rec.Code, body)
	}
	want := map[string]map[string]float64{
		"node-a": {"disk_warn": 80},
		"node-b": {"cpu_warn": 70},
	}
	assertHostThresholds(t, body.HostThresholds, want)
	if _, ok := settings.saved[hostThresholdsField]; !ok {
		t.Fatalf("saved = %+v, want host_thresholds persisted", settings.saved)
	}

	_, body = callSettings(t, api, http.MethodGet, "")
	assertHostThresholds(t, body.HostThresholds, want)

	// A partial global update keeps the stored host map.
	rec, body = callSettings(t, api, http.MethodPut, `{"disk_warn":75}`)
	if rec.Code != http.StatusOK || body.Thresholds["disk_warn"] != 75 {
		t.Fatalf("PUT disk_warn = %d %+v", rec.Code, body)
	}
	assertHostThresholds(t, body.HostThresholds, want)

	// A present host map replaces the whole stored map.
	rec, body = callSettings(t, api, http.MethodPut, `{"hostThresholds":{"node-c":{"pool_warn":80}}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT replace = %d %s", rec.Code, rec.Body.String())
	}
	assertHostThresholds(t, body.HostThresholds, map[string]map[string]float64{"node-c": {"pool_warn": 80}})

	// An absent host map keeps it.
	rec, body = callSettings(t, api, http.MethodPut, `{"cpu_warn":80}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT cpu_warn = %d %s", rec.Code, rec.Body.String())
	}
	assertHostThresholds(t, body.HostThresholds, map[string]map[string]float64{"node-c": {"pool_warn": 80}})

	// {} clears every override.
	rec, body = callSettings(t, api, http.MethodPut, `{"hostThresholds":{}}`)
	if rec.Code != http.StatusOK || len(body.HostThresholds) != 0 {
		t.Fatalf("PUT clear = %d %+v, want no host overrides", rec.Code, body)
	}
	_, body = callSettings(t, api, http.MethodGet, "")
	if body.HostThresholds == nil || len(body.HostThresholds) != 0 {
		t.Fatalf("GET after clear = %+v, want {}", body.HostThresholds)
	}
}

// hostThresholdsBody renders a hostThresholds PUT body.
func hostThresholdsBody(t *testing.T, hosts map[string]map[string]float64) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"hostThresholds": hosts})
	if err != nil {
		t.Fatalf("marshal hosts: %v", err)
	}
	return string(raw)
}

func TestAlertSettingsHostThresholdsPutRejects(t *testing.T) {
	tooMany := map[string]map[string]float64{}
	for i := 0; i <= maxHostThresholdHosts; i++ {
		tooMany[fmt.Sprintf("h%03d", i)] = map[string]float64{"disk_warn": 80}
	}
	cases := []struct {
		name string
		body string
		want string
	}{
		{name: "blank host id", body: `{"hostThresholds":{" ":{"disk_warn":80}}}`, want: "must not be blank"},
		{name: "duplicate after trim", body: `{"hostThresholds":{"h1":{"disk_warn":80}," h1 ":{"disk_warn":81}}}`, want: `duplicate host ID "h1"`},
		{name: "129 character id", body: hostThresholdsBody(t, map[string]map[string]float64{strings.Repeat("a", 129): {"disk_warn": 80}}), want: "longer than 128"},
		{name: "201 hosts", body: hostThresholdsBody(t, tooMany), want: "at most 200 hosts"},
		{name: "unknown field", body: `{"hostThresholds":{"h1":{"bogus":80}}}`, want: `unknown threshold "bogus"`},
		{name: "out of range", body: `{"hostThresholds":{"h1":{"disk_warn":101}}}`, want: "must be in (0, 100]"},
		{name: "cpu out of range", body: `{"hostThresholds":{"h1":{"cpu_warn":151}}}`, want: "must be in (0, 150]"},
		{name: "zero", body: `{"hostThresholds":{"h1":{"disk_warn":0}}}`, want: "must be in (0, 100]"},
		{name: "NaN", body: `{"hostThresholds":{"h1":{"disk_warn":"NaN"}}}`, want: "must be a finite number"},
		{name: "warning at critical", body: `{"hostThresholds":{"h1":{"disk_warn":96}}}`, want: `hostThresholds["h1"]`},
		{name: "warning at critical after global update", body: `{"disk_warn":80,"hostThresholds":{"h1":{"disk_crit":75}}}`, want: `hostThresholds["h1"]`},
		{name: "wrong host container", body: `{"hostThresholds":"nope"}`, want: "cannot unmarshal"},
		{name: "host value not an object", body: `{"hostThresholds":{"h1":"nope"}}`, want: "cannot unmarshal"},
		{name: "null host map", body: `{"hostThresholds":null}`, want: "must be an object"},
		{name: "null host entry", body: `{"hostThresholds":{"h1":null}}`, want: "must be an object"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings := &fakeSettings{}
			rec, body := callSettings(t, newSettingsAPI(t, settings), http.MethodPut, tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("PUT = %d, want 400: %s", rec.Code, rec.Body.String())
			}
			if body.Error == "" || !strings.Contains(body.Error, tc.want) {
				t.Fatalf("error = %q, want it to contain %q", body.Error, tc.want)
			}
			if settings.saves != 0 || settings.saved != nil || len(settings.values) != 0 {
				t.Fatalf("rejected PUT persisted %+v (%d saves)", settings.saved, settings.saves)
			}
		})
	}
}

// TestAlertSettingsPutGlobalUpdateRejectsStoredHostMerge covers a PUT that only
// changes a global field: the stored host partial is valid against the old
// global set but invalid against the new one, so the request is rejected.
func TestAlertSettingsPutGlobalUpdateRejectsStoredHostMerge(t *testing.T) {
	settings := &fakeSettings{values: hostSettingsValues(map[string]any{
		"node-a": map[string]any{"disk_crit": 92.0},
	})}
	rec, body := callSettings(t, newSettingsAPI(t, settings), http.MethodPut, `{"disk_warn":93}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(body.Error, `hostThresholds["node-a"]`) || !strings.Contains(body.Error, "diskWarning") {
		t.Fatalf("error = %q, want it to name the host and field", body.Error)
	}
	if settings.saves != 0 {
		t.Fatalf("saves = %d, want none", settings.saves)
	}
}

// TestSnapshotHostThresholdPrecedence seeds two hosts at 55% disk usage: host
// A has an override that flags it, host B keeps the global set, and a query
// parameter still wins over both.
func TestSnapshotHostThresholdPrecedence(t *testing.T) {
	settings := &fakeSettings{values: hostSettingsValues(map[string]any{
		"node-a": map[string]any{"disk_warn": 50.0, "disk_crit": 60.0},
	})}
	api, store := newSnapshotAPI(t, settings)
	for _, host := range []string{`{"id":"node-a","name":"alpha"}`, `{"id":"node-b","name":"beta"}`} {
		seedHost(t, store, host)
	}
	mount := storageJSON(t, findmntText(t, map[string]any{
		"target": "/data", "source": "/dev/sda1", "size": "100G", "used": "55G",
	}), "")
	seedSection(t, store, "node-a", sectionStorage, mount)
	seedSection(t, store, "node-b", sectionStorage, mount)

	// The notifier path (Snapshot) applies A's override and leaves B alone.
	result, err := api.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	byHost := map[string][]Alert{}
	for _, alert := range result.Alerts {
		byHost[alert.HostID] = append(byHost[alert.HostID], alert)
	}
	if len(byHost["node-a"]) != 1 || byHost["node-a"][0].Severity != SeverityWarning {
		t.Fatalf("node-a alerts = %+v, want one warning from its override", byHost["node-a"])
	}
	if !strings.Contains(byHost["node-a"][0].Message, "warning threshold 50%") {
		t.Fatalf("node-a message = %q, want the host threshold", byHost["node-a"][0].Message)
	}
	if len(byHost["node-b"]) != 0 {
		t.Fatalf("node-b alerts = %+v, want none under the global set", byHost["node-b"])
	}

	// A query parameter wins over the host override too: 40/45 makes both
	// hosts critical at 55%.
	rec, body := getAlertsQuery(t, api, "disk_warn=40&disk_crit=45")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET with a query = %d: %s", rec.Code, rec.Body.String())
	}
	if len(body.Alerts) != 2 {
		t.Fatalf("query alerts = %+v, want one critical per host", body.Alerts)
	}
	for _, alert := range body.Alerts {
		if alert.Severity != SeverityCritical {
			t.Fatalf("query alert = %+v, want critical", alert)
		}
	}

	// Raising the query back to the global set silences A's override.
	rec, body = getAlertsQuery(t, api, "disk_warn=90&disk_crit=95")
	if rec.Code != http.StatusOK || len(body.Alerts) != 0 {
		t.Fatalf("GET with 90/95 = %d %+v, want no alerts", rec.Code, body)
	}
}

// TestSnapshotWithThresholdsExplicitSet covers the explicit-set entry point:
// one set applies to every host.
func TestSnapshotWithThresholdsExplicitSet(t *testing.T) {
	api, store := newSnapshotAPI(t, nil)
	seedMountHost(t, store, "55G")

	thresholds := DefaultThresholds()
	thresholds.DiskWarning, thresholds.DiskCritical = 50, 60
	result, err := api.SnapshotWithThresholds(context.Background(), thresholds)
	if err != nil {
		t.Fatalf("SnapshotWithThresholds: %v", err)
	}
	if got := strings.Join(alertKeys(result.Alerts), " "); got != "warning/disk_usage//data" {
		t.Fatalf("alerts = %q, want the explicit-threshold warning", got)
	}
}

// TestRequestThresholdsOverlaysQuery covers the global request helper and its
// validation: a good query overlays the default set, a non-numeric one and an
// invalid ordering are errors.
func TestRequestThresholdsOverlaysQuery(t *testing.T) {
	api := newSettingsAPI(t, nil)

	got, err := api.requestThresholds(url.Values{"disk_warn": {"50"}, "disk_crit": {"60"}})
	if err != nil {
		t.Fatalf("requestThresholds: %v", err)
	}
	want := DefaultThresholds()
	want.DiskWarning, want.DiskCritical = 50, 60
	if got != want {
		t.Fatalf("thresholds = %+v, want %+v", got, want)
	}

	if _, err := api.requestThresholds(url.Values{"disk_warn": {"hot"}}); err == nil {
		t.Fatal("a non-numeric query should fail")
	}
	if _, err := applyThresholdQuery(DefaultThresholds(), url.Values{"disk_warn": {"96"}}); err == nil {
		t.Fatal("a warning at the critical threshold should fail")
	}
}

// TestStoredThresholdsAndNilHostsPayload covers the two small helpers kept for
// embedders: the issue-free stored decode and the nil-host wire shape.
func TestStoredThresholdsAndNilHostsPayload(t *testing.T) {
	if got := storedThresholds(map[string]any{"disk_warn": 80.0}); got.DiskWarning != 80 || got.DiskCritical != DefaultThresholds().DiskCritical {
		t.Fatalf("storedThresholds = %+v", got)
	}

	rec := httptest.NewRecorder()
	writeAlertSettings(rec, http.StatusOK, DefaultThresholds(), nil)
	if !strings.Contains(rec.Body.String(), `"hostThresholds":{}`) {
		t.Fatalf("nil hosts encoded as null: %s", rec.Body.String())
	}
}

func TestSnapshotInvalidStoredHostThresholdDegradesToGlobal(t *testing.T) {
	settings := &fakeSettings{values: hostSettingsValues(map[string]any{
		"node-a": map[string]any{"disk_warn": 99.0},
	})}
	api, store := newSnapshotAPI(t, settings)
	seedMountHost(t, store, "92G")

	for i := 0; i < 2; i++ {
		result, err := api.Snapshot(context.Background())
		if err != nil {
			t.Fatalf("Snapshot call %d: %v", i+1, err)
		}
		if got := strings.Join(alertKeys(result.Alerts), " "); got != "warning/disk_usage//data" {
			t.Fatalf("snapshot %d alerts = %q, want the global-threshold warning", i+1, got)
		}
	}

	if len(api.settingsLog.seen) != 1 {
		t.Fatalf("logged reasons = %v, want exactly one", api.settingsLog.seen)
	}
	for reason := range api.settingsLog.seen {
		if !strings.Contains(reason, `stored host_thresholds for "node-a" is invalid`) {
			t.Fatalf("logged reason = %q, want the invalid host entry", reason)
		}
	}
}
