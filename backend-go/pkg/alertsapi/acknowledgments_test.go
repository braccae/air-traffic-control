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

// newAcknowledgmentAPI builds an alerts API with settings and a fixed clock.
func newAcknowledgmentAPI(t *testing.T, settings Settings) *API {
	t.Helper()
	api := newSettingsAPI(t, settings)
	api.now = func() time.Time { return testNow }
	return api
}

// acknowledgmentsBody is the shared GET/POST/DELETE wire shape.
type acknowledgmentsBody struct {
	Success         bool             `json:"success"`
	Acknowledgments []Acknowledgment `json:"acknowledgments"`
	Count           int              `json:"count"`
	Acknowledgment  Acknowledgment   `json:"acknowledgment"`
	Error           string           `json:"error"`
}

func callAcknowledgments(t *testing.T, api *API, method, target, body string) (*httptest.ResponseRecorder, acknowledgmentsBody) {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(method, "/api/alerts/acknowledgments"+target, strings.NewReader(body)))
	var decoded acknowledgmentsBody
	if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return rec, decoded
}

// storedAcknowledgment builds a normalized acknowledgment for seeding a fake store.
func storedAcknowledgment(kind, hostID, source string, until time.Time, reason string) Acknowledgment {
	s := Acknowledgment{Kind: kind, HostID: hostID, Source: source, Until: until, Created: testNow, Reason: reason}
	s.ID = acknowledgmentID(s.Kind, s.HostID, s.Source, s.Until, s.Reason)
	return s
}

func TestAcknowledgmentIDDeterministic(t *testing.T) {
	until := testNow.Add(2 * time.Hour)
	id := acknowledgmentID(KindDiskUsage, "node-1", "/data", until, "maintenance")
	if len(id) != 12 {
		t.Fatalf("id = %q, want 12 characters", id)
	}
	if _, err := hex.DecodeString(id); err != nil {
		t.Fatalf("id = %q is not hex: %v", id, err)
	}
	if got := acknowledgmentID(KindDiskUsage, "node-1", "/data", until, "maintenance"); got != id {
		t.Fatalf("same inputs = %q, want stable %q", got, id)
	}
	// The same instant in another zone hashes the same.
	otherZone := until.In(time.FixedZone("plus-one", 3600))
	if got := acknowledgmentID(KindDiskUsage, "node-1", "/data", otherZone, "maintenance"); got != id {
		t.Fatalf("same instant in another zone = %q, want %q", got, id)
	}
	for name, other := range map[string]string{
		"kind":   acknowledgmentID(KindPoolUsage, "node-1", "/data", until, "maintenance"),
		"host":   acknowledgmentID(KindDiskUsage, "node-2", "/data", until, "maintenance"),
		"source": acknowledgmentID(KindDiskUsage, "node-1", "/srv", until, "maintenance"),
		"until":  acknowledgmentID(KindDiskUsage, "node-1", "/data", until.Add(time.Minute), "maintenance"),
		"reason": acknowledgmentID(KindDiskUsage, "node-1", "/data", until, "other"),
	} {
		if other == id {
			t.Fatalf("a different %s produced the same id %q", name, id)
		}
	}
	// Length-prefixed fields: moving a separator-like character between two
	// fields cannot collide.
	if a, b := acknowledgmentID("a|b", "c", "", until, ""), acknowledgmentID("a", "b|c", "", until, ""); a == b {
		t.Fatalf("ambiguous separator: %q == %q", a, b)
	}
}

