package metrics

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

type seriesBody struct {
	Success bool     `json:"success"`
	Host    string   `json:"host"`
	Metric  string   `json:"metric"`
	From    int64    `json:"from"`
	To      int64    `json:"to"`
	Step    int64    `json:"step"`
	Buckets []Bucket `json:"buckets"`
	Error   string   `json:"error"`
}

type summaryBody struct {
	Success bool           `json:"success"`
	Host    string         `json:"host"`
	Metrics []SummaryEntry `json:"metrics"`
	Error   string         `json:"error"`
}

type apiHarness struct {
	api   *API
	store *Store
	mux   *http.ServeMux
	now   time.Time
}

func newAPIHarness(t *testing.T) *apiHarness {
	t.Helper()
	store := openTestStore(t)
	h := &apiHarness{store: store, now: time.Unix(1_700_000_000, 0)}
	api, err := NewAPI(Options{Store: store, Now: func() time.Time { return h.now }})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	h.api = api
	h.mux = http.NewServeMux()
	api.Register(h.mux)
	return h
}

func (h *apiHarness) get(t *testing.T, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	return rec
}

func decodeSeries(t *testing.T, rec *httptest.ResponseRecorder) seriesBody {
	t.Helper()
	var body seriesBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode series response %q: %v", rec.Body.String(), err)
	}
	return body
}

func decodeSummary(t *testing.T, rec *httptest.ResponseRecorder) summaryBody {
	t.Helper()
	var body summaryBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode summary response %q: %v", rec.Body.String(), err)
	}
	return body
}

func TestNewAPIRequiresStore(t *testing.T) {
	if _, err := NewAPI(Options{}); err == nil {
		t.Fatal("NewAPI without a store = nil error")
	}
}

func TestNewAPIDefaultClock(t *testing.T) {
	api, err := NewAPI(Options{Store: openTestStore(t)})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	if api.now == nil {
		t.Fatal("NewAPI did not install a default clock")
	}
}

func TestNilAPIRegisterDoesNotPanic(t *testing.T) {
	var api *API
	api.Register(http.NewServeMux())
	(&apiHarness{api: &API{}}).api.Register(nil)
}

func TestMethodNotAllowed(t *testing.T) {
	h := newAPIHarness(t)
	for _, target := range []string{"/api/metrics/series?host=h&metric=m", "/api/metrics/summary?host=h"} {
		req := httptest.NewRequest(http.MethodPost, target, nil)
		rec := httptest.NewRecorder()
		h.mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("POST %s = %d, want %d", target, rec.Code, http.StatusMethodNotAllowed)
		}
		if allow := rec.Header().Get("Allow"); allow != http.MethodGet {
			t.Fatalf("POST %s Allow = %q, want GET", target, allow)
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode 405 body: %v", err)
		}
		if body["success"] != false || body["error"] == "" {
			t.Fatalf("405 body = %v", body)
		}
	}
}

func TestSeriesBadRequests(t *testing.T) {
	h := newAPIHarness(t)
	cases := []string{
		"/api/metrics/series",
		"/api/metrics/series?host=node-a",
		"/api/metrics/series?host=node-a&metric=m&from=yesterday",
		"/api/metrics/series?host=node-a&metric=m&to=not-a-time",
		"/api/metrics/series?host=node-a&metric=m&from=-1",
		"/api/metrics/series?host=node-a&metric=m&step=0s",
		"/api/metrics/series?host=node-a&metric=m&step=abc",
		"/api/metrics/series?host=node-a&metric=m&limit=abc",
		"/api/metrics/series?host=node-a&metric=m&limit=0",
		"/api/metrics/series?host=node-a&metric=m&from=2000&to=1000",
	}
	for _, target := range cases {
		rec := h.get(t, target)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET %s = %d, want %d (%s)", target, rec.Code, http.StatusBadRequest, rec.Body.String())
		}
		body := decodeSeries(t, rec)
		if body.Success || body.Error == "" {
			t.Fatalf("GET %s body = %+v, want success=false with an error", target, body)
		}
	}
}

func TestSummaryMissingHost(t *testing.T) {
	h := newAPIHarness(t)
	rec := h.get(t, "/api/metrics/summary")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("GET summary without host = %d, want 400", rec.Code)
	}
	if body := decodeSummary(t, rec); body.Success || body.Error == "" {
		t.Fatalf("body = %+v", body)
	}
}

