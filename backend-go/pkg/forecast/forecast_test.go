package forecast

import (
	"errors"
	"math"
	"reflect"
	"testing"
	"time"
)

func TestLinearInsufficientData(t *testing.T) {
	cases := []struct {
		name   string
		points []Point
	}{
		{"nil", nil},
		{"empty", []Point{}},
		{"single", []Point{{TS: 100, Value: 7}}},
		{"all invalid", []Point{{TS: 0, Value: 1}, {TS: -5, Value: 2}, {TS: 100, Value: math.NaN()}}},
		{"duplicates collapse to one", []Point{{TS: 100, Value: 1}, {TS: 100, Value: 3}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc, err := Linear(tc.points, time.Hour, nil)
			if !errors.Is(err, ErrInsufficientData) {
				t.Fatalf("Linear() error = %v, want ErrInsufficientData", err)
			}
			if fc.SlopePerHour != 0 || fc.RSquared != 0 || fc.ETA != nil {
				t.Fatalf("insufficient forecast has fit fields set: %+v", fc)
			}
			if fc.Projected != fc.Current {
				t.Fatalf("insufficient forecast projected = %v, want current %v", fc.Projected, fc.Current)
			}
		})
	}
}

func TestLinearSinglePointCarriesCounts(t *testing.T) {
	fc, err := Linear([]Point{{TS: 500, Value: 12.5}}, time.Hour, nil)
	if !errors.Is(err, ErrInsufficientData) {
		t.Fatalf("error = %v, want ErrInsufficientData", err)
	}
	if fc.Samples != 1 || fc.From != 500 || fc.To != 500 || fc.Current != 12.5 || fc.Projected != 12.5 {
		t.Fatalf("single-point forecast = %+v", fc)
	}
}

func TestLinearFiltersInvalidPoints(t *testing.T) {
	points := []Point{
		{TS: 0, Value: 1},
		{TS: -10, Value: 2},
		{TS: 100, Value: math.NaN()},
		{TS: 200, Value: math.Inf(1)},
		{TS: 300, Value: math.Inf(-1)},
		{TS: 1000, Value: 10},
		{TS: 2000, Value: 20},
	}
	fc, err := Linear(points, time.Hour, nil)
	if err != nil {
		t.Fatalf("Linear: %v", err)
	}
	if fc.Samples != 2 || fc.From != 1000 || fc.To != 2000 || fc.Current != 20 {
		t.Fatalf("forecast = %+v, want 2 samples from 1000 to 2000", fc)
	}
}

func TestLinearAveragesDuplicateTimestamps(t *testing.T) {
	points := []Point{{TS: 100, Value: 10}, {TS: 100, Value: 20}, {TS: 200, Value: 40}}
	fc, err := Linear(points, time.Hour, nil)
	if err != nil {
		t.Fatalf("Linear: %v", err)
	}
	if fc.Samples != 2 || fc.From != 100 || fc.To != 200 || fc.Current != 40 {
		t.Fatalf("forecast = %+v", fc)
	}
	// (40 - 15) over 100s = 0.25/s = 900/h.
	if !closeTo(fc.SlopePerHour, 900, 1e-9) {
		t.Fatalf("slope = %v, want 900", fc.SlopePerHour)
	}
	if !closeTo(fc.RSquared, 1, 1e-9) {
		t.Fatalf("rSquared = %v, want 1", fc.RSquared)
	}
}

func TestLinearPerfectLine(t *testing.T) {
	points := []Point{{TS: 1000, Value: 10}, {TS: 4600, Value: 15}, {TS: 8200, Value: 20}}
	threshold := 30.0
	fc, err := Linear(points, 24*time.Hour, &threshold)
	if err != nil {
		t.Fatalf("Linear: %v", err)
	}
	if fc.Samples != 3 || fc.From != 1000 || fc.To != 8200 || fc.Current != 20 {
		t.Fatalf("forecast = %+v", fc)
	}
	if !closeTo(fc.SlopePerHour, 5, 1e-9) {
		t.Fatalf("slope = %v, want 5", fc.SlopePerHour)
	}
	if !closeTo(fc.RSquared, 1, 1e-9) {
		t.Fatalf("rSquared = %v, want 1", fc.RSquared)
	}
	if !closeTo(fc.Projected, 140, 1e-9) { // 20 + 5*24
		t.Fatalf("projected = %v, want 140", fc.Projected)
	}
	if fc.ETA == nil || *fc.ETA != 15400 { // 8200 + ceil((30-20)/ (5/3600))
		t.Fatalf("eta = %v, want 15400", fc.ETA)
	}
}

