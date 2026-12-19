package forecast

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/metrics"
)

const (
	// defaultWindow is the [from, to) span served when neither is given.
	defaultWindow = 24 * time.Hour
	// defaultHorizon is the projection distance used when horizon is absent.
	defaultHorizon = 24 * time.Hour
	// maxHorizon caps the projection distance at 30 days.
	maxHorizon = 30 * 24 * time.Hour
	// defaultBuckets is the bucket count the default step aims for.
	defaultBuckets = 500
)

// Options configures the read-only forecast API.
type Options struct {
	// Store is the metrics history to read.
	Store *metrics.Store
	// Now overrides the clock (defaults to time.Now); it only affects the
	// default from/to window.
	Now func() time.Time
}

// API serves the read-only capacity forecast over HTTP.
type API struct {
	store *metrics.Store
	now   func() time.Time
}

// NewAPI builds the forecast API. A nil store is a configuration error so the
// daemon fails loudly instead of serving a forecast over nothing.
func NewAPI(opts Options) (*API, error) {
	if opts.Store == nil {
		return nil, fmt.Errorf("forecast API: store is required")
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &API{store: opts.Store, now: now}, nil
}

// Register mounts the read-only forecast route on mux.
func (a *API) Register(mux *http.ServeMux) {
	if a == nil || mux == nil {
		return
	}
	mux.HandleFunc("/api/forecast", a.handleForecast)
	mux.HandleFunc("/api/forecast/capacity", a.handleCapacity)
}

// forecastPayload is the Forecast plus the flag that says the fit had too few
// samples. The flag is omitted on a successful fit.
type forecastPayload struct {
	Forecast
	InsufficientData bool `json:"insufficientData,omitempty"`
}

// forecastResponse is the GET /api/forecast payload. Field order is fixed so
// the same data always encodes to the same bytes.
type forecastResponse struct {
	Success   bool            `json:"success"`
	Host      string          `json:"host"`
	Metric    string          `json:"metric"`
	From      int64           `json:"from"`
	To        int64           `json:"to"`
	Step      int64           `json:"step"`
	Horizon   int64           `json:"horizon"`
	Threshold *float64        `json:"threshold,omitempty"`
	Forecast  forecastPayload `json:"forecast"`
	Buckets   int             `json:"buckets"`
}

func (a *API) handleForecast(w http.ResponseWriter, r *http.Request) {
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

	window, err := a.parseWindowQuery(q)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	from, to := window.from, window.to
	step, stepSeconds, horizon := window.step, window.stepSeconds, window.horizon

	var threshold *float64
	if raw := strings.TrimSpace(q.Get("threshold")); raw != "" {
		parsed, err := strconv.ParseFloat(raw, 64)
		if err != nil || !finite(parsed) {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid threshold %q: want a finite number", raw))
			return
		}
		threshold = &parsed
	}

	buckets, err := a.store.QueryBuckets(r.Context(), metrics.BucketQuery{
		HostID: host,
		Metric: metric,
		From:   from,
		To:     to,
		Step:   step,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	points := make([]Point, len(buckets))
	for i, b := range buckets {
		points[i] = Point{TS: b.TS, Value: b.Avg}
	}

	fc, fitErr := Linear(points, horizon, threshold)
	insufficient := false
	switch {
	case fitErr == nil:
	case errors.Is(fitErr, ErrInsufficientData):
		insufficient = true
	default:
		writeError(w, http.StatusInternalServerError, fitErr.Error())
		return
	}

	writeJSON(w, http.StatusOK, forecastResponse{
		Success:   true,
		Host:      host,
		Metric:    metric,
		From:      from.Unix(),
		To:        to.Unix(),
		Step:      stepSeconds,
		Horizon:   int64(horizon / time.Second),
		Threshold: threshold,
		Forecast:  forecastPayload{Forecast: fc, InsufficientData: insufficient},
		Buckets:   len(buckets),
	})
}

// windowQuery is the parsed [from, to) window, bucket step and projection
// horizon shared by the forecast endpoints.
type windowQuery struct {
	from        time.Time
	to          time.Time
	step        time.Duration
	stepSeconds int64
	horizon     time.Duration
}

// parseWindowQuery validates and defaults the from/to/step/horizon parameters
// with the same rules and messages for every forecast endpoint.
func (a *API) parseWindowQuery(q url.Values) (windowQuery, error) {
	to := a.now()
	if raw := strings.TrimSpace(q.Get("to")); raw != "" {
		parsed, err := parseTimeParam(raw)
		if err != nil {
			return windowQuery{}, err
		}
		to = parsed
	}
	from := to.Add(-defaultWindow)
	if raw := strings.TrimSpace(q.Get("from")); raw != "" {
		parsed, err := parseTimeParam(raw)
		if err != nil {
			return windowQuery{}, err
		}
		from = parsed
	}
	if !to.After(from) {
		return windowQuery{}, fmt.Errorf("to must be after from")
	}

	var step time.Duration
	if raw := strings.TrimSpace(q.Get("step")); raw != "" {
		parsed, err := time.ParseDuration(raw)
		if err != nil || parsed <= 0 {
			return windowQuery{}, fmt.Errorf("invalid step %q: want a positive Go duration such as 30s or 5m", raw)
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

	horizon := defaultHorizon
	if raw := strings.TrimSpace(q.Get("horizon")); raw != "" {
		parsed, err := time.ParseDuration(raw)
		if err != nil || parsed <= 0 {
			return windowQuery{}, fmt.Errorf("invalid horizon %q: want a positive Go duration such as 24h", raw)
		}
		horizon = parsed
		if horizon > maxHorizon {
			horizon = maxHorizon
		}
	}

	return windowQuery{
		from:        from,
		to:          to,
		step:        step,
		stepSeconds: stepSeconds,
		horizon:     horizon,
	}, nil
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
