package maintenance

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fakeSettings is an in-memory Settings with injectable failures and a Save
// counter, so a rejected request can assert that nothing was persisted.
type fakeSettings struct {
	values      map[string]any
	loadErr     error
	loadErrAt   int // 1-based Load call that fails with loadErrLate
	loadErrLate error
	loadCalls   int
	saveErr     error
	saves       int
	saved       map[string]any
}

func (f *fakeSettings) Load(string) (map[string]any, error) {
	f.loadCalls++
	if f.loadErr != nil {
		return nil, f.loadErr
	}
	if f.loadErrAt > 0 && f.loadCalls >= f.loadErrAt {
		return nil, f.loadErrLate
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
	if f.values == nil {
		f.values = make(map[string]any, len(values))
	}
	for key, value := range values {
		f.values[key] = value
	}
	return nil
}

// maintenanceBody is the shared GET/POST/DELETE wire shape.
type maintenanceBody struct {
	Success bool     `json:"success"`
	Now     string   `json:"now"`
	Windows []Window `json:"windows"`
	Window  Window   `json:"window"`
	Error   string   `json:"error"`
}

// newTestAPI builds a maintenance API with a fixed clock.
func newTestAPI(settings Settings) *API {
	return NewAPI(Options{Settings: settings, Now: func() time.Time { return testNow }})
}

// callMaintenance serves one request through a fresh mux and decodes the body.
func callMaintenance(t *testing.T, api *API, method, target, body string) (*httptest.ResponseRecorder, maintenanceBody) {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(method, "/api/maintenance"+target, strings.NewReader(body)))
	var decoded maintenanceBody
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
			t.Fatalf("decode %q: %v", rec.Body.String(), err)
		}
	}
	return rec, decoded
}

func TestGetEmpty(t *testing.T) {
	for name, settings := range map[string]Settings{"without a store": nil, "empty store": &fakeSettings{}} {
		t.Run(name, func(t *testing.T) {
			rec, body := callMaintenance(t, newTestAPI(settings), http.MethodGet, "", "")
			if rec.Code != http.StatusOK || !body.Success {
				t.Fatalf("GET = %d %+v, want 200", rec.Code, body)
			}
			if body.Now != testNow.Format(time.RFC3339) {
				t.Fatalf("now = %q, want %q", body.Now, testNow.Format(time.RFC3339))
			}
			if len(body.Windows) != 0 {
				t.Fatalf("windows = %+v, want none", body.Windows)
			}
			if !strings.Contains(rec.Body.String(), `"windows":[]`) {
				t.Fatalf("GET has a null list: %s", rec.Body.String())
			}
		})
	}
}

func TestGetPrunesExpiredWithoutPersisting(t *testing.T) {
	expired := storedWindow("node-1", testNow.Add(-2*time.Hour), testNow.Add(-time.Hour), "old")
	active := storedWindow("node-1", testNow.Add(-time.Hour), testNow.Add(time.Hour), "current")
	settings := &fakeSettings{values: map[string]any{windowsSettingsKey: []Window{expired, active}}}

	_, body := callMaintenance(t, newTestAPI(settings), http.MethodGet, "", "")
	if len(body.Windows) != 1 || body.Windows[0].ID != active.ID {
		t.Fatalf("GET = %+v, want only the active window", body.Windows)
	}
	stored, err := settings.Load(maintenanceSettingsPage)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if entries := decodeWindows(stored[windowsSettingsKey]); len(entries) != 2 {
		t.Fatalf("stored = %+v after GET, want the expired window kept", entries)
	}
}

func TestGetSortingAndHostFilter(t *testing.T) {
	later := storedWindow("node-2", testNow, testNow.Add(2*time.Hour), "")
	hostB := storedWindow("node-b", testNow, testNow.Add(time.Hour), "")
	hostA := storedWindow("node-a", testNow, testNow.Add(time.Hour), "")
	settings := &fakeSettings{values: map[string]any{windowsSettingsKey: []Window{later, hostB, hostA}}}
	api := newTestAPI(settings)

	_, body := callMaintenance(t, api, http.MethodGet, "", "")
	want := []string{hostA.ID, hostB.ID, later.ID}
	for i, id := range want {
		if body.Windows[i].ID != id {
			t.Fatalf("order = %+v, want %v", body.Windows, want)
		}
	}

	_, body = callMaintenance(t, api, http.MethodGet, "?host=node-a", "")
	if len(body.Windows) != 1 || body.Windows[0].ID != hostA.ID {
		t.Fatalf("?host=node-a = %+v, want only node-a", body.Windows)
	}
	_, body = callMaintenance(t, api, http.MethodGet, "?host=%20node-a%20", "")
	if len(body.Windows) != 1 || body.Windows[0].HostID != "node-a" {
		t.Fatalf("trimmed ?host = %+v, want only node-a", body.Windows)
	}
}

