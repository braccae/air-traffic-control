package forecast

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/metrics"
)

type capacityPairBody struct {
	Metric      string       `json:"metric"`
	TotalMetric string       `json:"totalMetric"`
	Used        float64      `json:"used"`
	Total       float64      `json:"total"`
	UsedPct     float64      `json:"usedPct"`
	Forecast    forecastBody `json:"forecast"`
}

type capacityBody struct {
	Success    bool               `json:"success"`
	Host       string             `json:"host"`
	From       int64              `json:"from"`
	To         int64              `json:"to"`
	Step       int64              `json:"step"`
	Horizon    int64              `json:"horizon"`
	MinUsedPct float64            `json:"minUsedPct"`
	Count      int                `json:"count"`
	Pairs      []capacityPairBody `json:"pairs"`
	Error      string             `json:"error"`
}

func (h *apiHarness) recordSamples(t *testing.T, offset time.Duration, samples map[string]float64) {
	t.Helper()
	if err := h.store.Record(context.Background(), "host-1", h.now.Add(-offset), samples); err != nil {
		t.Fatalf("Record: %v", err)
	}
}

func decodeCapacity(t *testing.T, rec *httptest.ResponseRecorder) capacityBody {
	t.Helper()
	var body capacityBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode capacity response %q: %v", rec.Body.String(), err)
	}
	return body
}

func TestCapacityPairsUsedWithTotals(t *testing.T) {
	h := newAPIHarness(t)
	for i, offset := range []time.Duration{3 * time.Hour, 2 * time.Hour, time.Hour} {
		h.recordSamples(t, offset, map[string]float64{
			"memory.used_gib":   float64(i + 1),
			"memory.total_gib":  10,
			"zfs.tank_used_tb":  float64(i+1) * 0.5,
			"zfs.tank_total_tb": 4,
		})
	}

	rec := h.get(t, "/api/forecast/capacity?host=host-1&step=1h")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d, body %s", rec.Code, rec.Body.String())
	}
	body := decodeCapacity(t, rec)
	if !body.Success || body.Host != "host-1" {
		t.Fatalf("body = %+v", body)
	}
	if body.From != h.now.Add(-24*time.Hour).Unix() || body.To != h.now.Unix() {
		t.Fatalf("window = [%d,%d], want default last 24h", body.From, body.To)
	}
	if body.Step != 3600 || body.Horizon != int64((24*time.Hour).Seconds()) {
		t.Fatalf("step = %d horizon = %d, want 3600/86400", body.Step, body.Horizon)
	}
	if body.MinUsedPct != 0 {
		t.Fatalf("minUsedPct = %v, want 0", body.MinUsedPct)
	}
	if body.Count != 2 || len(body.Pairs) != 2 {
		t.Fatalf("count = %d pairs = %d, want 2", body.Count, len(body.Pairs))
	}

	memory := body.Pairs[0]
	if memory.Metric != "memory.used_gib" || memory.TotalMetric != "memory.total_gib" {
		t.Fatalf("first pair = %+v, want memory used/total", memory)
	}
	if memory.Used != 3 || memory.Total != 10 || memory.UsedPct != 30 {
		t.Fatalf("memory = %+v, want used 3 total 10 pct 30", memory)
	}
	if memory.Forecast.SlopePerHour <= 0 || memory.Forecast.ETA == nil {
		t.Fatalf("memory forecast = %+v, want positive slope and an ETA", memory.Forecast)
	}
	if memory.Forecast.Projected <= memory.Forecast.Current {
		t.Fatalf("memory projected = %v, want above current %v", memory.Forecast.Projected, memory.Forecast.Current)
	}

	zfs := body.Pairs[1]
	if zfs.Metric != "zfs.tank_used_tb" || zfs.TotalMetric != "zfs.tank_total_tb" {
		t.Fatalf("second pair = %+v, want zfs used/total", zfs)
	}
	if zfs.Used != 1.5 || zfs.Total != 4 || zfs.UsedPct != 37.5 {
		t.Fatalf("zfs = %+v, want used 1.5 total 4 pct 37.5", zfs)
	}
	if zfs.Forecast.SlopePerHour <= 0 || zfs.Forecast.ETA == nil {
		t.Fatalf("zfs forecast = %+v, want positive slope and an ETA", zfs.Forecast)
	}
}

