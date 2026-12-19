package forecast

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"air-traffic-control/backend/pkg/metrics"
)

// maxCapacityPairs caps how many used/total pairs one request may return.
const maxCapacityPairs = 50

// capacityPair is one used metric paired with its total metric and the fit of
// the used series towards that total.
type capacityPair struct {
	Metric      string          `json:"metric"`
	TotalMetric string          `json:"totalMetric"`
	Used        float64         `json:"used"`
	Total       float64         `json:"total"`
	UsedPct     float64         `json:"usedPct"`
	Forecast    forecastPayload `json:"forecast"`
}

// capacityResponse is the GET /api/forecast/capacity payload. Field order is
// fixed so the same data always encodes to the same bytes.
type capacityResponse struct {
	Success    bool           `json:"success"`
	Host       string         `json:"host"`
	From       int64          `json:"from"`
	To         int64          `json:"to"`
	Step       int64          `json:"step"`
	Horizon    int64          `json:"horizon"`
	MinUsedPct float64        `json:"minUsedPct"`
	Count      int            `json:"count"`
	Pairs      []capacityPair `json:"pairs"`
}

// capacitySeed is a paired used/total metric before its forecast is computed.
type capacitySeed struct {
	metric      string
	totalMetric string
	used        float64
	total       float64
	usedPct     float64
}

func (a *API) handleCapacity(w http.ResponseWriter, r *http.Request) {
	if !requireGET(w, r) {
		return
	}
	q := r.URL.Query()

	host := strings.TrimSpace(q.Get("host"))
	if host == "" {
		writeError(w, http.StatusBadRequest, "host is required")
		return
	}

	window, err := a.parseWindowQuery(q)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	minUsedPct := 0.0
	if raw := strings.TrimSpace(q.Get("minUsedPct")); raw != "" {
		parsed, err := strconv.ParseFloat(raw, 64)
		if err != nil || !finite(parsed) || parsed < 0 || parsed > 100 {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid minUsedPct %q: want a finite number between 0 and 100", raw))
			return
		}
		minUsedPct = parsed
	}

	summary, err := a.store.Summary(r.Context(), host)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	seeds := capacitySeeds(summary, minUsedPct)
	pairs := make([]capacityPair, 0, len(seeds))
	for _, seed := range seeds {
		buckets, err := a.store.QueryBuckets(r.Context(), metrics.BucketQuery{
			HostID: host,
			Metric: seed.metric,
			From:   window.from,
			To:     window.to,
			Step:   window.step,
		})
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}

		points := make([]Point, len(buckets))
		for i, b := range buckets {
			points[i] = Point{TS: b.TS, Value: b.Avg}
		}

		threshold := seed.total
		fc, fitErr := Linear(points, window.horizon, &threshold)
		insufficient := false
		switch {
		case fitErr == nil:
		case errors.Is(fitErr, ErrInsufficientData):
			insufficient = true
		default:
			writeError(w, http.StatusInternalServerError, fitErr.Error())
			return
		}

		pairs = append(pairs, capacityPair{
			Metric:      seed.metric,
			TotalMetric: seed.totalMetric,
			Used:        seed.used,
			Total:       seed.total,
			UsedPct:     seed.usedPct,
			Forecast:    forecastPayload{Forecast: fc, InsufficientData: insufficient},
		})
	}

	writeJSON(w, http.StatusOK, capacityResponse{
		Success:    true,
		Host:       host,
		From:       window.from.Unix(),
		To:         window.to.Unix(),
		Step:       window.stepSeconds,
		Horizon:    int64(window.horizon.Seconds()),
		MinUsedPct: minUsedPct,
		Count:      len(pairs),
		Pairs:      pairs,
	})
}

// capacitySeeds pairs every used metric in summary with its total metric,
// drops pairs below minUsedPct, sorts by used metric name and caps the result.
// A used metric without a matching finite positive total is ignored.
func capacitySeeds(summary []metrics.SummaryEntry, minUsedPct float64) []capacitySeed {
	values := make(map[string]float64, len(summary))
	for _, entry := range summary {
		values[entry.Metric] = entry.Last
	}

	seeds := make([]capacitySeed, 0, len(summary))
	for _, entry := range summary {
		totalMetric, ok := totalMetricName(entry.Metric)
		if !ok || !finite(entry.Last) {
			continue
		}
		total, ok := values[totalMetric]
		if !ok || !finite(total) || total <= 0 {
			continue
		}
		usedPct := entry.Last / total * 100
		if usedPct < minUsedPct {
			continue
		}
		seeds = append(seeds, capacitySeed{
			metric:      entry.Metric,
			totalMetric: totalMetric,
			used:        entry.Last,
			total:       total,
			usedPct:     usedPct,
		})
	}

	sort.Slice(seeds, func(i, j int) bool { return seeds[i].metric < seeds[j].metric })
	if len(seeds) > maxCapacityPairs {
		seeds = seeds[:maxCapacityPairs]
	}
	return seeds
}

// totalMetricName turns a used metric name into its total metric name by
// replacing the first whole "used" component, keeping the original separators:
// memory.used_gib -> memory.total_gib, zfs.tank_used_tb -> zfs.tank_total_tb.
// It reports false when the name has no whole "used" component.
func totalMetricName(used string) (string, bool) {
	tokens, separators := splitMetricName(used)
	for i, token := range tokens {
		if token != "used" {
			continue
		}
		tokens[i] = "total"
		return joinMetricName(tokens, separators), true
	}
	return "", false
}

// splitMetricName splits name on '.' and '_' and returns the components with
// the separator that followed each of them (one fewer separator than tokens).
func splitMetricName(name string) ([]string, []byte) {
	var tokens []string
	var separators []byte
	start := 0
	for i := 0; i < len(name); i++ {
		if name[i] != '.' && name[i] != '_' {
			continue
		}
		tokens = append(tokens, name[start:i])
		separators = append(separators, name[i])
		start = i + 1
	}
	return append(tokens, name[start:]), separators
}

// joinMetricName is the inverse of splitMetricName.
func joinMetricName(tokens []string, separators []byte) string {
	var b strings.Builder
	for i, token := range tokens {
		if i > 0 {
			b.WriteByte(separators[i-1])
		}
		b.WriteString(token)
	}
	return b.String()
}
