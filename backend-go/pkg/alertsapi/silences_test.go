package alertsapi

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// testNow is the fixed clock every silence test runs at.
var testNow = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// newSilenceAPI builds an alerts API with settings and a fixed clock.
func newSilenceAPI(t *testing.T, settings Settings) *API {
	t.Helper()
	api := newSettingsAPI(t, settings)
	api.now = func() time.Time { return testNow }
	return api
}

// silencesBody is the shared GET/POST/DELETE wire shape.
type silencesBody struct {
	Success  bool      `json:"success"`
	Silences []Silence `json:"silences"`
	Count    int       `json:"count"`
	Silence  Silence   `json:"silence"`
	Error    string    `json:"error"`
}

func callSilences(t *testing.T, api *API, method, target, body string) (*httptest.ResponseRecorder, silencesBody) {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(method, "/api/alerts/silences"+target, strings.NewReader(body)))
	var decoded silencesBody
	if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return rec, decoded
}

// storedSilence builds a normalized silence for seeding a fake store.
func storedSilence(kind, hostID string, until time.Time, reason string) Silence {
	s := Silence{Kind: kind, HostID: hostID, Until: until, Created: testNow, Reason: reason}
	s.ID = silenceID(s.Kind, s.HostID, s.Until, s.Reason)
	return s
}

func TestSilenceIDDeterministic(t *testing.T) {
	until := testNow.Add(2 * time.Hour)
	id := silenceID(KindDiskUsage, "node-1", until, "maintenance")
	if len(id) != 12 {
		t.Fatalf("id = %q, want 12 characters", id)
	}
	if _, err := hex.DecodeString(id); err != nil {
		t.Fatalf("id = %q is not hex: %v", id, err)
	}
	if got := silenceID(KindDiskUsage, "node-1", until, "maintenance"); got != id {
		t.Fatalf("same inputs = %q, want stable %q", got, id)
	}
	// The same instant in another zone hashes the same.
	otherZone := until.In(time.FixedZone("plus-one", 3600))
	if got := silenceID(KindDiskUsage, "node-1", otherZone, "maintenance"); got != id {
		t.Fatalf("same instant in another zone = %q, want %q", got, id)
	}
	for name, other := range map[string]string{
		"kind":   silenceID(KindPoolUsage, "node-1", until, "maintenance"),
		"host":   silenceID(KindDiskUsage, "node-2", until, "maintenance"),
		"until":  silenceID(KindDiskUsage, "node-1", until.Add(time.Minute), "maintenance"),
		"reason": silenceID(KindDiskUsage, "node-1", until, "other"),
	} {
		if other == id {
			t.Fatalf("a different %s produced the same id %q", name, id)
		}
	}
}