func TestPostCreatesAndLists(t *testing.T) {
	settings := &fakeSettings{}
	api := newTestAPI(settings)

	rec, body := callMaintenance(t, api, http.MethodPost, "", `{"hostId":" node-1 ","reason":" upgrade "}`)
	if rec.Code != http.StatusCreated || !body.Success {
		t.Fatalf("POST = %d %+v, want 201", rec.Code, body)
	}
	created := body.Window
	if created.HostID != "node-1" || created.Reason != "upgrade" {
		t.Fatalf("window = %+v, want trimmed host and reason", created)
	}
	if !created.StartsAt.Equal(testNow) || !created.EndsAt.Equal(testNow.Add(DefaultDuration)) || !created.Created.Equal(testNow) {
		t.Fatalf("window = %+v, want now..now+%s created now", created, DefaultDuration)
	}
	if want := windowID("node-1", created.EndsAt, "upgrade"); created.ID != want {
		t.Fatalf("id = %q, want %q", created.ID, want)
	}
	if settings.saves != 1 {
		t.Fatalf("saves = %d, want 1", settings.saves)
	}

	_, list := callMaintenance(t, api, http.MethodGet, "", "")
	if len(list.Windows) != 1 || list.Windows[0].ID != created.ID {
		t.Fatalf("GET = %+v, want the created window", list.Windows)
	}
}

