package metrics

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	// defaultWindow is the [from, to) span served when neither is given.
	defaultWindow = time.Hour
	// defaultBuckets is the bucket count the default step aims for.
	defaultBuckets = 500
)

// Options configures the read-only metrics API.
type Options struct {
	// Store is the sample store to read.
	Store *Store
	// Now overrides the clock (defaults to time.Now); it only affects the
	// default from/to window.
	Now func() time.Time
}

// API serves the read-only metrics history over HTTP.
type API struct {
	store *Store
	now   func() time.Time
}

// NewAPI builds the metrics API. A nil store is a configuration error so the
// daemon fails loudly instead of serving an empty history.
func NewAPI(opts Options) (*API, error) {
	if opts.Store == nil {
		return nil, fmt.Errorf("metrics API: store is required")
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &API{store: opts.Store, now: now}, nil
}

// Register mounts both read-only routes on mux.
func (a *API) Register(mux *http.ServeMux) {
	if a == nil || mux == nil {
		return
	}
	mux.HandleFunc("/api/metrics/series", a.handleSeries)
	mux.HandleFunc("/api/metrics/summary", a.handleSummary)
}

// seriesResponse is the GET /api/metrics/series payload. Field order is fixed
// so the same data always encodes to the same bytes.
type seriesResponse struct {
	Success bool     `json:"success"`
	Host    string   `json:"host"`
	Metric  string   `json:"metric"`
	From    int64    `json:"from"`
	To      int64    `json:"to"`
	Step    int64    `json:"step"`
	Buckets []Bucket `json:"buckets"`
}

// summaryResponse is the GET /api/metrics/summary payload.
type summaryResponse struct {
	Success bool           `json:"success"`
	Host    string         `json:"host"`
	Metrics []SummaryEntry `json:"metrics"`
}

func (a *API) handleSeries(w http.ResponseWriter, r *http.Request) {
	if !requireGET(w, r) {
		return
	}
	q := r.URL.Query()

	host := strings.TrimSpace(q.Get("host"))
	if host == "" {
		writeError(w, http.StatusBadRequest, "host is required")
		return
	}
	metric := strings.TrimSpace(q.Get("metric"))
	if metric == "" {
		writeError(w, http.StatusBadRequest, "metric is required")
		return
	}

	to := a.now()
	if raw := strings.TrimSpace(q.Get("to")); raw != "" {
		parsed, err := parseTimeParam(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		to = parsed
	}
	from := to.Add(-defaultWindow)
	if raw := strings.TrimSpace(q.Get("from")); raw != "" {
		parsed, err := parseTimeParam(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		from = parsed
	}
	if !to.After(from) {
		writeError(w, http.StatusBadRequest, "to must be after from")
		return
	}

	var step time.Duration
	if raw := strings.TrimSpace(q.Get("step")); raw != "" {
		parsed, err := time.ParseDuration(raw)
		if err != nil || parsed <= 0 {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid step %q: want a positive Go duration such as 30s or 5m", raw))
			return
		}
		step = parsed
	} else {
		step = defaultStep(to.Sub(from))
	}
	// The store works in whole seconds; normalize here so the response
	// describes exactly what was queried.
	stepSeconds := int64(step / time.Second)
	if stepSeconds < 1 {
		stepSeconds = 1
	}
	step = time.Duration(stepSeconds) * time.Second

	limit := 0
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid limit %q: want a positive integer", raw))
			return
		}
		limit = parsed
		if limit > MaxLimit {
			limit = MaxLimit
		}
	}

	buckets, err := a.store.QueryBuckets(r.Context(), BucketQuery{
		HostID: host,
		Metric: metric,
		From:   from,
		To:     to,
		Step:   step,
		Limit:  limit,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, seriesResponse{
		Success: true,
		Host:    host,
		Metric:  metric,
		From:    from.Unix(),
		To:      to.Unix(),
		Step:    stepSeconds,
		Buckets: buckets,
	})
}

func (a *API) handleSummary(w http.ResponseWriter, r *http.Request) {
	if !requireGET(w, r) {
		return
	}
	host := strings.TrimSpace(r.URL.Query().Get("host"))
	if host == "" {
		writeError(w, http.StatusBadRequest, "host is required")
		return
	}

	entries, err := a.store.Summary(r.Context(), host)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, summaryResponse{
		Success: true,
		Host:    host,
		Metrics: entries,
	})
}

// requireGET rejects every method but GET with 405 and an Allow header.
func requireGET(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet {
		return true
	}
	w.Header().Set("Allow", http.MethodGet)
	writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	return false
}

// parseTimeParam accepts unix seconds or an RFC3339 timestamp.
func parseTimeParam(raw string) (time.Time, error) {
	if secs, err := strconv.ParseInt(raw, 10, 64); err == nil {
		if secs < 0 {
			return time.Time{}, fmt.Errorf("invalid unix time %q: must not be negative", raw)
		}
		return time.Unix(secs, 0).UTC(), nil
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("invalid time %q: want RFC3339 or unix seconds", raw)
}

// defaultStep picks the smallest whole-second step that keeps a window at or
// below defaultBuckets buckets (minimum one second).
func defaultStep(span time.Duration) time.Duration {
	if span <= 0 {
		return time.Second
	}
	seconds := int64(math.Ceil(span.Seconds()))
	step := (seconds + defaultBuckets - 1) / defaultBuckets
	if step < 1 {
		step = 1
	}
	return time.Duration(step) * time.Second
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{"success": false, "error": message})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
