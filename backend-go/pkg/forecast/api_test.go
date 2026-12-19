package forecast

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/metrics"
)

type forecastBody struct {
	Samples          int     `json:"samples"`
	From             int64   `json:"from"`
	To               int64   `json:"to"`
	Current          float64 `json:"current"`
	SlopePerHour     float64 `json:"slopePerHour"`
	RSquared         float64 `json:"rSquared"`
	Projected        float64 `json:"projected"`
	ETA              *int64  `json:"eta"`
	InsufficientData bool    `json:"insufficientData"`
}

type responseBody struct {
	Success   bool         `json:"success"`
	Host      string       `json:"host"`
	Metric    string       `json:"metric"`
	From      int64        `json:"from"`
	To        int64        `json:"to"`
	Step      int64        `json:"step"`
	Horizon   int64        `json:"horizon"`
	Threshold *float64     `json:"threshold"`
	Forecast  forecastBody `json:"forecast"`
	Buckets   int          `json:"buckets"`
	Error     string       `json:"error"`
}

type apiHarness struct {
	api   *API
	store *metrics.Store
	mux   *http.ServeMux
	now   time.Time
}

func newAPIHarness(t *testing.T) *apiHarness {
	t.Helper()
	store, err := metrics.Open(filepath.Join(t.TempDir(), "metrics.sqlite"))
	if err != nil {
		t.Fatalf("metrics.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	h := &apiHarness{store: store, now: time.Unix(1_700_000_000, 0).UTC()}
	api, err := NewAPI(Options{Store: store, Now: func() time.Time { return h.now }})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	h.api = api
	h.mux = http.NewServeMux()
	api.Register(h.mux)
	return h
}

func (h *apiHarness) record(t *testing.T, offsets ...time.Duration) {
	t.Helper()
	for i, offset := range offsets {
		samples := map[string]float64{"zfs.tank_used_tb": float64(i + 1)}
		if err := h.store.Record(context.Background(), "host-1", h.now.Add(-offset), samples); err != nil {
			t.Fatalf("Record: %v", err)
		}
	}
}

func (h *apiHarness) get(t *testing.T, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	return rec
}

func decodeResponse(t *testing.T, rec *httptest.ResponseRecorder) responseBody {
	t.Helper()
	var body responseBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return body
}

func TestNewAPIRequiresStore(t *testing.T) {
	if _, err := NewAPI(Options{}); err == nil {
		t.Fatal("NewAPI without a store = nil error")
	}
}

func TestNilAPIRegisterDoesNotPanic(t *testing.T) {
	var api *API
	api.Register(http.NewServeMux())
	(&API{}).Register(nil)
}

func TestForecastMethodNotAllowed(t *testing.T) {
	h := newAPIHarness(t)
	req := httptest.NewRequest(http.MethodPost, "/api/forecast?host=h&metric=m", nil)
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
	}
	if allow := rec.Header().Get("Allow"); allow != http.MethodGet {
		t.Fatalf("Allow = %q, want GET", allow)
	}
	body := decodeResponse(t, rec)
	if body.Success || body.Error == "" {
		t.Fatalf("body = %+v, want success false with an error", body)
	}
}

func TestForecastRequiresHostAndMetric(t *testing.T) {
	h := newAPIHarness(t)
	cases := []struct {
		target string
		want   string
	}{
		{"/api/forecast", "host is required"},
		{"/api/forecast?host=host-1", "metric is required"},
	}
	for _, tc := range cases {
		rec := h.get(t, tc.target)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET %s = %d, want 400", tc.target, rec.Code)
		}
		body := decodeResponse(t, rec)
		if body.Success || body.Error != tc.want {
			t.Fatalf("GET %s body = %+v, want error %q", tc.target, body, tc.want)
		}
	}
}