func TestLinearFlatLine(t *testing.T) {
	points := []Point{{TS: 100, Value: 5}, {TS: 200, Value: 5}, {TS: 300, Value: 5}}
	threshold := 10.0
	fc, err := Linear(points, 24*time.Hour, &threshold)
	if err != nil {
		t.Fatalf("Linear: %v", err)
	}
	if fc.SlopePerHour != 0 {
		t.Fatalf("slope = %v, want 0", fc.SlopePerHour)
	}
	if fc.RSquared != 0 {
		t.Fatalf("rSquared = %v, want 0 for zero y variance", fc.RSquared)
	}
	if fc.Projected != 5 {
		t.Fatalf("projected = %v, want 5", fc.Projected)
	}
	if fc.ETA != nil {
		t.Fatalf("eta = %v, want nil for a flat line", *fc.ETA)
	}
}

func TestLinearShrinkingSeriesHasNoETA(t *testing.T) {
	points := []Point{{TS: 100, Value: 30}, {TS: 200, Value: 20}, {TS: 300, Value: 10}}
	threshold := 5.0
	fc, err := Linear(points, time.Hour, &threshold)
	if err != nil {
		t.Fatalf("Linear: %v", err)
	}
	if fc.SlopePerHour >= 0 {
		t.Fatalf("slope = %v, want negative", fc.SlopePerHour)
	}
	if fc.ETA != nil {
		t.Fatalf("eta = %v, want nil for a shrinking series", *fc.ETA)
	}
}

func TestLinearThresholdAlreadyReached(t *testing.T) {
	points := []Point{{TS: 100, Value: 10}, {TS: 200, Value: 30}}
	threshold := 25.0
	fc, err := Linear(points, time.Hour, &threshold)
	if err != nil {
		t.Fatalf("Linear: %v", err)
	}
	if fc.ETA != nil {
		t.Fatalf("eta = %v, want nil when current is already past the threshold", *fc.ETA)
	}
}

func TestLinearNonFiniteThresholdIsIgnored(t *testing.T) {
	points := []Point{{TS: 100, Value: 10}, {TS: 200, Value: 20}}
	for _, threshold := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		fc, err := Linear(points, time.Hour, &threshold)
		if err != nil {
			t.Fatalf("Linear: %v", err)
		}
		if fc.ETA != nil {
			t.Fatalf("eta = %v for threshold %v, want nil", *fc.ETA, threshold)
		}
	}
}

func TestLinearHorizonDefaultsTo24h(t *testing.T) {
	points := []Point{{TS: 100, Value: 1}, {TS: 3700, Value: 2}}
	want, err := Linear(points, 24*time.Hour, nil)
	if err != nil {
		t.Fatalf("Linear: %v", err)
	}
	for _, horizon := range []time.Duration{0, -time.Hour} {
		got, err := Linear(points, horizon, nil)
		if err != nil {
			t.Fatalf("Linear(%v): %v", horizon, err)
		}
		if got.Projected != want.Projected {
			t.Fatalf("horizon %v projected = %v, want %v", horizon, got.Projected, want.Projected)
		}
	}
}

func TestLinearDoesNotMutateInput(t *testing.T) {
	points := []Point{{TS: 300, Value: 3}, {TS: 100, Value: 1}, {TS: 200, Value: 2}}
	before := append([]Point(nil), points...)
	if _, err := Linear(points, time.Hour, nil); err != nil {
		t.Fatalf("Linear: %v", err)
	}
	if !reflect.DeepEqual(points, before) {
		t.Fatalf("Linear mutated input: %v, want %v", points, before)
	}
}

func TestLinearIsDeterministic(t *testing.T) {
	points := []Point{{TS: 100, Value: 1}, {TS: 200, Value: 4}, {TS: 350, Value: 2}, {TS: 400, Value: 8}}
	threshold := 12.0
	first, err := Linear(points, 12*time.Hour, &threshold)
	if err != nil {
		t.Fatalf("Linear: %v", err)
	}
	second, err := Linear(points, 12*time.Hour, &threshold)
	if err != nil {
		t.Fatalf("Linear: %v", err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("Linear is not deterministic: %+v != %+v", first, second)
	}
}

func TestLinearRSquaredStaysInRange(t *testing.T) {
	points := []Point{{TS: 100, Value: 1}, {TS: 200, Value: 10}, {TS: 300, Value: 2}, {TS: 400, Value: 8}, {TS: 500, Value: 3}}
	fc, err := Linear(points, time.Hour, nil)
	if err != nil {
		t.Fatalf("Linear: %v", err)
	}
	if fc.RSquared < 0 || fc.RSquared > 1 {
		t.Fatalf("rSquared = %v, want within [0,1]", fc.RSquared)
	}
}

func closeTo(got, want, tolerance float64) bool {
	return math.Abs(got-want) <= tolerance
}
