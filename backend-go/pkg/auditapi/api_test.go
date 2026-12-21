package auditapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/auth"
)

// runMiddleware sends one request through Middleware and returns the response.
func runMiddleware(t *testing.T, store *Store, method, target string, principal *auth.Principal, handler http.Handler) *httptest.ResponseRecorder {
	t.Helper()
	if handler == nil {
		handler = http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	}
	req := httptest.NewRequest(method, target, nil)
	if principal != nil {
		req = req.WithContext(auth.WithPrincipal(req.Context(), *principal))
	}
	rec := httptest.NewRecorder()
	Middleware(store, handler).ServeHTTP(rec, req)
	return rec
}

func TestMiddlewareRecordsMutations(t *testing.T) {
	store := openTestAudit(t)
	principal := &auth.Principal{Username: "alice", Role: auth.RoleOperator}
	start := time.Now().UTC().Add(-time.Second)

	cases := []struct {
		name   string
		method string
		target string
		status int
	}{
		{"created", http.MethodPost, "/api/nodes?force=1", http.StatusCreated},
		{"bad request", http.MethodPut, "/api/nodes/n1", http.StatusBadRequest},
		{"server error", http.MethodDelete, "/api/nodes/n1", http.StatusInternalServerError},
		{"patched", http.MethodPatch, "/api/settings", http.StatusNoContent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
			})
			rec := runMiddleware(t, store, tc.method, tc.target, principal, handler)
			if rec.Code != tc.status {
				t.Fatalf("response = %d, want %d", rec.Code, tc.status)
			}
		})
	}

	entries, err := store.List(Query{Limit: MaxLimit})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) != len(cases) {
		t.Fatalf("recorded %d entries, want %d: %+v", len(entries), len(cases), entries)
	}
	for i, tc := range cases {
		entry := entries[len(cases)-1-i] // List is newest first.
		wantPath := strings.Split(tc.target, "?")[0]
		if entry.Method != tc.method || entry.Path != wantPath || entry.Status != tc.status {
			t.Fatalf("entry %d = %+v, want %s %s %d", i, entry, tc.method, wantPath, tc.status)
		}
		if entry.Actor != "alice" || entry.Role != string(auth.RoleOperator) {
			t.Fatalf("entry %d actor/role = %q/%q, want alice/%q", i, entry.Actor, entry.Role, auth.RoleOperator)
		}
		if strings.Contains(entry.Path, "?") {
			t.Fatalf("entry %d kept the query string: %q", i, entry.Path)
		}
		ts, err := time.Parse(time.RFC3339, entry.Timestamp)
		if err != nil {
			t.Fatalf("entry %d timestamp %q is not RFC3339: %v", i, entry.Timestamp, err)
		}
		if !strings.HasSuffix(entry.Timestamp, "Z") {
			t.Fatalf("entry %d timestamp %q is not UTC", i, entry.Timestamp)
		}
		if ts.Before(start) || ts.After(time.Now().UTC().Add(time.Second)) {
			t.Fatalf("entry %d timestamp %s is not now", i, ts)
		}
	}
}

func TestMiddlewareRecordsImplicitAndFirstStatus(t *testing.T) {
	store := openTestAudit(t)

	runMiddleware(t, store, http.MethodPost, "/api/implicit", nil, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	runMiddleware(t, store, http.MethodPost, "/api/first", nil, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		w.WriteHeader(http.StatusInternalServerError)
	}))

	entries, err := store.List(Query{})
	if err != nil || len(entries) != 2 {
		t.Fatalf("List = %d entries, %v; want 2", len(entries), err)
	}
	if entries[0].Status != http.StatusCreated {
		t.Fatalf("newest status = %d, want the first written status %d", entries[0].Status, http.StatusCreated)
	}
	if entries[1].Status != http.StatusOK {
		t.Fatalf("implicit status = %d, want 200", entries[1].Status)
	}
}