func TestPostExplicitTimes(t *testing.T) {
	startsAt := testNow.Add(-time.Hour)
	endsAt := testNow.Add(2 * time.Hour)
	rec, body := callMaintenance(t, newTestAPI(&fakeSettings{}), http.MethodPost, "",
		fmt.Sprintf(`{"hostId":"node-1","startsAt":%q,"endsAt":%q}`, startsAt.Format(time.RFC3339), endsAt.Format(time.RFC3339)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST = %d %+v, want 201", rec.Code, body)
	}
	if !body.Window.StartsAt.Equal(startsAt) || !body.Window.EndsAt.Equal(endsAt) {
		t.Fatalf("span = %s..%s, want %s..%s", body.Window.StartsAt, body.Window.EndsAt, startsAt, endsAt)
	}
}

func TestPostDurationFromStart(t *testing.T) {
	startsAt := testNow.Add(time.Hour)
	rec, body := callMaintenance(t, newTestAPI(&fakeSettings{}), http.MethodPost, "",
		fmt.Sprintf(`{"hostId":"node-1","durationMinutes":90,"startsAt":%q}`, startsAt.Format(time.RFC3339)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST = %d %+v, want 201", rec.Code, body)
	}
	if !body.Window.EndsAt.Equal(startsAt.Add(90 * time.Minute)) {
		t.Fatalf("endsAt = %s, want %s", body.Window.EndsAt, startsAt.Add(90*time.Minute))
	}
}

func TestPostIdempotent(t *testing.T) {
	settings := &fakeSettings{}
	api := newTestAPI(settings)
	const request = `{"hostId":"node-1","endsAt":"2026-01-02T05:04:05Z","reason":"why"}`

	firstRec, first := callMaintenance(t, api, http.MethodPost, "", request)
	secondRec, second := callMaintenance(t, api, http.MethodPost, "", request)
	if firstRec.Code != http.StatusCreated || secondRec.Code != http.StatusCreated {
		t.Fatalf("POST codes = %d, %d, want 201 twice", firstRec.Code, secondRec.Code)
	}
	if second.Window.ID != first.Window.ID {
		t.Fatalf("second id = %q, want the existing %q", second.Window.ID, first.Window.ID)
	}
	if settings.saves != 1 {
		t.Fatalf("saves = %d, want the duplicate not stored", settings.saves)
	}

	// Same host, end and reason but another start: same ID, existing returned.
	other := `{"hostId":"node-1","startsAt":"2026-01-02T02:04:05Z","endsAt":"2026-01-02T05:04:05Z","reason":"why"}`
	_, third := callMaintenance(t, api, http.MethodPost, "", other)
	if third.Window.ID != first.Window.ID || !third.Window.StartsAt.Equal(first.Window.StartsAt) {
		t.Fatalf("third = %+v, want the existing %+v", third.Window, first.Window)
	}

	_, list := callMaintenance(t, api, http.MethodGet, "", "")
	if len(list.Windows) != 1 {
		t.Fatalf("GET = %+v, want one window", list.Windows)
	}
}

func TestPostValidationMatrix(t *testing.T) {
	hours := func(offset time.Duration) string { return testNow.Add(offset).Format(time.RFC3339) }
	cases := []struct {
		name string
		body string
		want string
	}{
		{"blank host", `{"hostId":"  "}`, "hostId"},
		{"missing host", `{}`, "hostId"},
		{"past endsAt", fmt.Sprintf(`{"hostId":"node-1","endsAt":%q}`, hours(-time.Minute)), "endsAt"},
		{"endsAt 31 days out", fmt.Sprintf(`{"hostId":"node-1","endsAt":%q}`, hours(MaxDuration+time.Minute)), "endsAt"},
		{"zero duration", `{"hostId":"node-1","durationMinutes":0}`, "durationMinutes"},
		{"duration over max", `{"hostId":"node-1","durationMinutes":43201}`, "durationMinutes"},
		{"201-rune reason", fmt.Sprintf(`{"hostId":"node-1","reason":%q}`, strings.Repeat("r", MaxReason+1)), "reason"},
		{"startsAt after endsAt", fmt.Sprintf(`{"hostId":"node-1","startsAt":%q,"endsAt":%q}`, hours(2*time.Hour), hours(time.Hour)), "startsAt"},
		{"both duration and endsAt", fmt.Sprintf(`{"hostId":"node-1","durationMinutes":30,"endsAt":%q}`, hours(time.Hour)), "mutually exclusive"},
		{"malformed json", `{"hostId":`, "body"},
		{"empty body", ``, "body"},
		{"top-level array", `[]`, "body"},
		{"wrong field type", `{"hostId":"node-1","durationMinutes":"soon"}`, "durationMinutes"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings := &fakeSettings{}
			rec, body := callMaintenance(t, newTestAPI(settings), http.MethodPost, "", tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("POST %s = %d, want 400: %s", tc.body, rec.Code, rec.Body.String())
			}
			if !strings.Contains(body.Error, tc.want) {
				t.Fatalf("error = %q, want it to name %q", body.Error, tc.want)
			}
			if settings.saves != 0 {
				t.Fatalf("rejected POST saved %d times", settings.saves)
			}
			if strings.Contains(body.Error, strings.Repeat("r", MaxReason+1)) {
				t.Fatalf("error echoes the payload: %q", body.Error)
			}
		})
	}
}

func TestPostBodyCap(t *testing.T) {
	body := fmt.Sprintf(`{"hostId":"node-1","reason":%q}`, strings.Repeat("x", 5000))
	rec, decoded := callMaintenance(t, newTestAPI(&fakeSettings{}), http.MethodPost, "", body)
	if rec.Code != http.StatusBadRequest || !strings.Contains(decoded.Error, "body") {
		t.Fatalf("5000-byte POST = %d %+v, want 400 naming body", rec.Code, decoded)
	}
}

func TestPostUnknownFieldIgnored(t *testing.T) {
	rec, body := callMaintenance(t, newTestAPI(&fakeSettings{}), http.MethodPost, "",
		`{"hostId":"node-1","mystery":{"a":1}}`)
	if rec.Code != http.StatusCreated || !body.Success {
		t.Fatalf("POST with an unknown field = %d %+v, want 201", rec.Code, body)
	}
}

func TestPostCap(t *testing.T) {
	stored := make([]Window, 0, MaxWindows)
	for i := 1; i <= MaxWindows; i++ {
		stored = append(stored, storedWindow("node-1", testNow, testNow.Add(time.Duration(i)*time.Minute), ""))
	}
	settings := &fakeSettings{values: map[string]any{windowsSettingsKey: stored}}
	api := newTestAPI(settings)

	rec, body := callMaintenance(t, api, http.MethodPost, "", `{"hostId":"node-2"}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(body.Error, "100") {
		t.Fatalf("POST beyond the cap = %d %+v, want 400 naming the cap", rec.Code, body)
	}
	// Re-creating a stored window is idempotent even at the cap.
	existing := stored[0]
	rec, body = callMaintenance(t, api, http.MethodPost, "",
		fmt.Sprintf(`{"hostId":%q,"endsAt":%q}`, existing.HostID, existing.EndsAt.Format(time.RFC3339)))
	if rec.Code != http.StatusCreated || body.Window.ID != existing.ID {
		t.Fatalf("POST existing at the cap = %d %+v, want the stored window", rec.Code, body)
	}
}

func TestPostPrunesExpiredBeforeCap(t *testing.T) {
	stored := make([]Window, 0, MaxWindows)
	for i := 1; i < MaxWindows; i++ {
		stored = append(stored, storedWindow("node-1", testNow, testNow.Add(time.Duration(i)*time.Minute), ""))
	}
	stored = append(stored, storedWindow("node-1", testNow.Add(-2*time.Hour), testNow.Add(-time.Hour), "old"))
	settings := &fakeSettings{values: map[string]any{windowsSettingsKey: stored}}

	rec, body := callMaintenance(t, newTestAPI(settings), http.MethodPost, "", `{"hostId":"node-2"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST with an expired entry = %d %+v, want 201", rec.Code, body)
	}
	values, _ := settings.Load(maintenanceSettingsPage)
	if windows := decodeWindows(values[windowsSettingsKey]); len(windows) != MaxWindows {
		t.Fatalf("stored = %d windows, want %d after pruning", len(windows), MaxWindows)
	}
}

func TestNilSettingsWrites(t *testing.T) {
	api := newTestAPI(nil)
	for _, tc := range []struct {
		method string
		target string
		body   string
	}{
		{http.MethodPost, "", `{"hostId":"node-1"}`},
		{http.MethodDelete, "/abc", ""},
	} {
		rec, body := callMaintenance(t, api, tc.method, tc.target, tc.body)
		if rec.Code != http.StatusServiceUnavailable || body.Error == "" {
			t.Fatalf("%s without a store = %d %+v, want 503", tc.method, rec.Code, body)
		}
	}
}

func TestStoreErrors(t *testing.T) {
	loadErr := &fakeSettings{loadErr: errors.New("db gone")}
	api := newTestAPI(loadErr)
	for _, tc := range []struct {
		method string
		target string
		body   string
	}{
		{http.MethodGet, "", ""},
		{http.MethodPost, "", `{"hostId":"node-1"}`},
		{http.MethodDelete, "/abc", ""},
	} {
		rec, body := callMaintenance(t, api, tc.method, tc.target, tc.body)
		if rec.Code != http.StatusInternalServerError || !strings.Contains(body.Error, "db gone") {
			t.Fatalf("%s with a load error = %d %+v, want 500", tc.method, rec.Code, body)
		}
	}

	saveErr := &fakeSettings{saveErr: errors.New("disk full")}
	api = newTestAPI(saveErr)
	if rec, body := callMaintenance(t, api, http.MethodPost, "", `{"hostId":"node-1"}`); rec.Code != http.StatusInternalServerError || !strings.Contains(body.Error, "disk full") {
		t.Fatalf("POST with a save error = %d %+v, want 500", rec.Code, body)
	}
	active := storedWindow("node-1", testNow, testNow.Add(time.Hour), "")
	saveErr.values = map[string]any{windowsSettingsKey: []Window{active}}
	if rec, body := callMaintenance(t, api, http.MethodDelete, "/"+active.ID, ""); rec.Code != http.StatusInternalServerError || !strings.Contains(body.Error, "disk full") {
		t.Fatalf("DELETE with a save error = %d %+v, want 500", rec.Code, body)
	}
}

func TestDelete(t *testing.T) {
	settings := &fakeSettings{}
	api := newTestAPI(settings)
	_, created := callMaintenance(t, api, http.MethodPost, "", `{"hostId":"node-1"}`)

	rec, _ := callMaintenance(t, api, http.MethodDelete, "/"+created.Window.ID, "")
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("DELETE = %d %q, want 204 with no body", rec.Code, rec.Body.String())
	}
	if _, list := callMaintenance(t, api, http.MethodGet, "", ""); len(list.Windows) != 0 {
		t.Fatalf("GET after DELETE = %+v, want none", list.Windows)
	}
	if rec, _ := callMaintenance(t, api, http.MethodDelete, "/"+created.Window.ID, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("DELETE again = %d, want 404", rec.Code)
	}
	if rec, _ := callMaintenance(t, api, http.MethodDelete, "/nope", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("DELETE unknown = %d, want 404", rec.Code)
	}
}

func TestDeleteMalformedPath(t *testing.T) {
	api := newTestAPI(&fakeSettings{})
	for _, target := range []string{"/", "/a/b", "/a/b/c"} {
		rec, body := callMaintenance(t, api, http.MethodDelete, target, "")
		if rec.Code != http.StatusBadRequest || !strings.Contains(body.Error, "id") {
			t.Fatalf("DELETE %q = %d %+v, want 400 naming id", target, rec.Code, body)
		}
	}
}

func TestDeleteKeepsOtherWindows(t *testing.T) {
	first := storedWindow("node-1", testNow, testNow.Add(time.Hour), "first")
	second := storedWindow("node-2", testNow, testNow.Add(2*time.Hour), "second")
	settings := &fakeSettings{values: map[string]any{windowsSettingsKey: []Window{first, second}}}

	rec, _ := callMaintenance(t, newTestAPI(settings), http.MethodDelete, "/"+first.ID, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d, want 204", rec.Code)
	}
	stored, _ := settings.Load(maintenanceSettingsPage)
	windows := decodeWindows(stored[windowsSettingsKey])
	if len(windows) != 1 || windows[0].ID != second.ID {
		t.Fatalf("stored = %+v, want only the second window", windows)
	}
}

func TestSaveLoadError(t *testing.T) {
	settings := &fakeSettings{loadErrAt: 2, loadErrLate: errors.New("db gone late")}
	rec, body := callMaintenance(t, newTestAPI(settings), http.MethodPost, "", `{"hostId":"node-1"}`)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(body.Error, "db gone late") {
		t.Fatalf("POST with a failing second load = %d %+v, want 500", rec.Code, body)
	}
}

func TestDeletePrunesExpired(t *testing.T) {
	target := storedWindow("node-1", testNow.Add(-time.Hour), testNow.Add(time.Hour), "")
	expired := storedWindow("node-2", testNow.Add(-2*time.Hour), testNow.Add(-time.Hour), "")
	settings := &fakeSettings{values: map[string]any{windowsSettingsKey: []Window{target, expired}}}

	rec, _ := callMaintenance(t, newTestAPI(settings), http.MethodDelete, "/"+target.ID, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d, want 204", rec.Code)
	}
	stored, _ := settings.Load(maintenanceSettingsPage)
	if windows := decodeWindows(stored[windowsSettingsKey]); len(windows) != 0 {
		t.Fatalf("stored = %+v, want expired pruned and target removed", windows)
	}
}

func TestMethodNotAllowed(t *testing.T) {
	api := newTestAPI(&fakeSettings{})
	for _, method := range []string{http.MethodPut, http.MethodPatch, http.MethodDelete} {
		rec, _ := callMaintenance(t, api, method, "", "")
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s collection = %d, want 405", method, rec.Code)
		}
		if allow := rec.Header().Get("Allow"); allow != "GET, POST" {
			t.Fatalf("%s Allow = %q, want GET, POST", method, allow)
		}
	}
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut} {
		rec, _ := callMaintenance(t, api, method, "/abc", "")
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s item = %d, want 405", method, rec.Code)
		}
		if allow := rec.Header().Get("Allow"); allow != http.MethodDelete {
			t.Fatalf("%s Allow = %q, want DELETE", method, allow)
		}
	}
}

