// Package forecast fits a straight line through a metric history and turns the
// fit into a simple capacity projection: the current value, the growth rate per
// hour, the fit quality and - when a threshold is given - an estimate of when
// that threshold will be reached.
//
// The core is pure math: no I/O, no globals and no host access. api.go serves it
// read-only over the metrics history that backend-go/pkg/metrics already stores.
package forecast

import (
	"errors"
	"math"
	"sort"
	"time"
)

// ErrInsufficientData is returned when fewer than two usable points are
// available for a fit. The returned Forecast still carries the honest counts
// and current value so a caller can report what was seen.
var ErrInsufficientData = errors.New("forecast: insufficient data")

// Point is one aggregated sample: TS is the bucket start in Unix seconds.
type Point struct {
	TS    int64
	Value float64
}

// Forecast is the result of a least-squares fit over a series.
type Forecast struct {
	Samples      int     `json:"samples"`
	From         int64   `json:"from"`         // first sample ts
	To           int64   `json:"to"`           // last sample ts
	Current      float64 `json:"current"`      // last sample value
	SlopePerHour float64 `json:"slopePerHour"` // least-squares slope
	RSquared     float64 `json:"rSquared"`     // 0..1, 0 when undefined
	Projected    float64 `json:"projected"`    // value at To+horizon
	ETA          *int64  `json:"eta"`          // Unix seconds to threshold, nil when unknown
}

// Linear fits points (sorted by TS internally), projects horizon seconds past
// the last sample and estimates when threshold is reached.
//
// Non-finite values and non-positive timestamps are dropped, and several
// samples sharing one timestamp are averaged into one point. A horizon of zero
// or less means 24 hours. The caller's slice is never modified.
func Linear(points []Point, horizon time.Duration, threshold *float64) (Forecast, error) {
	if horizon <= 0 {
		horizon = 24 * time.Hour
	}

	usable := usablePoints(points)
	fc := Forecast{Samples: len(usable)}
	if len(usable) == 0 {
		return fc, ErrInsufficientData
	}

	last := usable[len(usable)-1]
	fc.From = usable[0].TS
	fc.To = last.TS
	fc.Current = last.Value
	fc.Projected = last.Value
	if len(usable) < 2 {
		return fc, ErrInsufficientData
	}

	// Work with x relative to the first timestamp: Unix seconds are ~1.7e9,
	// and squaring them in float64 would lose precision to cancellation.
	origin := float64(fc.From)
	n := float64(len(usable))
	var meanX, meanY float64
	for _, p := range usable {
		meanX += float64(p.TS) - origin
		meanY += p.Value
	}
	meanX /= n
	meanY /= n

	var sxx, sxy, syy float64
	for _, p := range usable {
		dx := float64(p.TS) - origin - meanX
		dy := p.Value - meanY
		sxx += dx * dx
		sxy += dx * dy
		syy += dy * dy
	}

	// A flat line (no y variance) or a single distinct timestamp (no x
	// variance) has no meaningful slope: report 0 for both slope and R².
	if sxx == 0 || syy == 0 {
		return fc, nil
	}

	slopePerSecond := sxy / sxx
	fc.SlopePerHour = slopePerSecond * 3600

	var ssres float64
	for _, p := range usable {
		dx := float64(p.TS) - origin - meanX
		predicted := meanY + slopePerSecond*dx
		residual := p.Value - predicted
		ssres += residual * residual
	}
	fc.RSquared = clamp01(1 - ssres/syy)

	fc.Projected = fc.Current + fc.SlopePerHour*horizon.Hours()

	if threshold != nil && finite(*threshold) && slopePerSecond > 0 && fc.Current < *threshold {
		seconds := math.Ceil((*threshold - fc.Current) / slopePerSecond)
		// Only a ETA that is representable and strictly in the future is
		// useful; never report a negative or past timestamp.
		if seconds < float64(math.MaxInt64-fc.To) {
			eta := fc.To + int64(seconds)
			if eta > fc.To {
				fc.ETA = &eta
			}
		}
	}

	return fc, nil
}

// usablePoints copies points, drops non-finite values and non-positive
// timestamps, averages duplicates of one timestamp and sorts by timestamp.
func usablePoints(points []Point) []Point {
	type aggregate struct {
		sum   float64
		count int
	}
	byTS := make(map[int64]aggregate, len(points))
	for _, p := range points {
		if p.TS <= 0 || !finite(p.Value) {
			continue
		}
		agg := byTS[p.TS]
		agg.sum += p.Value
		agg.count++
		byTS[p.TS] = agg
	}

	out := make([]Point, 0, len(byTS))
	for ts, agg := range byTS {
		value := agg.sum / float64(agg.count)
		if !finite(value) {
			continue
		}
		out = append(out, Point{TS: ts, Value: value})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TS < out[j].TS })
	return out
}

// finite reports whether v is a usable number (not NaN and not ±Inf).
func finite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

// clamp01 limits v to [0, 1].
func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}
