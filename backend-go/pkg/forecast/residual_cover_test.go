package forecast

// This file pins the residual arms of pkg/forecast: the error and edge branches
// the per-type tests do not reach.
//
// Ceilings (no input reaches these; verified from the source):
//   - api.go:146-147: the `default:` arm around Linear's error in
//     handleForecast. Linear only ever returns nil or ErrInsufficientData
//     (forecast.go), and usablePoints drops non-finite values, so fitErr is
//     never a different error.
//   - api.go:269-270: the `step = 1` fallback in defaultStep. A span <= 0
//     returns at api.go:263-264 first, and for every positive span
//     math.Ceil(span.Seconds()) >= 1, so (seconds+defaultBuckets-1)/defaultBuckets
//     is at least 1 and `step < 1` can never hold.
//   - capacity.go:113-114: the same `default:` arm around Linear's error in
//     handleCapacity, guarded by the same nil-or-ErrInsufficientData contract.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/metrics"
	_ "modernc.org/sqlite"
)

func TestForecastSubSecondStepNormalizedToOneSecond(t *testing.T) {
	// api.go:209-212: the store works in whole seconds, so a positive
	// sub-second step is floored to 1s instead of reaching it as 0.
	h := newAPIHarness(t)
	h.record(t, time.Hour)

	rec := h.get(t, "/api/forecast?host=host-1&metric=zfs.tank_used_tb&step=500ms")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET step=500ms = %d, body %s", rec.Code, rec.Body.String())
	}
	body := decodeResponse(t, rec)
	if body.Step != 1 {
		t.Fatalf("step = %d, want the whole-second floor 1", body.Step)
	}
	if body.Buckets != 1 || body.Forecast.Samples != 1 {
		t.Fatalf("buckets = %d samples = %d, want 1/1", body.Buckets, body.Forecast.Samples)
	}
}

func TestForecastRejectsNegativeUnixTime(t *testing.T) {
	// api.go:249-251: a parsed unix timestamp below zero is rejected with a
	// message that names the value.
	h := newAPIHarness(t)
	rec := h.get(t, "/api/forecast?host=h&metric=m&from=-1")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("GET from=-1 = %d, want 400 (body %s)", rec.Code, rec.Body.String())
	}
	body := decodeResponse(t, rec)
	want := `invalid unix time "-1": must not be negative`
	if body.Success || body.Error != want {
		t.Fatalf("body = %+v, want error %q", body, want)
	}
}

func TestForecastRFC3339ToOnly(t *testing.T) {
	// api.go:254-255: an RFC3339 `to` wins over the clock and `from` defaults
	// to 24h before it.
	h := newAPIHarness(t)
	to := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)

	body := decodeResponse(t, h.get(t, "/api/forecast?host=h&metric=m&to=2026-12-20T00:00:00Z"))
	if body.To != to.Unix() {
		t.Fatalf("to = %d, want %d", body.To, to.Unix())
	}
	if body.From != to.Add(-24*time.Hour).Unix() {
		t.Fatalf("from = %d, want %d", body.From, to.Add(-24*time.Hour).Unix())
	}
}

func TestDefaultStepNonPositiveSpan(t *testing.T) {
	// api.go:263-264: a zero or negative span falls back to one second
	// instead of dividing by a non-positive bucket count. The positive case
	// pins the existing rounding: ceil(86400/500) = 173s.
	for _, span := range []time.Duration{0, -time.Second, -time.Hour} {
		if got := defaultStep(span); got != time.Second {
			t.Fatalf("defaultStep(%v) = %v, want %v", span, got, time.Second)
		}
	}
	if got := defaultStep(24 * time.Hour); got != 173*time.Second {
		t.Fatalf("defaultStep(24h) = %v, want 173s", got)
	}
}

