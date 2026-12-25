package auditapi

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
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

// serveAudit calls the registered audit routes and returns the raw response.
func serveAudit(t *testing.T, store *Store, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	NewAPI(store).Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec
}

// getAudit calls the registered read route and decodes the success payload.
func getAudit(t *testing.T, store *Store, method, target string) (*httptest.ResponseRecorder, auditResponse) {
	t.Helper()
	rec := serveAudit(t, store, method, target)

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

var auditExportColumnsWant = []string{"id", "ts", "actor", "role", "method", "path", "status"}

// readExportCSV parses an export body back into rows, failing on malformed CSV.
func readExportCSV(t *testing.T, body string) [][]string {
	t.Helper()
	rows, err := csv.NewReader(strings.NewReader(body)).ReadAll()
	if err != nil {
		t.Fatalf("parse export CSV %q: %v", body, err)
	}
	return rows
}

func TestAuditExportServesCSVRowsNewestFirst(t *testing.T) {
	store := openTestAudit(t)
	recordEntries(t, store,
		testEntry("alice", "POST", "/api/a", 200),
		testEntry("bob", "PUT", "/api/b", 201),
	)

	rec := serveAudit(t, store, http.MethodGet, "/api/audit/export")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "text/csv; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want text/csv", got)
	}
	disposition := rec.Header().Get("Content-Disposition")
	if !regexp.MustCompile(`^attachment; filename="audit-export-\d{8}T\d{6}Z\.csv"$`).MatchString(disposition) {
		t.Fatalf("Content-Disposition = %q, want an attachment with a UTC stamp", disposition)
	}

	rows := readExportCSV(t, rec.Body.String())
	if len(rows) != 3 {
		t.Fatalf("export has %d rows, want header + 2: %v", len(rows), rows)
	}
	if !slices.Equal(rows[0], auditExportColumnsWant) {
		t.Fatalf("header = %v, want %v", rows[0], auditExportColumnsWant)
	}
	// Newest first, and every column of the row is the stored entry.
	if rows[1][2] != "bob" || rows[1][4] != "PUT" || rows[1][5] != "/api/b" || rows[1][6] != "201" {
		t.Fatalf("newest row = %v, want bob PUT /api/b 201", rows[1])
	}
	if rows[2][2] != "alice" || rows[2][4] != "POST" || rows[2][5] != "/api/a" || rows[2][6] != "200" {
		t.Fatalf("oldest row = %v, want alice POST /api/a 200", rows[2])
	}
	if rows[1][1] != "2026-01-02T03:04:05Z" || rows[1][3] != "admin" {
		t.Fatalf("row = %v, want the stored ts and role", rows[1])
	}
	newestID, err := strconv.Atoi(rows[1][0])
	if err != nil {
		t.Fatalf("newest id %q is not an integer: %v", rows[1][0], err)
	}
	oldestID, err := strconv.Atoi(rows[2][0])
	if err != nil {
		t.Fatalf("oldest id %q is not an integer: %v", rows[2][0], err)
	}
	if newestID <= oldestID {
		t.Fatalf("ids are not descending in the export: %d, %d", newestID, oldestID)
	}
}

func TestAuditExportAppliesFiltersAndLimit(t *testing.T) {
	store := openTestAudit(t)
	recordEntries(t, store,
		testEntry("alice", "POST", "/api/a", 200),
		testEntry("alice", "PUT", "/api/b", 201),
		testEntry("bob", "POST", "/api/c", 500),
	)

	cases := []struct {
		name   string
		target string
		paths  []string
	}{
		{"actor", "/api/audit/export?actor=alice", []string{"/api/b", "/api/a"}},
		{"method", "/api/audit/export?method=POST", []string{"/api/c", "/api/a"}},
		{"limit", "/api/audit/export?limit=1", []string{"/api/c"}},
		{"combined", "/api/audit/export?actor=alice&method=POST&limit=1", []string{"/api/a"}},
		{"no match", "/api/audit/export?actor=nobody", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveAudit(t, store, http.MethodGet, tc.target)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
			}
			rows := readExportCSV(t, rec.Body.String())
			if len(rows) != len(tc.paths)+1 {
				t.Fatalf("%s has %d rows, want header + %d: %v", tc.target, len(rows), len(tc.paths), rows)
			}
			for i, want := range tc.paths {
				if rows[i+1][5] != want {
					t.Fatalf("%s row %d path = %q, want %q", tc.target, i, rows[i+1][5], want)
				}
			}
		})
	}
}

func TestAuditExportEmptyResultIsHeaderOnly(t *testing.T) {
	store := openTestAudit(t)
	rec := serveAudit(t, store, http.MethodGet, "/api/audit/export")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	want := strings.Join(auditExportColumnsWant, ",") + "\n"
	if rec.Body.String() != want {
		t.Fatalf("body = %q, want exactly %q", rec.Body.String(), want)
	}
}