func TestSilenceMatches(t *testing.T) {
	alert := Alert{HostID: "node-1", Kind: KindDiskUsage}
	cases := []struct {
		name    string
		silence Silence
		want    bool
	}{
		{"every host", Silence{Kind: KindDiskUsage, Until: testNow.Add(time.Hour)}, true},
		{"same host", Silence{Kind: KindDiskUsage, HostID: "node-1", Until: testNow.Add(time.Hour)}, true},
		{"other host", Silence{Kind: KindDiskUsage, HostID: "node-2", Until: testNow.Add(time.Hour)}, false},
		{"other kind", Silence{Kind: KindPoolUsage, Until: testNow.Add(time.Hour)}, false},
		{"expired", Silence{Kind: KindDiskUsage, HostID: "node-1", Until: testNow}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.silence.Matches(alert, testNow); got != tc.want {
				t.Fatalf("Matches = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSilenceValidate(t *testing.T) {
	cases := []struct {
		name    string
		silence Silence
		want    string // offending field, empty when valid
	}{
		{"valid every host", Silence{Kind: KindDiskUsage, Until: testNow.Add(time.Hour)}, ""},
		{"valid host", Silence{Kind: KindUPSOnBattery, HostID: "node-1", Until: testNow.Add(time.Hour)}, ""},
		{"valid service kind", Silence{Kind: KindServiceFailed, Until: testNow.Add(time.Hour)}, ""},
		{"max reason", Silence{Kind: KindDiskUsage, Until: testNow.Add(time.Hour), Reason: strings.Repeat("r", MaxSilenceReason)}, ""},
		{"max duration", Silence{Kind: KindDiskUsage, Until: testNow.Add(SilenceMaxDuration)}, ""},
		{"unknown kind", Silence{Kind: "nope", Until: testNow.Add(time.Hour)}, "kind"},
		{"blank kind", Silence{Until: testNow.Add(time.Hour)}, "kind"},
		{"blank host", Silence{Kind: KindDiskUsage, HostID: "  ", Until: testNow.Add(time.Hour)}, "hostId"},
		{"past until", Silence{Kind: KindDiskUsage, Until: testNow.Add(-time.Second)}, "until"},
		{"now until", Silence{Kind: KindDiskUsage, Until: testNow}, "until"},
		{"too far", Silence{Kind: KindDiskUsage, Until: testNow.Add(SilenceMaxDuration + time.Second)}, "until"},
		{"long reason", Silence{Kind: KindDiskUsage, Until: testNow.Add(time.Hour), Reason: strings.Repeat("r", MaxSilenceReason+1)}, "reason"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.silence.Validate(testNow)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("Validate = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.HasPrefix(err.Error(), tc.want+":") {
				t.Fatalf("Validate = %v, want an error naming %q", err, tc.want)
			}
		})
	}
}

// everyRuleKind is every kind the rule engine can emit. A new Kind* constant
// must join both this list and alertKinds: a kind missing from the mute list
// can never be silenced or acknowledged.
func everyRuleKind() []string {
	return []string{
		KindDiskUsage, KindPoolUsage, KindUPSOnBattery, KindUPSLowBattery,
		KindUPSOverloaded, KindCPUTemperature, KindMemoryUsage, KindSMARTHealth,
		KindServiceFailed, KindMDRAIDDegraded, KindMDRAIDFailed, KindCertificateExpiry,
		KindZFSPoolDegraded, KindZFSPoolFailed, KindSecurityCritical, KindSecurityWarning,
		KindSensorCritical, KindSensorWarning,
		KindRebootRequired, KindKernelUpdatePending,
	}
}

// TestMuteKindsCoverEveryRuleKind is the regression test for the incomplete
// mute list: the SMART and mdraid kinds must be silenceable and
// acknowledgeable like every other rule kind.
func TestMuteKindsCoverEveryRuleKind(t *testing.T) {
	for _, kind := range everyRuleKind() {
		t.Run(kind, func(t *testing.T) {
			if err := (Silence{Kind: kind, Until: testNow.Add(time.Hour)}).Validate(testNow); err != nil {
				t.Fatalf("Silence.Validate(%q) = %v, want nil", kind, err)
			}
			if err := (Acknowledgment{Kind: kind, HostID: "node-1", Until: testNow.Add(time.Hour)}).Validate(testNow); err != nil {
				t.Fatalf("Acknowledgment.Validate(%q) = %v, want nil", kind, err)
			}
		})
	}
}

// TestMuteKindEndpointsAcceptEveryRuleKind pins the HTTP acceptance, not only
// the validators: creating a silence and an acknowledgment succeeds for every
// rule kind.
func TestMuteKindEndpointsAcceptEveryRuleKind(t *testing.T) {
	api := newSilenceAPI(t, &fakeSettings{})
	for _, kind := range everyRuleKind() {
		t.Run(kind, func(t *testing.T) {
			rec, body := callSilences(t, api, http.MethodPost, "", fmt.Sprintf(`{"kind":%q,"durationMinutes":30}`, kind))
			if rec.Code != http.StatusOK || !body.Success {
				t.Fatalf("POST silence %q = %d %+v, want 200", kind, rec.Code, body)
			}
			rec, acknowledgment := callAcknowledgments(t, api, http.MethodPost, "", fmt.Sprintf(`{"kind":%q,"hostId":"node-1","durationMinutes":30}`, kind))
			if rec.Code != http.StatusOK || !acknowledgment.Success {
				t.Fatalf("POST acknowledgment %q = %d %+v, want 200", kind, rec.Code, acknowledgment)
			}
		})
	}
}

// TestMuteKindErrorNamesEveryKind pins the 400 text: an unknown kind names the
// whole mute list, the kinds added last included.
func TestMuteKindErrorNamesEveryKind(t *testing.T) {
	errs := []error{
		(Silence{Kind: "nope", Until: testNow.Add(time.Hour)}).Validate(testNow),
		(Acknowledgment{Kind: "nope", HostID: "node-1", Until: testNow.Add(time.Hour)}).Validate(testNow),
	}
	for _, err := range errs {
		if err == nil || !strings.HasPrefix(err.Error(), "kind:") {
			t.Fatalf("Validate = %v, want a kind error", err)
		}
		for _, kind := range everyRuleKind() {
			if !strings.Contains(err.Error(), kind) {
				t.Fatalf("error %q does not name %q", err, kind)
			}
		}
	}
}

func TestSilenceJSONOmitsEmptyFields(t *testing.T) {
	full := Silence{ID: "abc", Kind: KindDiskUsage, HostID: "node-1", Until: testNow, Created: testNow, Reason: "why"}
	encoded, err := json.Marshal(full)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, field := range []string{`"hostId":"node-1"`, `"reason":"why"`} {
		if !strings.Contains(string(encoded), field) {
			t.Fatalf("%s misses %s", encoded, field)
		}
	}
	minimal := Silence{ID: "abc", Kind: KindDiskUsage, Until: testNow, Created: testNow}
	encoded, err = json.Marshal(minimal)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(encoded), "hostId") || strings.Contains(string(encoded), "reason") {
		t.Fatalf("%s carries empty optional fields", encoded)
	}
	var decoded Silence
	if err := json.Unmarshal(encoded, &decoded); err != nil || !decoded.Until.Equal(testNow) {
		t.Fatalf("round trip = %+v, %v", decoded, err)
	}
}

func TestSilencesCreateListAndIdempotent(t *testing.T) {
	api := newSilenceAPI(t, &fakeSettings{})

	rec, body := callSilences(t, api, http.MethodPost, "", `{"kind":"disk_usage","durationMinutes":30}`)
	if rec.Code != http.StatusOK || !body.Success {
		t.Fatalf("POST = %d %+v", rec.Code, body)
	}
	created := body.Silence
	if created.HostID != "" {
		t.Fatalf("hostId = %q, want empty for every host", created.HostID)
	}
	if len(created.ID) != 12 {
		t.Fatalf("id = %q, want 12 hex characters", created.ID)
	}
	if want := testNow.Add(30 * time.Minute); !created.Until.Equal(want) {
		t.Fatalf("until = %s, want %s", created.Until, want)
	}
	if !created.Created.Equal(testNow) {
		t.Fatalf("created = %s, want %s", created.Created, testNow)
	}

	// The identical body returns the existing silence: one stored, same id.
	_, again := callSilences(t, api, http.MethodPost, "", `{"kind":"disk_usage","durationMinutes":30}`)
	if again.Silence.ID != created.ID {
		t.Fatalf("second POST id = %q, want the existing %q", again.Silence.ID, created.ID)
	}

	rec, list := callSilences(t, api, http.MethodGet, "", "")
	if rec.Code != http.StatusOK || list.Count != 1 || len(list.Silences) != 1 || list.Silences[0].ID != created.ID {
		t.Fatalf("GET = %d %+v, want the one silence", rec.Code, list)
	}

	// Neither field means the default duration.
	_, body = callSilences(t, api, http.MethodPost, "", `{"kind":"pool_usage"}`)
	if want := testNow.Add(SilenceDefaultDuration); !body.Silence.Until.Equal(want) {
		t.Fatalf("until = %s, want the default %s", body.Silence.Until, want)
	}
}

func TestSilenceExplicitUntilAndHost(t *testing.T) {
	until := testNow.Add(2 * time.Hour).Format(time.RFC3339)
	api := newSilenceAPI(t, &fakeSettings{})

	_, body := callSilences(t, api, http.MethodPost, "", `{"kind":"disk_usage","hostId":" node-1 ","until":"`+until+`"}`)
	if body.Silence.HostID != "node-1" {
		t.Fatalf("hostId = %q, want the trimmed node-1", body.Silence.HostID)
	}
	if !body.Silence.Until.Equal(testNow.Add(2 * time.Hour)) {
		t.Fatalf("until = %s, want %s", body.Silence.Until, testNow.Add(2*time.Hour))
	}
}

func TestSilencePostValidation(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"malformed json", `{"kind":`, "unexpected EOF"},
		{"empty body", ``, "EOF"},
		{"unknown kind", `{"kind":"nope"}`, "kind"},
		{"missing kind", `{}`, "kind"},
		{"zero duration", `{"kind":"disk_usage","durationMinutes":0}`, "durationMinutes"},
		{"negative duration", `{"kind":"disk_usage","durationMinutes":-5}`, "durationMinutes"},
		{"duration over max", `{"kind":"disk_usage","durationMinutes":10081}`, "durationMinutes"},
		{"past until", `{"kind":"disk_usage","until":"2020-01-01T00:00:00Z"}`, "until"},
		{"until too far", fmt.Sprintf(`{"kind":"disk_usage","until":%q}`, testNow.Add(SilenceMaxDuration+time.Minute).Format(time.RFC3339)), "until"},
		{"unparseable until", `{"kind":"disk_usage","until":"tomorrow"}`, "until"},
		{"both fields", fmt.Sprintf(`{"kind":"disk_usage","durationMinutes":30,"until":%q}`, testNow.Add(time.Hour).Format(time.RFC3339)), "mutually exclusive"},
		{"blank host", `{"kind":"disk_usage","hostId":"  "}`, "hostId"},
		{"long reason", fmt.Sprintf(`{"kind":"disk_usage","reason":%q}`, strings.Repeat("r", MaxSilenceReason+1)), "reason"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings := &fakeSettings{}
			rec, body := callSilences(t, newSilenceAPI(t, settings), http.MethodPost, "", tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("POST %s = %d, want 400: %s", tc.body, rec.Code, rec.Body.String())
			}
			if !strings.Contains(body.Error, tc.want) {
				t.Fatalf("error = %q, want it to name %q", body.Error, tc.want)
			}
			if settings.saves != 0 {
				t.Fatalf("rejected POST saved %d times", settings.saves)
			}
		})
	}
}