func TestCapacitySummaryError(t *testing.T) {
	// capacity.go:79-83: a store that fails Summary is reported as 500, not a
	// partial pair list. Close is idempotent, so later use returns
	// database/sql's "database is closed".
	h := newAPIHarness(t)
	if err := h.store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	rec := h.get(t, "/api/forecast/capacity?host=host-1")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET on a closed store = %d, want 500 (body %s)", rec.Code, rec.Body.String())
	}
	body := decodeCapacity(t, rec)
	if body.Success || !strings.Contains(body.Error, "closed") {
		t.Fatalf("body = %+v, want success false naming the closed database", body)
	}
}

func TestCapacityQueryBucketsError(t *testing.T) {
	// capacity.go:88-98: Summary succeeds on the newest rows, then the
	// bucket query fails scanning a TEXT value into float64.
	path := filepath.Join(t.TempDir(), "metrics.sqlite")
	store, err := metrics.Open(path)
	if err != nil {
		t.Fatalf("metrics.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	now := time.Unix(1_700_000_000, 0).UTC()
	ctx := context.Background()

	// The newest sample of each metric is REAL, so Summary (newest per
	// metric) scans cleanly and produces one used/total pair.
	if err := store.Record(ctx, "host-1", now.Add(-30*time.Minute), map[string]float64{
		"memory.used_gib":  3,
		"memory.total_gib": 10,
	}); err != nil {
		t.Fatalf("Record: %v", err)
	}

	// One older used sample is TEXT. Summary's MAX(ts) join never returns it,
	// but QueryBuckets aggregates the whole window and MAX(value) picks the
	// TEXT value (SQLite orders text above numbers), which cannot scan.
	db, err := sql.Open("sqlite", "file:"+path+"?mode=rwc")
	if err != nil {
		t.Fatalf("seed open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`PRAGMA busy_timeout = 5000`); err != nil {
		t.Fatalf("busy_timeout: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO metric_samples (host_id, metric, ts, value) VALUES (?, ?, ?, ?)`,
		"host-1", "memory.used_gib", now.Add(-90*time.Minute).Unix(), "abc",
	); err != nil {
		t.Fatalf("seed TEXT sample: %v", err)
	}

	api, err := NewAPI(Options{Store: store, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	mux := http.NewServeMux()
	api.Register(mux)

	target := fmt.Sprintf("/api/forecast/capacity?host=host-1&from=%d&to=%d&step=1h",
		now.Add(-2*time.Hour).Unix(), now.Unix())
	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET = %d, want 500 (body %s)", rec.Code, rec.Body.String())
	}
	body := decodeCapacity(t, rec)
	if body.Success || !strings.Contains(body.Error, "abc") {
		t.Fatalf("body = %+v, want success false naming the TEXT value", body)
	}
}

func TestLinearDropsNonFiniteDuplicateAverage(t *testing.T) {
	// forecast.go:141-145: two samples sharing one timestamp whose sum
	// overflows to +Inf average to +Inf and are dropped, while the finite
	// point survives.
	points := []Point{
		{TS: 100, Value: math.MaxFloat64},
		{TS: 100, Value: math.MaxFloat64},
		{TS: 200, Value: 5},
	}
	fc, err := Linear(points, time.Hour, nil)
	if !errors.Is(err, ErrInsufficientData) {
		t.Fatalf("Linear() error = %v, want ErrInsufficientData", err)
	}
	if fc.Samples != 1 || fc.From != 200 || fc.To != 200 || fc.Current != 5 {
		t.Fatalf("forecast = %+v, want only the finite TS 200 point", fc)
	}
}

func TestClamp01(t *testing.T) {
	// forecast.go:158-165: both bounds clamp, the interior passes through.
	cases := []struct {
		in   float64
		want float64
	}{
		{-0.5, 0},
		{0, 0},
		{0.25, 0.25},
		{1, 1},
		{2, 1},
	}
	for _, tc := range cases {
		if got := clamp01(tc.in); got != tc.want {
			t.Fatalf("clamp01(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}
}