func TestSaveKeepsOtherPageFields(t *testing.T) {
	settings := &fakeSettings{values: map[string]any{"other": "kept"}}
	callMaintenance(t, newTestAPI(settings), http.MethodPost, "", `{"hostId":"node-1"}`)
	stored, _ := settings.Load(maintenanceSettingsPage)
	if stored["other"] != "kept" {
		t.Fatalf("stored = %+v, want the other field kept", stored)
	}
	if windows := decodeWindows(stored[windowsSettingsKey]); len(windows) != 1 {
		t.Fatalf("stored = %+v, want one window", stored[windowsSettingsKey])
	}
}

func TestTolerantStoredLoad(t *testing.T) {
	good := storedWindow("node-1", testNow, testNow.Add(time.Hour), "")
	corrupt := good
	corrupt.ID = "stale"
	cases := []struct {
		name   string
		stored any
		want   int
	}{
		{"not json", "not json", 0},
		{"wrong type", 42.0, 0},
		{"mixed entries", []any{"junk", corrupt}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings := &fakeSettings{values: map[string]any{windowsSettingsKey: tc.stored}}
			rec, body := callMaintenance(t, newTestAPI(settings), http.MethodGet, "", "")
			if rec.Code != http.StatusOK || len(body.Windows) != tc.want {
				t.Fatalf("GET = %d %+v, want %d windows", rec.Code, body, tc.want)
			}
			if tc.want == 1 && body.Windows[0].ID != good.ID {
				t.Fatalf("id = %q, want the re-derived %q", body.Windows[0].ID, good.ID)
			}
		})
	}
}

func TestNewAPIDefaultClock(t *testing.T) {
	api := NewAPI(Options{})
	mux := http.NewServeMux()
	api.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/maintenance", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d, want 200", rec.Code)
	}
	var body maintenanceBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	parsed, err := time.Parse(time.RFC3339, body.Now)
	if err != nil || parsed.IsZero() {
		t.Fatalf("now = %q, want an RFC3339 timestamp: %v", body.Now, err)
	}
}