func TestSeriesDefaults(t *testing.T) {
	h := newAPIHarness(t)
	mustRecord(t, h.store, "node-a", h.now.Add(-10*time.Minute), map[string]float64{"cpu.usage": 42})

	rec := h.get(t, "/api/metrics/series?host=node-a&metric=cpu.usage")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET series = %d: %s", rec.Code, rec.Body.String())
	}
	body := decodeSeries(t, rec)
	if !body.Success || body.Host != "node-a" || body.Metric != "cpu.usage" {
		t.Fatalf("body = %+v", body)
	}
	if body.To != h.now.Unix() || body.From != h.now.Add(-time.Hour).Unix() {
		t.Fatalf("window = [%d, %d), want [%d, %d)", body.From, body.To, h.now.Add(-time.Hour).Unix(), h.now.Unix())
	}
	// (3600s / 500) rounded up is 8s.
	if body.Step != 8 {
		t.Fatalf("default step = %d, want 8", body.Step)
	}
	if len(body.Buckets) != 1 || body.Buckets[0].Count != 1 {
		t.Fatalf("buckets = %+v, want one bucket", body.Buckets)
	}
}

func TestSeriesExplicitWindowAndStep(t *testing.T) {
	h := newAPIHarness(t)
	mustRecord(t, h.store, "node-a", time.Unix(1_000, 0), map[string]float64{"m": 1})

	rec := h.get(t, "/api/metrics/series?host=node-a&metric=m&from=900&to=1100&step=30s&limit=10")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET series = %d: %s", rec.Code, rec.Body.String())
	}
	body := decodeSeries(t, rec)
	if body.From != 900 || body.To != 1100 || body.Step != 30 {
		t.Fatalf("echo = from %d to %d step %d, want 900/1100/30", body.From, body.To, body.Step)
	}
	if len(body.Buckets) != 1 || body.Buckets[0].TS != 990 {
		// 1000s is in the epoch-aligned [990, 1020) bucket.
		t.Fatalf("buckets = %+v", body.Buckets)
	}
}

func TestSeriesRFC3339Window(t *testing.T) {
	h := newAPIHarness(t)
	from := time.Date(2023, 11, 14, 22, 0, 0, 0, time.UTC)
	to := from.Add(time.Hour)
	mustRecord(t, h.store, "node-a", from.Add(30*time.Minute), map[string]float64{"m": 1})

	target := "/api/metrics/series?host=node-a&metric=m" +
		"&from=" + url.QueryEscape(from.Format(time.RFC3339)) +
		"&to=" + url.QueryEscape(to.Format(time.RFC3339))
	rec := h.get(t, target)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET series = %d: %s", rec.Code, rec.Body.String())
	}
	body := decodeSeries(t, rec)
	if body.From != from.Unix() || body.To != to.Unix() {
		t.Fatalf("window = [%d, %d), want [%d, %d)", body.From, body.To, from.Unix(), to.Unix())
	}
	if len(body.Buckets) != 1 {
		t.Fatalf("buckets = %+v", body.Buckets)
	}
}

func TestSeriesSubSecondStepIsNormalized(t *testing.T) {
	h := newAPIHarness(t)
	rec := h.get(t, "/api/metrics/series?host=node-a&metric=m&from=0&to=60&step=500ms")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET series = %d: %s", rec.Code, rec.Body.String())
	}
	if body := decodeSeries(t, rec); body.Step != 1 {
		t.Fatalf("step = %d, want 1 (whole seconds)", body.Step)
	}
}

func TestSeriesBucketsSortedAndAggregated(t *testing.T) {
	h := newAPIHarness(t)
	base := time.Unix(1_700_000_040, 0)
	for offset, value := range map[int]float64{0: 10, 30: 20, 60: 30, 90: 40} {
		mustRecord(t, h.store, "node-a", base.Add(time.Duration(offset)*time.Second), map[string]float64{"m": value})
	}

	rec := h.get(t, "/api/metrics/series?host=node-a&metric=m&from="+strconv.FormatInt(base.Unix(), 10)+"&to="+strconv.FormatInt(base.Add(2*time.Minute).Unix(), 10)+"&step=1m")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET series = %d: %s", rec.Code, rec.Body.String())
	}
	body := decodeSeries(t, rec)
	want := []Bucket{
		{TS: base.Unix(), Avg: 15, Min: 10, Max: 20, Count: 2},
		{TS: base.Unix() + 60, Avg: 35, Min: 30, Max: 40, Count: 2},
	}
	if !reflect.DeepEqual(body.Buckets, want) {
		t.Fatalf("buckets = %+v, want %+v", body.Buckets, want)
	}
}

func TestSeriesEmptyAndUnknown(t *testing.T) {
	h := newAPIHarness(t)
	for _, target := range []string{
		"/api/metrics/series?host=node-a&metric=m",
		"/api/metrics/series?host=node-a&metric=unknown",
	} {
		rec := h.get(t, target)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", target, rec.Code, rec.Body.String())
		}
		if !containsJSON(rec.Body.String(), `"buckets":[]`) {
			t.Fatalf("GET %s body has a null buckets list: %s", target, rec.Body.String())
		}
	}
}