func TestForecastDefaults(t *testing.T) {
	h := newAPIHarness(t)
	h.record(t, 3*time.Hour, 2*time.Hour, time.Hour)

	rec := h.get(t, "/api/forecast?host=host-1&metric=zfs.tank_used_tb")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d, body %s", rec.Code, rec.Body.String())
	}
	body := decodeResponse(t, rec)
	if !body.Success || body.Host != "host-1" || body.Metric != "zfs.tank_used_tb" {
		t.Fatalf("body = %+v", body)
	}
	if body.To != h.now.Unix() || body.From != h.now.Add(-24*time.Hour).Unix() {
		t.Fatalf("window = [%d,%d], want default last 24h", body.From, body.To)
	}
	if body.Horizon != int64((24 * time.Hour).Seconds()) {
		t.Fatalf("horizon = %d, want 24h", body.Horizon)
	}
	if body.Step != 173 { // ceil(86400/500)
		t.Fatalf("step = %d, want 173", body.Step)
	}
	if body.Buckets != 3 || body.Forecast.Samples != 3 {
		t.Fatalf("buckets = %d samples = %d, want 3/3", body.Buckets, body.Forecast.Samples)
	}
	if body.Forecast.SlopePerHour <= 0 {
		t.Fatalf("slope = %v, want positive", body.Forecast.SlopePerHour)
	}
	if body.Threshold != nil {
		t.Fatalf("threshold = %v, want omitted", *body.Threshold)
	}
	if strings.Contains(rec.Body.String(), `"threshold"`) {
		t.Fatalf("body %s contains an omitted threshold", rec.Body.String())
	}
}

func TestForecastExplicitStepAndThreshold(t *testing.T) {
	h := newAPIHarness(t)
	h.record(t, 3*time.Hour, 2*time.Hour, time.Hour)

	rec := h.get(t, "/api/forecast?host=host-1&metric=zfs.tank_used_tb&step=1h&threshold=10")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d, body %s", rec.Code, rec.Body.String())
	}
	body := decodeResponse(t, rec)
	if body.Step != 3600 {
		t.Fatalf("step = %d, want 3600", body.Step)
	}
	if body.Threshold == nil || *body.Threshold != 10 {
		t.Fatalf("threshold = %v, want 10 echoed", body.Threshold)
	}
	if body.Buckets != 3 || body.Forecast.Samples != 3 {
		t.Fatalf("buckets = %d samples = %d, want 3/3", body.Buckets, body.Forecast.Samples)
	}
	if body.Forecast.SlopePerHour != 1 {
		t.Fatalf("slope = %v, want 1", body.Forecast.SlopePerHour)
	}
	if body.Forecast.RSquared != 1 {
		t.Fatalf("rSquared = %v, want 1", body.Forecast.RSquared)
	}
	if body.Forecast.Projected != 27 { // current 3 + 1/h * 24h
		t.Fatalf("projected = %v, want 27", body.Forecast.Projected)
	}
	if body.Forecast.ETA == nil || *body.Forecast.ETA <= body.Forecast.To {
		t.Fatalf("eta = %v, want a future timestamp past %d", body.Forecast.ETA, body.Forecast.To)
	}
	if body.Forecast.InsufficientData {
		t.Fatal("insufficientData = true for a full fit")
	}
}