func TestCapacityIgnoresUnpairedAndZeroTotals(t *testing.T) {
	h := newAPIHarness(t)
	h.recordSamples(t, time.Hour, map[string]float64{
		"disk.used_gib":     5, // no disk.total_gib
		"memory.used_gib":   3,
		"memory.total_gib":  0, // a zero total is not a capacity
		"zfs.tank_used_tb":  1,
		"zfs.tank_total_tb": 2,
	})

	body := decodeCapacity(t, h.get(t, "/api/forecast/capacity?host=host-1"))
	if body.Count != 1 || len(body.Pairs) != 1 {
		t.Fatalf("count = %d pairs = %d, want 1", body.Count, len(body.Pairs))
	}
	if body.Pairs[0].Metric != "zfs.tank_used_tb" {
		t.Fatalf("pair = %+v, want only zfs.tank_used_tb", body.Pairs[0])
	}
}

func TestCapacityEmptyPairsIsArray(t *testing.T) {
	h := newAPIHarness(t)
	rec := h.get(t, "/api/forecast/capacity?host=host-1")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d, body %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"pairs":[]`) {
		t.Fatalf("body %s, want an empty pairs array (not null)", rec.Body.String())
	}
	body := decodeCapacity(t, rec)
	if body.Count != 0 || len(body.Pairs) != 0 {
		t.Fatalf("body = %+v, want no pairs", body)
	}
}

func TestCapacityMinUsedPctFilters(t *testing.T) {
	h := newAPIHarness(t)
	h.recordSamples(t, time.Hour, map[string]float64{
		"memory.used_gib":   2, // 20%
		"memory.total_gib":  10,
		"zfs.tank_used_tb":  5, // 50%
		"zfs.tank_total_tb": 10,
	})

	all := decodeCapacity(t, h.get(t, "/api/forecast/capacity?host=host-1"))
	if all.Count != 2 {
		t.Fatalf("default count = %d, want 2", all.Count)
	}

	body := decodeCapacity(t, h.get(t, "/api/forecast/capacity?host=host-1&minUsedPct=30"))
	if body.MinUsedPct != 30 {
		t.Fatalf("minUsedPct = %v, want 30 echoed", body.MinUsedPct)
	}
	if body.Count != 1 || len(body.Pairs) != 1 || body.Pairs[0].Metric != "zfs.tank_used_tb" {
		t.Fatalf("body = %+v, want only the 50%% pair", body)
	}
}

func TestCapacityInsufficientDataKeepsPair(t *testing.T) {
	h := newAPIHarness(t)
	h.recordSamples(t, time.Hour, map[string]float64{
		"memory.used_gib":  1,
		"memory.total_gib": 10,
	})

	body := decodeCapacity(t, h.get(t, "/api/forecast/capacity?host=host-1"))
	if body.Count != 1 || len(body.Pairs) != 1 {
		t.Fatalf("body = %+v, want the pair kept", body)
	}
	fc := body.Pairs[0].Forecast
	if !fc.InsufficientData {
		t.Fatalf("forecast = %+v, want insufficientData", fc)
	}
	if fc.Samples != 1 || fc.SlopePerHour != 0 || fc.RSquared != 0 {
		t.Fatalf("forecast = %+v, want the honest counts and zero fit fields", fc)
	}
	if fc.Projected != fc.Current || fc.ETA != nil {
		t.Fatalf("forecast = %+v, want projected=current and eta=null", fc)
	}
}

func TestCapacityInvalidParams(t *testing.T) {
	h := newAPIHarness(t)
	cases := []struct {
		target string
		want   string
	}{
		{"/api/forecast/capacity", "host is required"},
		{"/api/forecast/capacity?host=h&from=abc", ""},
		{"/api/forecast/capacity?host=h&to=abc", ""},
		{"/api/forecast/capacity?host=h&from=2000&to=1000", "to must be after from"},
		{"/api/forecast/capacity?host=h&step=0s", ""},
		{"/api/forecast/capacity?host=h&horizon=abc", ""},
		{"/api/forecast/capacity?host=h&minUsedPct=abc", ""},
		{"/api/forecast/capacity?host=h&minUsedPct=-1", ""},
		{"/api/forecast/capacity?host=h&minUsedPct=101", ""},
		{"/api/forecast/capacity?host=h&minUsedPct=NaN", ""},
		{"/api/forecast/capacity?host=h&minUsedPct=Inf", ""},
	}
	for _, tc := range cases {
		rec := h.get(t, tc.target)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET %s = %d, want 400 (body %s)", tc.target, rec.Code, rec.Body.String())
		}
		body := decodeCapacity(t, rec)
		if body.Success || body.Error == "" {
			t.Fatalf("GET %s body = %+v, want success false with an error", tc.target, body)
		}
		if tc.want != "" && body.Error != tc.want {
			t.Fatalf("GET %s error = %q, want %q", tc.target, body.Error, tc.want)
		}
	}
}

func TestCapacityMethodNotAllowed(t *testing.T) {
	h := newAPIHarness(t)
	req := httptest.NewRequest(http.MethodPost, "/api/forecast/capacity?host=h", nil)
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
	}
	if allow := rec.Header().Get("Allow"); allow != http.MethodGet {
		t.Fatalf("Allow = %q, want GET", allow)
	}
	body := decodeCapacity(t, rec)
	if body.Success || body.Error == "" {
		t.Fatalf("body = %+v, want success false with an error", body)
	}
}

func TestTotalMetricName(t *testing.T) {
	cases := []struct {
		name string
		want string
		ok   bool
	}{
		{"memory.used_gib", "memory.total_gib", true},
		{"zfs.tank_used_tb", "zfs.tank_total_tb", true},
		{"used", "total", true},
		{"a_b.used_c", "a_b.total_c", true},
		{"disk.used.used", "disk.total.used", true}, // only the first used component
		{"unused.thing", "", false},                 // unused is not a used component
		{"disk.free_gib", "", false},
		{"", "", false},
	}
	for _, tc := range cases {
		got, ok := totalMetricName(tc.name)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("totalMetricName(%q) = %q, %v; want %q, %v", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}

func TestCapacitySeedsTokenizedNames(t *testing.T) {
	summary := []metrics.SummaryEntry{
		{Metric: "unused.thing", Last: 1},
		{Metric: "disk.used_gib", Last: 5},
		{Metric: "disk.total_gib", Last: 0},
		{Metric: "memory.used_gib", Last: 2},
		{Metric: "memory.total_gib", Last: 8},
	}

	seeds := capacitySeeds(summary, 0)
	if len(seeds) != 1 {
		t.Fatalf("seeds = %+v, want only memory.used_gib", seeds)
	}
	if seeds[0].metric != "memory.used_gib" || seeds[0].totalMetric != "memory.total_gib" {
		t.Fatalf("seed = %+v, want memory used/total", seeds[0])
	}
	if seeds[0].usedPct != 25 {
		t.Fatalf("usedPct = %v, want 25", seeds[0].usedPct)
	}
}

func TestCapacitySeedsSortsAndCaps(t *testing.T) {
	summary := make([]metrics.SummaryEntry, 0, 120)
	for i := 0; i < 60; i++ {
		base := fmt.Sprintf("m%02d", i)
		summary = append(summary,
			metrics.SummaryEntry{Metric: base + ".used", Last: float64(i)},
			metrics.SummaryEntry{Metric: base + ".total", Last: 100},
		)
	}

	seeds := capacitySeeds(summary, 0)
	if len(seeds) != maxCapacityPairs {
		t.Fatalf("seeds = %d, want the %d cap", len(seeds), maxCapacityPairs)
	}
	for i := 1; i < len(seeds); i++ {
		if seeds[i-1].metric >= seeds[i].metric {
			t.Fatalf("seeds not sorted at %d: %q >= %q", i, seeds[i-1].metric, seeds[i].metric)
		}
	}
	if seeds[0].metric != "m00.used" {
		t.Fatalf("first seed = %q, want m00.used", seeds[0].metric)
	}
}