func TestSeriesLimitIsClamped(t *testing.T) {
	h := newAPIHarness(t)
	base := time.Unix(1_700_000_040, 0)
	seedBuckets(t, h.store, "node-a", "m", base, MaxLimit+1)

	rec := h.get(t, "/api/metrics/series?host=node-a&metric=m&from="+strconv.FormatInt(base.Unix(), 10)+
		"&to="+strconv.FormatInt(base.Add(time.Duration(MaxLimit+1)*time.Minute).Unix(), 10)+"&step=1m&limit=99999")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET series = %d: %s", rec.Code, rec.Body.String())
	}
	if body := decodeSeries(t, rec); len(body.Buckets) != MaxLimit {
		t.Fatalf("buckets = %d, want the %d cap", len(body.Buckets), MaxLimit)
	}
}

func TestSummary(t *testing.T) {
	h := newAPIHarness(t)
	base := time.Unix(1_700_000_000, 0)
	mustRecord(t, h.store, "node-a", base, map[string]float64{"b": 1, "a": 10})
	mustRecord(t, h.store, "node-a", base.Add(time.Minute), map[string]float64{"a": 20})

	rec := h.get(t, "/api/metrics/summary?host=node-a")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET summary = %d: %s", rec.Code, rec.Body.String())
	}
	body := decodeSummary(t, rec)
	want := []SummaryEntry{
		{Metric: "a", Last: 20, TS: base.Add(time.Minute).Unix()},
		{Metric: "b", Last: 1, TS: base.Unix()},
	}
	if !body.Success || body.Host != "node-a" || !reflect.DeepEqual(body.Metrics, want) {
		t.Fatalf("summary = %+v, want %+v", body, want)
	}
}

func TestSummaryEmpty(t *testing.T) {
	h := newAPIHarness(t)
	rec := h.get(t, "/api/metrics/summary?host=node-a")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET summary = %d: %s", rec.Code, rec.Body.String())
	}
	if !containsJSON(rec.Body.String(), `"metrics":[]`) {
		t.Fatalf("empty summary has a null list: %s", rec.Body.String())
	}
}

func TestStoreErrorsAre500(t *testing.T) {
	h := newAPIHarness(t)
	if err := h.store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	for _, tc := range []struct {
		target string
		decode func(*testing.T, *httptest.ResponseRecorder) (bool, string)
	}{
		{"/api/metrics/series?host=node-a&metric=m", func(t *testing.T, rec *httptest.ResponseRecorder) (bool, string) {
			body := decodeSeries(t, rec)
			return body.Success, body.Error
		}},
		{"/api/metrics/summary?host=node-a", func(t *testing.T, rec *httptest.ResponseRecorder) (bool, string) {
			body := decodeSummary(t, rec)
			return body.Success, body.Error
		}},
	} {
		rec := h.get(t, tc.target)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("GET %s on a closed store = %d, want 500", tc.target, rec.Code)
		}
		success, message := tc.decode(t, rec)
		if success || message == "" {
			t.Fatalf("GET %s body = success %v error %q, want success=false with an error", tc.target, success, message)
		}
	}
}

func TestSeriesDeterministicJSON(t *testing.T) {
	h := newAPIHarness(t)
	base := time.Unix(1_700_000_040, 0)
	for i := 0; i < 5; i++ {
		mustRecord(t, h.store, "node-a", base.Add(time.Duration(i)*time.Minute), map[string]float64{"m": float64(i)})
	}

	target := "/api/metrics/series?host=node-a&metric=m&from=" + strconv.FormatInt(base.Unix(), 10) + "&to=" + strconv.FormatInt(base.Add(10*time.Minute).Unix(), 10) + "&step=1m"
	first := h.get(t, target).Body.String()
	second := h.get(t, target).Body.String()
	if first != second {
		t.Fatalf("responses differ between runs:\n%s\n%s", first, second)
	}
}

func TestSeriesCancelledContext(t *testing.T) {
	h := newAPIHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	req := httptest.NewRequest(http.MethodGet, "/api/metrics/series?host=node-a&metric=m", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("cancelled request = %d, want 500", rec.Code)
	}
	if body := decodeSeries(t, rec); body.Success || body.Error == "" {
		t.Fatalf("cancelled body = %+v", body)
	}
}

// containsJSON reports whether body contains the exact JSON fragment.
func containsJSON(body, fragment string) bool {
	return strings.Contains(body, fragment)
}