func TestSilenceUnknownFieldIgnored(t *testing.T) {
	rec, body := callSilences(t, newSilenceAPI(t, &fakeSettings{}), http.MethodPost, "",
		`{"kind":"disk_usage","durationMinutes":30,"mystery":{"a":1}}`)
	if rec.Code != http.StatusOK || !body.Success {
		t.Fatalf("POST with an unknown field = %d %+v, want 200", rec.Code, body)
	}
}

func TestSilenceDelete(t *testing.T) {
	api := newSilenceAPI(t, &fakeSettings{})
	_, created := callSilences(t, api, http.MethodPost, "", `{"kind":"disk_usage","durationMinutes":30}`)

	rec, body := callSilences(t, api, http.MethodDelete, "?id="+created.Silence.ID, "")
	if rec.Code != http.StatusOK || !body.Success {
		t.Fatalf("DELETE = %d %+v", rec.Code, body)
	}
	if _, list := callSilences(t, api, http.MethodGet, "", ""); list.Count != 0 {
		t.Fatalf("GET after DELETE = %+v, want none", list)
	}

	rec, body = callSilences(t, api, http.MethodDelete, "?id="+created.Silence.ID, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("DELETE missing = %d %+v, want 404", rec.Code, body)
	}
	for _, target := range []string{"", "?id=", "?id=%20%20"} {
		rec, body = callSilences(t, api, http.MethodDelete, target, "")
		if rec.Code != http.StatusBadRequest || !strings.Contains(body.Error, "id") {
			t.Fatalf("DELETE %q = %d %+v, want 400 naming id", target, rec.Code, body)
		}
	}
}

