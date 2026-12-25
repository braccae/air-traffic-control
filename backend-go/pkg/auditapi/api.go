package auditapi

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/auth"
)

// Middleware records every mutating /api request in store after the wrapped
// handler returns. A nil store is a pass-through. Recording is best effort: a
// store error is logged once and never changes the response.
func Middleware(store *Store, next http.Handler) http.Handler {
	if store == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !mutatingMethod(r.Method) || !strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}

		recorder := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		var writer http.ResponseWriter = recorder
		if _, ok := w.(http.Flusher); ok {
			writer = flusherRecorder{statusRecorder: recorder}
		}

		// The record happens after the handler (defer also covers a panic), so
		// the status is final. Only the path is stored: no query string, body,
		// headers, cookies or client address.
		defer func() {
			entry := Entry{
				Timestamp: time.Now().UTC().Format(time.RFC3339),
				Actor:     "unknown",
				Method:    r.Method,
				Path:      r.URL.Path,
				Status:    recorder.status,
			}
			if principal, ok := auth.PrincipalFromContext(r.Context()); ok {
				entry.Role = string(principal.Role)
				if principal.Username != "" {
					entry.Actor = principal.Username
				}
			}
			if err := store.Record(entry); err != nil {
				log.Printf("audit: record %s %s: %v", r.Method, r.URL.Path, err)
			}
		}()

		next.ServeHTTP(writer, r)
	})
}

// mutatingMethod reports whether method can change state.
func mutatingMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

// statusRecorder captures the status code a handler writes while forwarding
// everything else. The status starts at 200 because net/http assumes it when a
// handler never calls WriteHeader.
type statusRecorder struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (r *statusRecorder) WriteHeader(status int) {
	if r.wrote {
		return
	}
	r.wrote = true
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(p []byte) (int, error) {
	if !r.wrote {
		r.wrote = true
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(p)
}

// flusherRecorder keeps http.Flusher available to streaming handlers. It is
// only used when the wrapped writer implements it.
type flusherRecorder struct {
	*statusRecorder
}

func (r flusherRecorder) Flush() {
	if f, ok := r.statusRecorder.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// API serves the read-only audit log.
type API struct {
	store *Store
}

// NewAPI builds the audit read API. A nil store is accepted: the route is
// still registered and answers 503 instead of 404.
func NewAPI(store *Store) *API {
	return &API{store: store}
}

// Register mounts the audit routes on mux.
func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("/api/audit", a.handleAudit)
	mux.HandleFunc("/api/audit/export", a.handleAuditExport)
}

// auditResponse is the GET /api/audit payload. Entries is always [], never
// null, and Count is its length.
type auditResponse struct {
	Entries []Entry `json:"entries"`
	Count   int     `json:"count"`
}

// handleAudit serves the recorded mutations, newest first.
func (a *API) handleAudit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "error": "Method not allowed"})
		return
	}
	query, err := requestQuery(r.URL.Query())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}
	if a.store == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"success": false, "error": "audit store unavailable"})
		return
	}

	entries, err := a.store.List(query)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}
	if entries == nil {
		entries = []Entry{}
	}
	writeJSON(w, http.StatusOK, auditResponse{Entries: entries, Count: len(entries)})
}

// auditExportColumns is the CSV header of GET /api/audit/export, in the order of
// the exported entry fields.
var auditExportColumns = []string{"id", "ts", "actor", "role", "method", "path", "status"}

// csvSafeCell neutralizes spreadsheet formula triggers at the start of a CSV
// cell by prefixing a single apostrophe, so spreadsheet apps treat the value
// as text. Non-triggering values are returned unchanged.
func csvSafeCell(s string) string {
	if s == "" {
		return s
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	}
	return s
}

// handleAuditExport serves the same filtered trail as GET /api/audit as a CSV
// attachment. It reuses the read route's query parsing, so both routes accept
// exactly the same limit, actor and method parameters.
func (a *API) handleAuditExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "error": "Method not allowed"})
		return
	}
	query, err := requestQuery(r.URL.Query())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}
	if a.store == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"success": false, "error": "audit store unavailable"})
		return
	}

	entries, err := a.store.List(query)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}

	stamp := time.Now().UTC().Format("20060102T150405Z")
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", "audit-export-"+stamp+".csv"))
	w.WriteHeader(http.StatusOK)

	writer := csv.NewWriter(w)
	_ = writer.Write(auditExportColumns)
	for _, entry := range entries {
		_ = writer.Write([]string{
			strconv.FormatInt(entry.ID, 10),
			csvSafeCell(entry.Timestamp),
			csvSafeCell(entry.Actor),
			csvSafeCell(entry.Role),
			csvSafeCell(entry.Method),
			csvSafeCell(entry.Path),
			strconv.Itoa(entry.Status),
		})
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		log.Printf("audit: export CSV: %v", err)
	}
}

// requestQuery parses the optional limit, actor and method query parameters.
func requestQuery(values url.Values) (Query, error) {
	limit, err := requestLimit(values)
	if err != nil {
		return Query{}, err
	}
	return Query{
		Limit:  limit,
		Actor:  values.Get("actor"),
		Method: values.Get("method"),
	}, nil
}

// requestLimit parses the optional limit query parameter: absent means
// DefaultLimit, values above MaxLimit are clamped, and a non-integer or
// below-one value is rejected.
func requestLimit(query url.Values) (int, error) {
	raw := strings.TrimSpace(query.Get("limit"))
	if raw == "" {
		return DefaultLimit, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("limit: %q is not an integer", raw)
	}
	if value < 1 {
		return 0, fmt.Errorf("limit: must be at least 1")
	}
	if value > MaxLimit {
		return MaxLimit, nil
	}
	return value, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