func TestForecastUsesBucketAverage(t *testing.T) {
	h := newAPIHarness(t)
	// -55m and -50m share the newest hour bucket (values 1 and 3, average 2).
	if err := h.store.Record(context.Background(), "host-1", h.now.Add(-55*time.Minute), map[string]float64{"zfs.tank_used_tb": 1}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if err := h.store.Record(context.Background(), "host-1", h.now.Add(-50*time.Minute), map[string]float64{"zfs.tank_used_tb": 3}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if err := h.store.Record(context.Background(), "host-1", h.now.Add(-125*time.Minute), map[string]float64{"zfs.tank_used_tb": 5}); err != nil {
		t.Fatalf("Record: %v", err)
	}

	body := decodeResponse(t, h.get(t, "/api/forecast?host=host-1&metric=zfs.tank_used_tb&step=1h"))
	if body.Buckets != 2 {
		t.Fatalf("buckets = %d, want 2", body.Buckets)
	}
	if body.Forecast.Current != 2 {
		t.Fatalf("current = %v, want the newest bucket average 2", body.Forecast.Current)
	}
}

func TestForecastInsufficientData(t *testing.T) {
	h := newAPIHarness(t)
	rec := h.get(t, "/api/forecast?host=host-1&metric=zfs.tank_used_tb")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d, want 200", rec.Code)
	}
	body := decodeResponse(t, rec)
	if !body.Success || !body.Forecast.InsufficientData {
		t.Fatalf("body = %+v, want insufficientData", body)
	}
	if body.Forecast.Samples != 0 || body.Forecast.SlopePerHour != 0 || body.Forecast.RSquared != 0 {
		t.Fatalf("forecast = %+v, want zero fit fields", body.Forecast)
	}
	if body.Forecast.Projected != body.Forecast.Current || body.Forecast.ETA != nil {
		t.Fatalf("forecast = %+v, want projected=current and eta=null", body.Forecast)
	}
	if body.Buckets != 0 {
		t.Fatalf("buckets = %d, want 0", body.Buckets)
	}
}

func TestForecastHorizonCapped(t *testing.T) {
	h := newAPIHarness(t)
	h.record(t, 2*time.Hour, time.Hour)

	body := decodeResponse(t, h.get(t, "/api/forecast?host=host-1&metric=zfs.tank_used_tb&horizon=1000h"))
	if body.Horizon != int64((30 * 24 * time.Hour).Seconds()) {
		t.Fatalf("horizon = %d, want the 30 day cap", body.Horizon)
	}
}

func TestForecastRFC3339Window(t *testing.T) {
	h := newAPIHarness(t)
	from := h.now.Add(-24 * time.Hour).Format(time.RFC3339)
	to := h.now.Format(time.RFC3339)
	query := url.Values{"host": {"host-1"}, "metric": {"zfs.tank_used_tb"}, "from": {from}, "to": {to}}

	body := decodeResponse(t, h.get(t, "/api/forecast?"+query.Encode()))
	if body.From != h.now.Add(-24*time.Hour).Unix() || body.To != h.now.Unix() {
		t.Fatalf("window = [%d,%d], want the RFC3339 instants", body.From, body.To)
	}
}

func TestForecastInvalidParams(t *testing.T) {
	h := newAPIHarness(t)
	targets := []string{
		"/api/forecast?host=h&metric=m&from=abc",
		"/api/forecast?host=h&metric=m&to=abc",
		"/api/forecast?host=h&metric=m&from=2000&to=1000",
		"/api/forecast?host=h&metric=m&step=0s",
		"/api/forecast?host=h&metric=m&step=abc",
		"/api/forecast?host=h&metric=m&horizon=0s",
		"/api/forecast?host=h&metric=m&horizon=abc",
		"/api/forecast?host=h&metric=m&threshold=abc",
		"/api/forecast?host=h&metric=m&threshold=NaN",
		"/api/forecast?host=h&metric=m&threshold=Inf",
	}
	for _, target := range targets {
		rec := h.get(t, target)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET %s = %d, want 400 (body %s)", target, rec.Code, rec.Body.String())
		}
		body := decodeResponse(t, rec)
		if body.Success || body.Error == "" {
			t.Fatalf("GET %s body = %+v, want success false with an error", target, body)
		}
	}
}

func TestForecastStoreError(t *testing.T) {
	store, err := metrics.Open(filepath.Join(t.TempDir(), "metrics.sqlite"))
	if err != nil {
		t.Fatalf("metrics.Open: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	api, err := NewAPI(Options{Store: store})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	mux := http.NewServeMux()
	api.Register(mux)

	req := httptest.NewRequest(http.MethodGet, "/api/forecast?host=h&metric=m", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET on a closed store = %d, want 500", rec.Code)
	}
	body := decodeResponse(t, rec)
	if body.Success || body.Error == "" {
		t.Fatalf("body = %+v, want success false with an error", body)
	}
}