func TestSilencesWithoutStore(t *testing.T) {
	api := newSilenceAPI(t, nil)

	rec, body := callSilences(t, api, http.MethodGet, "", "")
	if rec.Code != http.StatusOK || body.Count != 0 || len(body.Silences) != 0 {
		t.Fatalf("GET without a store = %d %+v, want an empty list", rec.Code, body)
	}
	if !strings.Contains(rec.Body.String(), `"silences":[]`) {
		t.Fatalf("GET without a store has a null list: %s", rec.Body.String())
	}
	for _, tc := range []struct{ method, target, body string }{
		{http.MethodPost, "", `{"kind":"disk_usage"}`},
		{http.MethodDelete, "?id=abc", ""},
	} {
		rec, body := callSilences(t, api, tc.method, tc.target, tc.body)
		if rec.Code != http.StatusServiceUnavailable || body.Error == "" {
			t.Fatalf("%s without a store = %d %+v, want 503", tc.method, rec.Code, body)
		}
	}
}

func TestSilencesMethodNotAllowed(t *testing.T) {
	rec, body := callSilences(t, newSilenceAPI(t, nil), http.MethodPut, "", "")
	if rec.Code != http.StatusMethodNotAllowed || body.Error != "Method not allowed" {
		t.Fatalf("PUT = %d %+v, want 405", rec.Code, body)
	}
}