func TestMiddlewareSkipsNonMutations(t *testing.T) {
	store := openTestAudit(t)
	for _, tc := range []struct{ method, target string }{
		{http.MethodGet, "/api/nodes"},
		{http.MethodHead, "/api/nodes"},
		{http.MethodOptions, "/api/nodes"},
		{http.MethodPost, "/ws"},
		{http.MethodPost, "/static/app.js"},
		{http.MethodPost, "/api"},
		{http.MethodGet, "/api/audit"},
	} {
		runMiddleware(t, store, tc.method, tc.target, nil, nil)
	}
	entries, err := store.List(Query{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("recorded %d non-mutating requests: %+v", len(entries), entries)
	}
}

func TestMiddlewareRecordsUnknownPrincipal(t *testing.T) {
	store := openTestAudit(t)
	runMiddleware(t, store, http.MethodPost, "/api/auth/login", nil, nil)

	entries, err := store.List(Query{})
	if err != nil || len(entries) != 1 {
		t.Fatalf("List = %d entries, %v; want 1", len(entries), err)
	}
	if entries[0].Actor != "unknown" || entries[0].Role != "" {
		t.Fatalf("actor/role = %q/%q, want unknown/empty", entries[0].Actor, entries[0].Role)
	}
}

func TestMiddlewareNilStoreIsPassThrough(t *testing.T) {
	called := false
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusTeapot)
	})
	rec := httptest.NewRecorder()
	Middleware(nil, handler).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/x", nil))
	if !called {
		t.Fatal("handler was not called")
	}
	if rec.Code != http.StatusTeapot {
		t.Fatalf("response = %d, want %d", rec.Code, http.StatusTeapot)
	}
}

func TestMiddlewareStoreFailureDoesNotChangeResponse(t *testing.T) {
	store := openTestAudit(t)
	if _, err := store.db.Exec("DROP TABLE audit_log"); err != nil {
		t.Fatalf("drop table: %v", err)
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("created"))
	})
	rec := runMiddleware(t, store, http.MethodPost, "/api/nodes", nil, handler)
	if rec.Code != http.StatusCreated || rec.Body.String() != "created" {
		t.Fatalf("response = %d %q, want 201 %q", rec.Code, rec.Body.String(), "created")
	}
}

// plainResponseWriter is a ResponseWriter without http.Flusher.
type plainResponseWriter struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (w *plainResponseWriter) Header() http.Header         { return w.header }
func (w *plainResponseWriter) WriteHeader(status int)      { w.status = status }
func (w *plainResponseWriter) Write(p []byte) (int, error) { return w.body.Write(p) }

func TestMiddlewarePreservesFlusher(t *testing.T) {
	store := openTestAudit(t)

	t.Run("flusher is preserved", func(t *testing.T) {
		seen := false
		handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			flusher, ok := w.(http.Flusher)
			seen = ok
			if ok {
				flusher.Flush()
			}
		})
		Middleware(store, handler).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/x", nil))
		if !seen {
			t.Fatal("handler did not see http.Flusher")
		}
	})

	t.Run("plain writer stays plain", func(t *testing.T) {
		seen := false
		handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, seen = w.(http.Flusher)
		})
		writer := &plainResponseWriter{header: http.Header{}}
		Middleware(store, handler).ServeHTTP(writer, httptest.NewRequest(http.MethodPost, "/api/x", nil))
		if seen {
			t.Fatal("handler saw http.Flusher on a plain writer")
		}
	})
}

func TestFlusherRecorderWithoutUnderlyingFlusher(t *testing.T) {
	recorder := &statusRecorder{
		ResponseWriter: &plainResponseWriter{header: http.Header{}},
		status:         http.StatusOK,
	}
	// Must be a silent no-op, not a panic.
	flusherRecorder{statusRecorder: recorder}.Flush()
}

// getAudit calls the registered read route and decodes the success payload.
func getAudit(t *testing.T, store *Store, method, target string) (*httptest.ResponseRecorder, auditResponse) {
	t.Helper()
	mux := http.NewServeMux()
	NewAPI(store).Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(method, target, nil))

	var body auditResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return rec, body
}

// auditErrorBody is the error envelope the read route returns.
type auditErrorBody struct {
	Success bool   `json:"success"`
	Error   string `json:"error"`
}

func decodeAuditError(t *testing.T, rec *httptest.ResponseRecorder) auditErrorBody {
	t.Helper()
	var body auditErrorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
	}
	return body
}