func TestAuditExportQuotesSpecialCharacters(t *testing.T) {
	store := openTestAudit(t)
	recordEntries(t, store,
		testEntry("alice,admin", "POST", "/api/nodes", 200),
		testEntry("bob", "PUT", `/api/quote/"x"`, 201),
	)

	rec := serveAudit(t, store, http.MethodGet, "/api/audit/export")
	body := rec.Body.String()
	if !strings.Contains(body, `"alice,admin"`) {
		t.Fatalf("body %q does not quote the comma in the actor", body)
	}
	if !strings.Contains(body, `"/api/quote/""x"""`) {
		t.Fatalf("body %q does not quote the path", body)
	}

	// encoding/csv wrote it, so encoding/csv parses the original values back.
	rows := readExportCSV(t, body)
	if len(rows) != 3 {
		t.Fatalf("export has %d rows, want 3: %v", len(rows), rows)
	}
	if rows[1][2] != "bob" || rows[1][5] != `/api/quote/"x"` {
		t.Fatalf("newest row = %v, want the quoted path intact", rows[1])
	}
	if rows[2][2] != "alice,admin" || rows[2][5] != "/api/nodes" {
		t.Fatalf("oldest row = %v, want the comma actor intact", rows[2])
	}
}

func TestAuditExportNeutralizesFormulaCells(t *testing.T) {
	store := openTestAudit(t)
	recordEntries(t, store,
		Entry{Timestamp: "2026-01-02T03:04:05Z", Actor: "alice", Role: "admin", Method: "POST", Path: "/api/nodes", Status: 200},
		Entry{
			Timestamp: `=HYPERLINK("http://x")`,
			Actor:     "+cmd",
			Role:      "-1+1",
			Method:    "@SUM(A1)",
			Path:      "\t=cmd",
			Status:    201,
		},
	)

	rec := serveAudit(t, store, http.MethodGet, "/api/audit/export")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	rows := readExportCSV(t, rec.Body.String())
	if len(rows) != 3 {
		t.Fatalf("export has %d rows, want 3: %v", len(rows), rows)
	}
	wantTrigger := []string{
		`'=HYPERLINK("http://x")`, "'+cmd", "'-1+1", "'@SUM(A1)", "'\t=cmd", "201",
	}
	if !slices.Equal(rows[1][1:], wantTrigger) {
		t.Fatalf("triggering row = %v, want %v", rows[1], wantTrigger)
	}
	wantNormal := []string{"2026-01-02T03:04:05Z", "alice", "admin", "POST", "/api/nodes", "200"}
	if !slices.Equal(rows[2][1:], wantNormal) {
		t.Fatalf("normal row = %v, want %v", rows[2], wantNormal)
	}
}

func TestCsvSafeCell(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"node-a", "node-a"},
		{"10.0.0.1", "10.0.0.1"},
		{"'=already", "'=already"},
		{`=HYPERLINK("http://x")`, `'=HYPERLINK("http://x")`},
		{"+cmd", "'+cmd"},
		{"-1+1", "'-1+1"},
		{"@SUM(A1)", "'@SUM(A1)"},
		{"\tcmd", "'\tcmd"},
		{"\rcmd", "'\rcmd"},
	}
	for _, tc := range cases {
		if got := csvSafeCell(tc.in); got != tc.want {
			t.Fatalf("csvSafeCell(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestAuditExportRejectsInvalidRequests(t *testing.T) {
	store := openTestAudit(t)
	cases := []struct {
		name, method, target string
		want                 int
	}{
		{"non-integer limit", http.MethodGet, "/api/audit/export?limit=abc", http.StatusBadRequest},
		{"zero limit", http.MethodGet, "/api/audit/export?limit=0", http.StatusBadRequest},
		{"post", http.MethodPost, "/api/audit/export", http.StatusMethodNotAllowed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveAudit(t, store, tc.method, tc.target)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.want, rec.Body.String())
			}
			if body := decodeAuditError(t, rec); body.Success || body.Error == "" {
				t.Fatalf("error body = %+v, want a failure envelope", body)
			}
		})
	}
}

func TestAuditRoutesNilStoreAnswer503(t *testing.T) {
	for _, target := range []string{"/api/audit", "/api/audit/export"} {
		t.Run(target, func(t *testing.T) {
			rec := serveAudit(t, nil, http.MethodGet, target)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want 503: %s", rec.Code, rec.Body.String())
			}
			if body := decodeAuditError(t, rec); body.Success || body.Error != "audit store unavailable" {
				t.Fatalf("error body = %+v", body)
			}
		})
	}
}

func TestAuditExportStoreError(t *testing.T) {
	store := openTestAudit(t)
	if _, err := store.db.Exec("DROP TABLE audit_log"); err != nil {
		t.Fatalf("drop table: %v", err)
	}
	rec := serveAudit(t, store, http.MethodGet, "/api/audit/export")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	if body := decodeAuditError(t, rec); body.Success || body.Error == "" {
		t.Fatalf("error body = %+v, want a failure envelope", body)
	}
}

// failingWriter is a ResponseWriter whose body writes always fail, like a
// client that disconnects mid-export.
type failingWriter struct{ header http.Header }

func (w *failingWriter) Header() http.Header       { return w.header }
func (w *failingWriter) WriteHeader(int)           {}
func (w *failingWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

func TestAuditExportSurvivesBodyWriteFailure(t *testing.T) {
	store := openTestAudit(t)
	recordEntries(t, store, testEntry("alice", "POST", "/api/a", 200))

	// The status is already committed when the body write fails, so the only
	// contract is that the handler neither panics nor retries the response.
	NewAPI(store).handleAuditExport(&failingWriter{header: http.Header{}}, httptest.NewRequest(http.MethodGet, "/api/audit/export", nil))
}