func TestSilencesTolerantLoad(t *testing.T) {
	good := storedSilence(KindPoolUsage, "node-1", testNow.Add(time.Hour), "ok")
	encodedGood, err := json.Marshal(good)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	cases := []struct {
		name    string
		stored  any
		want    int
		wantLog bool
	}{
		{"missing key", nil, 0, false},
		{"not json", "not json", 0, true},
		{"wrong type", 42.0, 0, true},
		{"json string", "[" + string(encodedGood) + "]", 0, true},
		{"typed slice", []Silence{good}, 1, false},
		{"good and bad entries", []any{
			good,
			map[string]any{"kind": "nope", "until": testNow.Add(time.Hour).Format(time.RFC3339)},
			map[string]any{"kind": KindDiskUsage},
			"junk",
			7.0,
		}, 1, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := newSilenceAPI(t, &fakeSettings{values: map[string]any{silenceSettingsKey: tc.stored}})
			rec, body := callSilences(t, api, http.MethodGet, "", "")
			if rec.Code != http.StatusOK || body.Count != tc.want || len(body.Silences) != tc.want {
				t.Fatalf("GET = %d %+v, want %d silences", rec.Code, body, tc.want)
			}
			if tc.want == 1 && body.Silences[0].ID != good.ID {
				t.Fatalf("id = %q, want the re-derived %q", body.Silences[0].ID, good.ID)
			}
			if gotLog := len(api.settingsLog.seen) > 0; gotLog != tc.wantLog {
				t.Fatalf("logged = %v, want %v (seen %v)", gotLog, tc.wantLog, api.settingsLog.seen)
			}
		})
	}
}

func TestSilencesGetPrunesExpired(t *testing.T) {
	expired := storedSilence(KindDiskUsage, "", testNow.Add(-time.Minute), "old")
	active := storedSilence(KindPoolUsage, "node-1", testNow.Add(time.Hour), "current")
	settings := &fakeSettings{values: map[string]any{silenceSettingsKey: []Silence{expired, active}}}
	api := newSilenceAPI(t, settings)

	_, body := callSilences(t, api, http.MethodGet, "", "")
	if body.Count != 1 || len(body.Silences) != 1 || body.Silences[0].ID != active.ID {
		t.Fatalf("GET = %+v, want only the active silence", body)
	}
	stored, err := settings.Load(alertSettingsPage)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	entries, ok := silenceEntries(stored[silenceSettingsKey])
	if !ok || len(entries) != 1 {
		t.Fatalf("stored = %+v after the pruning GET, want one entry", stored[silenceSettingsKey])
	}
}