func TestAcknowledgmentMatches(t *testing.T) {
	alert := Alert{HostID: "node-1", Kind: KindDiskUsage, Source: "/data"}
	cases := []struct {
		name           string
		acknowledgment Acknowledgment
		want           bool
	}{
		{"every source", Acknowledgment{Kind: KindDiskUsage, HostID: "node-1", Until: testNow.Add(time.Hour)}, true},
		{"exact source", Acknowledgment{Kind: KindDiskUsage, HostID: "node-1", Source: "/data", Until: testNow.Add(time.Hour)}, true},
		{"other source", Acknowledgment{Kind: KindDiskUsage, HostID: "node-1", Source: "/srv", Until: testNow.Add(time.Hour)}, false},
		{"other host", Acknowledgment{Kind: KindDiskUsage, HostID: "node-2", Until: testNow.Add(time.Hour)}, false},
		{"other kind", Acknowledgment{Kind: KindPoolUsage, HostID: "node-1", Until: testNow.Add(time.Hour)}, false},
		{"expired", Acknowledgment{Kind: KindDiskUsage, HostID: "node-1", Until: testNow}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.acknowledgment.Matches(alert, testNow); got != tc.want {
				t.Fatalf("Matches = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAcknowledgmentValidate(t *testing.T) {
	cases := []struct {
		name           string
		acknowledgment Acknowledgment
		want           string // offending field, empty when valid
	}{
		{"valid host", Acknowledgment{Kind: KindDiskUsage, HostID: "node-1", Until: testNow.Add(time.Hour)}, ""},
		{"valid source", Acknowledgment{Kind: KindUPSOnBattery, HostID: "node-1", Source: "ups-0", Until: testNow.Add(time.Hour)}, ""},
		{"max reason", Acknowledgment{Kind: KindDiskUsage, HostID: "node-1", Until: testNow.Add(time.Hour), Reason: strings.Repeat("r", MaxAcknowledgmentReason)}, ""},
		{"max duration", Acknowledgment{Kind: KindDiskUsage, HostID: "node-1", Until: testNow.Add(AcknowledgmentMaxDuration)}, ""},
		{"unknown kind", Acknowledgment{Kind: "nope", HostID: "node-1", Until: testNow.Add(time.Hour)}, "kind"},
		{"missing kind", Acknowledgment{HostID: "node-1", Until: testNow.Add(time.Hour)}, "kind"},
		{"missing host", Acknowledgment{Kind: KindDiskUsage, Until: testNow.Add(time.Hour)}, "hostId"},
		{"blank host", Acknowledgment{Kind: KindDiskUsage, HostID: "  ", Until: testNow.Add(time.Hour)}, "hostId"},
		{"past until", Acknowledgment{Kind: KindDiskUsage, HostID: "node-1", Until: testNow.Add(-time.Second)}, "until"},
		{"now until", Acknowledgment{Kind: KindDiskUsage, HostID: "node-1", Until: testNow}, "until"},
		{"too far", Acknowledgment{Kind: KindDiskUsage, HostID: "node-1", Until: testNow.Add(AcknowledgmentMaxDuration + time.Second)}, "until"},
		{"long reason", Acknowledgment{Kind: KindDiskUsage, HostID: "node-1", Until: testNow.Add(time.Hour), Reason: strings.Repeat("r", MaxAcknowledgmentReason+1)}, "reason"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.acknowledgment.Validate(testNow)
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

func TestAcknowledgmentJSONOmitsEmptyFields(t *testing.T) {
	full := Acknowledgment{ID: "abc", Kind: KindDiskUsage, HostID: "node-1", Source: "/data", Until: testNow, Created: testNow, Reason: "why"}
	encoded, err := json.Marshal(full)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, field := range []string{`"hostId":"node-1"`, `"source":"/data"`, `"reason":"why"`} {
		if !strings.Contains(string(encoded), field) {
			t.Fatalf("%s misses %s", encoded, field)
		}
	}
	minimal := Acknowledgment{ID: "abc", Kind: KindDiskUsage, HostID: "node-1", Until: testNow, Created: testNow}
	encoded, err = json.Marshal(minimal)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(encoded), "source") || strings.Contains(string(encoded), "reason") {
		t.Fatalf("%s carries empty optional fields", encoded)
	}
	var decoded Acknowledgment
	if err := json.Unmarshal(encoded, &decoded); err != nil || !decoded.Until.Equal(testNow) || decoded.HostID != "node-1" {
		t.Fatalf("round trip = %+v, %v", decoded, err)
	}
}

func TestAcknowledgmentsCreateListAndIdempotent(t *testing.T) {
	api := newAcknowledgmentAPI(t, &fakeSettings{})

	rec, body := callAcknowledgments(t, api, http.MethodPost, "", `{"kind":"disk_usage","hostId":" node-1 "}`)
	if rec.Code != http.StatusOK || !body.Success {
		t.Fatalf("POST = %d %+v", rec.Code, body)
	}
	created := body.Acknowledgment
	if created.HostID != "node-1" {
		t.Fatalf("hostId = %q, want the trimmed node-1", created.HostID)
	}
	if created.Source != "" {
		t.Fatalf("source = %q, want empty for every source", created.Source)
	}
	if len(created.ID) != 12 {
		t.Fatalf("id = %q, want 12 hex characters", created.ID)
	}
	if want := testNow.Add(AcknowledgmentDefaultDuration); !created.Until.Equal(want) {
		t.Fatalf("until = %s, want the 4h default %s", created.Until, want)
	}
	if !created.Created.Equal(testNow) {
		t.Fatalf("created = %s, want %s", created.Created, testNow)
	}

	// The identical body returns the existing acknowledgment: one stored.
	_, again := callAcknowledgments(t, api, http.MethodPost, "", `{"kind":"disk_usage","hostId":"node-1"}`)
	if again.Acknowledgment.ID != created.ID {
		t.Fatalf("second POST id = %q, want the existing %q", again.Acknowledgment.ID, created.ID)
	}

	rec, list := callAcknowledgments(t, api, http.MethodGet, "", "")
	if rec.Code != http.StatusOK || list.Count != 1 || len(list.Acknowledgments) != 1 || list.Acknowledgments[0].ID != created.ID {
		t.Fatalf("GET = %d %+v, want the one acknowledgment", rec.Code, list)
	}

	// An explicit until and source are stored verbatim (UTC).
	until := testNow.Add(2 * time.Hour)
	_, body = callAcknowledgments(t, api, http.MethodPost, "", fmt.Sprintf(`{"kind":"pool_usage","hostId":"node-1","source":" tank ","durationMinutes":120,"reason":" work "}`))
	if body.Acknowledgment.Source != "tank" || body.Acknowledgment.Reason != "work" {
		t.Fatalf("POST = %+v, want trimmed source and reason", body.Acknowledgment)
	}
	if !body.Acknowledgment.Until.Equal(until) {
		t.Fatalf("until = %s, want %s", body.Acknowledgment.Until, until)
	}
}

func TestAcknowledgmentPostValidation(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"malformed json", `{"kind":`, "unexpected EOF"},
		{"empty body", ``, "EOF"},
		{"unknown kind", `{"kind":"nope","hostId":"node-1"}`, "kind"},
		{"missing kind", `{"hostId":"node-1"}`, "kind"},
		{"missing host", `{"kind":"disk_usage"}`, "hostId"},
		{"blank host", `{"kind":"disk_usage","hostId":"  "}`, "hostId"},
		{"zero duration", `{"kind":"disk_usage","hostId":"node-1","durationMinutes":0}`, "durationMinutes"},
		{"negative duration", `{"kind":"disk_usage","hostId":"node-1","durationMinutes":-5}`, "durationMinutes"},
		{"duration over max", `{"kind":"disk_usage","hostId":"node-1","durationMinutes":10081}`, "durationMinutes"},
		{"past until", `{"kind":"disk_usage","hostId":"node-1","until":"2020-01-01T00:00:00Z"}`, "until"},
		{"until too far", fmt.Sprintf(`{"kind":"disk_usage","hostId":"node-1","until":%q}`, testNow.Add(AcknowledgmentMaxDuration+time.Minute).Format(time.RFC3339)), "until"},
		{"unparseable until", `{"kind":"disk_usage","hostId":"node-1","until":"tomorrow"}`, "until"},
		{"both fields", fmt.Sprintf(`{"kind":"disk_usage","hostId":"node-1","durationMinutes":30,"until":%q}`, testNow.Add(time.Hour).Format(time.RFC3339)), "mutually exclusive"},
		{"long reason", fmt.Sprintf(`{"kind":"disk_usage","hostId":"node-1","reason":%q}`, strings.Repeat("r", MaxAcknowledgmentReason+1)), "reason"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings := &fakeSettings{}
			rec, body := callAcknowledgments(t, newAcknowledgmentAPI(t, settings), http.MethodPost, "", tc.body)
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

func TestAcknowledgmentUnknownFieldIgnored(t *testing.T) {
	rec, body := callAcknowledgments(t, newAcknowledgmentAPI(t, &fakeSettings{}), http.MethodPost, "",
		`{"kind":"disk_usage","hostId":"node-1","mystery":{"a":1}}`)
	if rec.Code != http.StatusOK || !body.Success {
		t.Fatalf("POST with an unknown field = %d %+v, want 200", rec.Code, body)
	}
}

func TestAcknowledgmentDelete(t *testing.T) {
	api := newAcknowledgmentAPI(t, &fakeSettings{})
	_, created := callAcknowledgments(t, api, http.MethodPost, "", `{"kind":"disk_usage","hostId":"node-1"}`)
	_, other := callAcknowledgments(t, api, http.MethodPost, "", `{"kind":"pool_usage","hostId":"node-1"}`)

	rec, body := callAcknowledgments(t, api, http.MethodDelete, "?id="+created.Acknowledgment.ID, "")
	if rec.Code != http.StatusOK || !body.Success {
		t.Fatalf("DELETE = %d %+v", rec.Code, body)
	}
	if _, list := callAcknowledgments(t, api, http.MethodGet, "", ""); list.Count != 1 || list.Acknowledgments[0].ID != other.Acknowledgment.ID {
		t.Fatalf("GET after DELETE = %+v, want only the other acknowledgment", list)
	}

	rec, body = callAcknowledgments(t, api, http.MethodDelete, "?id="+created.Acknowledgment.ID, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("DELETE missing = %d %+v, want 404", rec.Code, body)
	}
	for _, target := range []string{"", "?id=", "?id=%20%20"} {
		rec, body = callAcknowledgments(t, api, http.MethodDelete, target, "")
		if rec.Code != http.StatusBadRequest || !strings.Contains(body.Error, "id") {
			t.Fatalf("DELETE %q = %d %+v, want 400 naming id", target, rec.Code, body)
		}
	}
}

func TestAcknowledgmentsWithoutStore(t *testing.T) {
	api := newAcknowledgmentAPI(t, nil)

	rec, body := callAcknowledgments(t, api, http.MethodGet, "", "")
	if rec.Code != http.StatusOK || body.Count != 0 || len(body.Acknowledgments) != 0 {
		t.Fatalf("GET without a store = %d %+v, want an empty list", rec.Code, body)
	}
	if !strings.Contains(rec.Body.String(), `"acknowledgments":[]`) {
		t.Fatalf("GET without a store has a null list: %s", rec.Body.String())
	}
	for _, tc := range []struct{ method, target, body string }{
		{http.MethodPost, "", `{"kind":"disk_usage","hostId":"node-1"}`},
		{http.MethodDelete, "?id=abc", ""},
	} {
		rec, body := callAcknowledgments(t, api, tc.method, tc.target, tc.body)
		if rec.Code != http.StatusServiceUnavailable || body.Error == "" {
			t.Fatalf("%s without a store = %d %+v, want 503", tc.method, rec.Code, body)
		}
	}
}

func TestAcknowledgmentsMethodNotAllowed(t *testing.T) {
	rec, body := callAcknowledgments(t, newAcknowledgmentAPI(t, nil), http.MethodPut, "", "")
	if rec.Code != http.StatusMethodNotAllowed || body.Error != "Method not allowed" {
		t.Fatalf("PUT = %d %+v, want 405", rec.Code, body)
	}
}

func TestAcknowledgmentsTolerantLoad(t *testing.T) {
	good := storedAcknowledgment(KindPoolUsage, "node-1", "tank", testNow.Add(time.Hour), "ok")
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
		{"typed slice", []Acknowledgment{good}, 1, false},
		{"good and bad entries", []any{
			good,
			map[string]any{"kind": "nope", "hostId": "node-1", "until": testNow.Add(time.Hour).Format(time.RFC3339)},
			map[string]any{"kind": KindDiskUsage, "hostId": "  ", "until": testNow.Add(time.Hour).Format(time.RFC3339)},
			map[string]any{"kind": KindDiskUsage, "hostId": "node-1"},
			map[string]any{"kind": KindDiskUsage, "hostId": "node-1", "until": testNow.Add(time.Hour).Format(time.RFC3339), "reason": strings.Repeat("r", MaxAcknowledgmentReason+1)},
			"junk",
			7.0,
		}, 1, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := newAcknowledgmentAPI(t, &fakeSettings{values: map[string]any{acknowledgmentSettingsKey: tc.stored}})
			rec, body := callAcknowledgments(t, api, http.MethodGet, "", "")
			if rec.Code != http.StatusOK || body.Count != tc.want || len(body.Acknowledgments) != tc.want {
				t.Fatalf("GET = %d %+v, want %d acknowledgments", rec.Code, body, tc.want)
			}
			if tc.want == 1 && body.Acknowledgments[0].ID != good.ID {
				t.Fatalf("id = %q, want the re-derived %q", body.Acknowledgments[0].ID, good.ID)
			}
			if gotLog := len(api.settingsLog.seen) > 0; gotLog != tc.wantLog {
				t.Fatalf("logged = %v, want %v (seen %v)", gotLog, tc.wantLog, api.settingsLog.seen)
			}
		})
	}
}

func TestAcknowledgmentsGetPrunesExpired(t *testing.T) {
	expired := storedAcknowledgment(KindDiskUsage, "node-1", "", testNow.Add(-time.Minute), "old")
	active := storedAcknowledgment(KindPoolUsage, "node-1", "tank", testNow.Add(time.Hour), "current")
	settings := &fakeSettings{values: map[string]any{acknowledgmentSettingsKey: []Acknowledgment{expired, active}}}
	api := newAcknowledgmentAPI(t, settings)

	_, body := callAcknowledgments(t, api, http.MethodGet, "", "")
	if body.Count != 1 || len(body.Acknowledgments) != 1 || body.Acknowledgments[0].ID != active.ID {
		t.Fatalf("GET = %+v, want only the active acknowledgment", body)
	}
	stored, err := settings.Load(alertSettingsPage)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	entries, ok := acknowledgmentEntries(stored[acknowledgmentSettingsKey])
	if !ok || len(entries) != 1 {
		t.Fatalf("stored = %+v after the pruning GET, want one entry", stored[acknowledgmentSettingsKey])
	}
}

func TestAcknowledgmentsGetOrdering(t *testing.T) {
	later := storedAcknowledgment(KindDiskUsage, "node-1", "", testNow.Add(2*time.Hour), "")
	first := storedAcknowledgment(KindDiskUsage, "node-1", "", testNow.Add(time.Hour), "a")
	second := storedAcknowledgment(KindPoolUsage, "node-2", "", testNow.Add(time.Hour), "b")
	settings := &fakeSettings{values: map[string]any{acknowledgmentSettingsKey: []Acknowledgment{later, second, first}}}

	_, body := callAcknowledgments(t, newAcknowledgmentAPI(t, settings), http.MethodGet, "", "")
	if len(body.Acknowledgments) != 3 {
		t.Fatalf("GET = %+v, want three acknowledgments", body)
	}
	if !body.Acknowledgments[2].Until.Equal(later.Until) {
		t.Fatalf("order = %+v, want the latest until last", body.Acknowledgments)
	}
	if !body.Acknowledgments[0].Until.Equal(body.Acknowledgments[1].Until) || body.Acknowledgments[0].ID > body.Acknowledgments[1].ID {
		t.Fatalf("order = %+v, want equal untils ordered by id", body.Acknowledgments)
	}
}

func TestAcknowledgmentsCap(t *testing.T) {
	stored := make([]Acknowledgment, 0, MaxAcknowledgments)
	for i := 1; i <= MaxAcknowledgments; i++ {
		stored = append(stored, storedAcknowledgment(KindDiskUsage, "node-1", "", testNow.Add(time.Duration(i)*time.Minute), ""))
	}
	settings := &fakeSettings{values: map[string]any{acknowledgmentSettingsKey: stored}}
	api := newAcknowledgmentAPI(t, settings)

	rec, body := callAcknowledgments(t, api, http.MethodPost, "", `{"kind":"pool_usage","hostId":"node-2","durationMinutes":30}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(body.Error, "100") {
		t.Fatalf("POST beyond the cap = %d %+v, want 400 naming the cap", rec.Code, body)
	}
	// Re-creating a stored acknowledgment is idempotent even at the cap.
	rec, body = callAcknowledgments(t, api, http.MethodPost, "", `{"kind":"disk_usage","hostId":"node-1","durationMinutes":1}`)
	if rec.Code != http.StatusOK || body.Acknowledgment.ID != stored[0].ID {
		t.Fatalf("POST existing at the cap = %d %+v, want the stored acknowledgment", rec.Code, body)
	}

	// The cap counts active entries only: an expired one is pruned first.
	stored = append(stored[:len(stored)-1], storedAcknowledgment(KindDiskUsage, "node-9", "", testNow.Add(-time.Minute), "expired"))
	settings.values[acknowledgmentSettingsKey] = stored
	rec, body = callAcknowledgments(t, api, http.MethodPost, "", `{"kind":"pool_usage","hostId":"node-2","durationMinutes":30}`)
	if rec.Code != http.StatusOK || !body.Success {
		t.Fatalf("POST with 99 active after pruning = %d %+v, want 200", rec.Code, body)
	}
}

func TestAcknowledgmentsStoreErrors(t *testing.T) {
	loadErr := &fakeSettings{loadErr: errors.New("db gone")}
	api := newAcknowledgmentAPI(t, loadErr)
	for _, tc := range []struct {
		method string
		target string
		body   string
	}{
		{http.MethodGet, "", ""},
		{http.MethodPost, "", `{"kind":"disk_usage","hostId":"node-1"}`},
		{http.MethodDelete, "?id=abc", ""},
	} {
		rec, body := callAcknowledgments(t, api, tc.method, tc.target, tc.body)
		if rec.Code != http.StatusInternalServerError || !strings.Contains(body.Error, "db gone") {
			t.Fatalf("%s with a load error = %d %+v, want 500", tc.method, rec.Code, body)
		}
	}

	saveErr := &fakeSettings{saveErr: errors.New("disk full")}
	api = newAcknowledgmentAPI(t, saveErr)
	if rec, body := callAcknowledgments(t, api, http.MethodPost, "", `{"kind":"disk_usage","hostId":"node-1"}`); rec.Code != http.StatusInternalServerError || !strings.Contains(body.Error, "disk full") {
		t.Fatalf("POST with a save error = %d %+v, want 500", rec.Code, body)
	}
	expired := storedAcknowledgment(KindDiskUsage, "node-1", "", testNow.Add(-time.Minute), "")
	saveErr.values = map[string]any{acknowledgmentSettingsKey: []Acknowledgment{expired}}
	if rec, body := callAcknowledgments(t, api, http.MethodGet, "", ""); rec.Code != http.StatusInternalServerError || !strings.Contains(body.Error, "disk full") {
		t.Fatalf("pruning GET with a save error = %d %+v, want 500", rec.Code, body)
	}
	active := storedAcknowledgment(KindDiskUsage, "node-1", "", testNow.Add(time.Hour), "")
	saveErr.values = map[string]any{acknowledgmentSettingsKey: []Acknowledgment{active}}
	if rec, body := callAcknowledgments(t, api, http.MethodDelete, "?id="+active.ID, ""); rec.Code != http.StatusInternalServerError || !strings.Contains(body.Error, "disk full") {
		t.Fatalf("DELETE with a save error = %d %+v, want 500", rec.Code, body)
	}
}

func TestAcknowledgmentsAndSilencesShareThePage(t *testing.T) {
	settings := &fakeSettings{}
	api := newAcknowledgmentAPI(t, settings)

	if rec, body := callSilences(t, api, http.MethodPost, "", `{"kind":"disk_usage"}`); rec.Code != http.StatusOK || !body.Success {
		t.Fatalf("POST silence = %d %+v", rec.Code, body)
	}
	if rec, body := callAcknowledgments(t, api, http.MethodPost, "", `{"kind":"disk_usage","hostId":"node-1"}`); rec.Code != http.StatusOK || !body.Success {
		t.Fatalf("POST acknowledgment = %d %+v", rec.Code, body)
	}
	stored, err := settings.Load(alertSettingsPage)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if entries, ok := silenceEntries(stored[silenceSettingsKey]); !ok || len(entries) != 1 {
		t.Fatalf("stored = %+v, want the silence kept next to the acknowledgment", stored)
	}
	if entries, ok := acknowledgmentEntries(stored[acknowledgmentSettingsKey]); !ok || len(entries) != 1 {
		t.Fatalf("stored = %+v, want the acknowledgment kept next to the silence", stored)
	}
}

func TestSnapshotMarksAcknowledgedAlerts(t *testing.T) {
	until := testNow.Add(2 * time.Hour)
	cases := []struct {
		name            string
		acknowledgments []Acknowledgment
		want            bool
	}{
		{"every source", []Acknowledgment{storedAcknowledgment(KindDiskUsage, "node-a", "", until, "")}, true},
		{"exact source", []Acknowledgment{storedAcknowledgment(KindDiskUsage, "node-a", "/", until, "")}, true},
		{"other source", []Acknowledgment{storedAcknowledgment(KindDiskUsage, "node-a", "/data", until, "")}, false},
		{"other host", []Acknowledgment{storedAcknowledgment(KindDiskUsage, "node-b", "", until, "")}, false},
		{"other kind", []Acknowledgment{storedAcknowledgment(KindPoolUsage, "node-a", "", until, "")}, false},
		{"expired", []Acknowledgment{storedAcknowledgment(KindDiskUsage, "node-a", "", testNow.Add(-time.Minute), "")}, false},
		{"none", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings := &fakeSettings{}
			if tc.acknowledgments != nil {
				settings.values = map[string]any{acknowledgmentSettingsKey: tc.acknowledgments}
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
			for _, alert := range result.Alerts {
				want := tc.want && alert.Kind == KindDiskUsage
				if alert.Acknowledged != want {
					t.Fatalf("%s Acknowledged = %v, want %v", alert.Kind, alert.Acknowledged, want)
				}
				encoded, _ := json.Marshal(alert)
				if got := strings.Contains(string(encoded), `"acknowledged"`); got != want {
					t.Fatalf("%s, want the acknowledged field present=%v", encoded, want)
				}
			}
		})
	}
}

func TestSnapshotAcknowledgmentLoadErrorIsIgnored(t *testing.T) {
	api, store := newSnapshotAPI(t, &fakeSettings{loadErr: errors.New("db gone")})
	api.now = func() time.Time { return testNow }
	seedUsageHost(t, store, "99G", "10G")

	result, err := api.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot with an acknowledgment load error = %v, want it tolerated", err)
	}
	if len(result.Alerts) != 1 || result.Alerts[0].Acknowledged {
		t.Fatalf("alerts = %+v, want the unacknowledged disk alert", result.Alerts)
	}
	if _, ok := api.settingsLog.seen["load acknowledgments failed: db gone"]; !ok {
		t.Fatalf("logged = %v, want the acknowledgments fallback", api.settingsLog.seen)
	}
}