func TestAuditEndpointEmptyTable(t *testing.T) {
	store := openTestAudit(t)
	rec, body := getAudit(t, store, http.MethodGet, "/api/audit")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if body.Entries == nil || len(body.Entries) != 0 || body.Count != 0 {
		t.Fatalf("body = %+v, want an empty non-nil entries list", body)
	}
	if !strings.Contains(rec.Body.String(), `"entries":[]`) {
		t.Fatalf("body %q does not encode entries as []", rec.Body.String())
	}
}

func TestAuditEndpointServesEntriesAndFilters(t *testing.T) {
	store := openTestAudit(t)
	recordEntries(t, store,
		testEntry("alice", "POST", "/api/a", 200),
		testEntry("alice", "PUT", "/api/b", 201),
		testEntry("bob", "POST", "/api/c", 500),
	)

	rec, body := getAudit(t, store, http.MethodGet, "/api/audit")
	if rec.Code != http.StatusOK || body.Count != 3 || len(body.Entries) != 3 {
		t.Fatalf("status/body = %d %+v, want 3 entries", rec.Code, body)
	}
	if body.Entries[0].Actor != "bob" || body.Entries[2].Actor != "alice" {
		t.Fatalf("entries are not newest first: %+v", body.Entries)
	}

	_, byActor := getAudit(t, store, http.MethodGet, "/api/audit?actor=alice")
	if byActor.Count != 2 {
		t.Fatalf("actor filter count = %d, want 2", byActor.Count)
	}
	_, byMethod := getAudit(t, store, http.MethodGet, "/api/audit?method=POST")
	if byMethod.Count != 2 {
		t.Fatalf("method filter count = %d, want 2", byMethod.Count)
	}
	_, combined := getAudit(t, store, http.MethodGet, "/api/audit?actor=alice&method=POST&limit=1")
	if combined.Count != 1 || combined.Entries[0].Path != "/api/a" {
		t.Fatalf("combined filter = %+v, want one /api/a entry", combined)
	}

	// A too-large limit is clamped to MaxLimit by the read route.
	insertBatch(t, store, MaxLimit+5)
	_, clamped := getAudit(t, store, http.MethodGet, "/api/audit?limit=1000")
	if clamped.Count != MaxLimit || len(clamped.Entries) != MaxLimit {
		t.Fatalf("clamped count = %d, want %d", clamped.Count, MaxLimit)
	}
}

func TestAuditEndpointRejectsInvalidLimit(t *testing.T) {
	store := openTestAudit(t)
	for _, target := range []string{
		"/api/audit?limit=abc",
		"/api/audit?limit=0",
		"/api/audit?limit=-2",
	} {
		rec, _ := getAudit(t, store, http.MethodGet, target)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s = %d, want 400", target, rec.Code)
		}
		body := decodeAuditError(t, rec)
		if body.Success || body.Error == "" {
			t.Fatalf("%s error body = %+v, want a failure envelope", target, body)
		}
	}
}

func TestAuditEndpointNilStore(t *testing.T) {
	rec, _ := getAudit(t, nil, http.MethodGet, "/api/audit")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503: %s", rec.Code, rec.Body.String())
	}
	if body := decodeAuditError(t, rec); body.Success || body.Error != "audit store unavailable" {
		t.Fatalf("error body = %+v", body)
	}
}

func TestAuditEndpointStoreError(t *testing.T) {
	store := openTestAudit(t)
	if _, err := store.db.Exec("DROP TABLE audit_log"); err != nil {
		t.Fatalf("drop table: %v", err)
	}
	rec, _ := getAudit(t, store, http.MethodGet, "/api/audit")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	if body := decodeAuditError(t, rec); body.Success || body.Error == "" {
		t.Fatalf("error body = %+v, want a failure envelope", body)
	}
}

func TestAuditEndpointRejectsNonGET(t *testing.T) {
	store := openTestAudit(t)
	rec, _ := getAudit(t, store, http.MethodPost, "/api/audit")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
	if body := decodeAuditError(t, rec); body.Error != "Method not allowed" {
		t.Fatalf("error body = %+v", body)
	}
}