func TestSilencesGetOrdering(t *testing.T) {
	later := storedSilence(KindDiskUsage, "", testNow.Add(2*time.Hour), "")
	first := storedSilence(KindDiskUsage, "", testNow.Add(time.Hour), "a")
	second := storedSilence(KindPoolUsage, "", testNow.Add(time.Hour), "b")
	settings := &fakeSettings{values: map[string]any{silenceSettingsKey: []Silence{later, second, first}}}

	_, body := callSilences(t, newSilenceAPI(t, settings), http.MethodGet, "", "")
	if len(body.Silences) != 3 {
		t.Fatalf("GET = %+v, want three silences", body)
	}
	if !body.Silences[2].Until.Equal(later.Until) {
		t.Fatalf("order = %+v, want the latest until last", body.Silences)
	}
	if !body.Silences[0].Until.Equal(body.Silences[1].Until) || body.Silences[0].ID > body.Silences[1].ID {
		t.Fatalf("order = %+v, want equal untils ordered by id", body.Silences)
	}
}

func TestSilencesCap(t *testing.T) {
	stored := make([]Silence, 0, MaxSilences)
	for i := 1; i <= MaxSilences; i++ {
		stored = append(stored, storedSilence(KindDiskUsage, "", testNow.Add(time.Duration(i)*time.Minute), ""))
	}
	settings := &fakeSettings{values: map[string]any{silenceSettingsKey: stored}}
	api := newSilenceAPI(t, settings)

	rec, body := callSilences(t, api, http.MethodPost, "", `{"kind":"pool_usage","durationMinutes":30}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(body.Error, "100") {
		t.Fatalf("POST beyond the cap = %d %+v, want 400 naming the cap", rec.Code, body)
	}
	// Re-creating a stored silence is idempotent even at the cap.
	rec, body = callSilences(t, api, http.MethodPost, "", `{"kind":"disk_usage","durationMinutes":1}`)
	if rec.Code != http.StatusOK || body.Silence.ID != stored[0].ID {
		t.Fatalf("POST existing at the cap = %d %+v, want the stored silence", rec.Code, body)
	}
}

func TestSilencesStoreErrors(t *testing.T) {
	loadErr := &fakeSettings{loadErr: errors.New("db gone")}
	api := newSilenceAPI(t, loadErr)
	for _, tc := range []struct {
		method string
		target string
		body   string
	}{
		{http.MethodGet, "", ""},
		{http.MethodPost, "", `{"kind":"disk_usage"}`},
		{http.MethodDelete, "?id=abc", ""},
	} {
		rec, body := callSilences(t, api, tc.method, tc.target, tc.body)
		if rec.Code != http.StatusInternalServerError || !strings.Contains(body.Error, "db gone") {
			t.Fatalf("%s with a load error = %d %+v, want 500", tc.method, rec.Code, body)
		}
	}

	saveErr := &fakeSettings{saveErr: errors.New("disk full")}
	api = newSilenceAPI(t, saveErr)
	if rec, body := callSilences(t, api, http.MethodPost, "", `{"kind":"disk_usage"}`); rec.Code != http.StatusInternalServerError || !strings.Contains(body.Error, "disk full") {
		t.Fatalf("POST with a save error = %d %+v, want 500", rec.Code, body)
	}
	expired := storedSilence(KindDiskUsage, "", testNow.Add(-time.Minute), "")
	saveErr.values = map[string]any{silenceSettingsKey: []Silence{expired}}
	if rec, body := callSilences(t, api, http.MethodGet, "", ""); rec.Code != http.StatusInternalServerError || !strings.Contains(body.Error, "disk full") {
		t.Fatalf("pruning GET with a save error = %d %+v, want 500", rec.Code, body)
	}
	active := storedSilence(KindDiskUsage, "", testNow.Add(time.Hour), "")
	saveErr.values = map[string]any{silenceSettingsKey: []Silence{active}}
	if rec, body := callSilences(t, api, http.MethodDelete, "?id="+active.ID, ""); rec.Code != http.StatusInternalServerError || !strings.Contains(body.Error, "disk full") {
		t.Fatalf("DELETE with a save error = %d %+v, want 500", rec.Code, body)
	}
}

func TestSilencesAndThresholdsShareThePage(t *testing.T) {
	settings := &fakeSettings{values: map[string]any{"disk_warn": 80.0}}
	api := newSilenceAPI(t, settings)

	if rec, body := callSettings(t, api, http.MethodPut, `{"cpu_warn":70}`); rec.Code != http.StatusOK || !body.Success {
		t.Fatalf("PUT thresholds = %d %+v", rec.Code, body)
	}
	if rec, body := callSilences(t, api, http.MethodPost, "", `{"kind":"disk_usage"}`); rec.Code != http.StatusOK || !body.Success {
		t.Fatalf("POST silence = %d %+v", rec.Code, body)
	}
	stored, err := settings.Load(alertSettingsPage)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if stored["disk_warn"] != 80.0 || stored["cpu_warn"] != 70.0 {
		t.Fatalf("stored = %+v, want the thresholds kept next to the silence", stored)
	}

	// The reverse: a threshold PUT keeps the stored silences.
	if rec, body := callSettings(t, api, http.MethodPut, `{"pool_crit":97}`); rec.Code != http.StatusOK || !body.Success {
		t.Fatalf("PUT thresholds = %d %+v", rec.Code, body)
	}
	stored, _ = settings.Load(alertSettingsPage)
	if entries, ok := silenceEntries(stored[silenceSettingsKey]); !ok || len(entries) != 1 {
		t.Fatalf("stored = %+v, want the silence kept after a threshold PUT", stored)
	}
}

func TestSnapshotMarksSilencedAlerts(t *testing.T) {
	until := testNow.Add(2 * time.Hour)
	cases := []struct {
		name     string
		silences []Silence
		want     bool
	}{
		{"every host", []Silence{storedSilence(KindDiskUsage, "", until, "")}, true},
		{"same host", []Silence{storedSilence(KindDiskUsage, "node-a", until, "")}, true},
		{"other host", []Silence{storedSilence(KindDiskUsage, "node-b", until, "")}, false},
		{"other kind", []Silence{storedSilence(KindPoolUsage, "node-a", until, "")}, false},
		{"expired", []Silence{storedSilence(KindDiskUsage, "node-a", testNow.Add(-time.Minute), "")}, false},
		{"none", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings := &fakeSettings{}
			if tc.silences != nil {
				settings.values = map[string]any{silenceSettingsKey: tc.silences}
			}
			api, store := newSnapshotAPI(t, settings)
			api.now = func() time.Time { return testNow }
			seedUsageHost(t, store, "99G", "10G")

			result, err := api.Snapshot(context.Background())
			if err != nil {
				t.Fatalf("Snapshot: %v", err)
			}
			if len(result.Alerts) != 1 || result.Alerts[0].Kind != KindDiskUsage {
				t.Fatalf("alerts = %+v, want the one disk alert", result.Alerts)
			}
			if result.Alerts[0].Silenced != tc.want {
				t.Fatalf("Silenced = %v, want %v", result.Alerts[0].Silenced, tc.want)
			}
			encoded, _ := json.Marshal(result.Alerts[0])
			if got := strings.Contains(string(encoded), `"silenced"`); got != tc.want {
				t.Fatalf("%s, want the silenced field present=%v", encoded, tc.want)
			}
		})
	}
}

func TestSnapshotSilenceLoadErrorIsIgnored(t *testing.T) {
	api, store := newSnapshotAPI(t, &fakeSettings{loadErr: errors.New("db gone")})
	api.now = func() time.Time { return testNow }
	seedUsageHost(t, store, "99G", "10G")

	result, err := api.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot with a silence load error = %v, want it tolerated", err)
	}
	if len(result.Alerts) != 1 || result.Alerts[0].Silenced {
		t.Fatalf("alerts = %+v, want the unsilenced disk alert", result.Alerts)
	}
	if _, ok := api.settingsLog.seen["load silences failed: db gone"]; !ok {
		t.Fatalf("logged = %v, want the silences fallback", api.settingsLog.seen)
	}
}
