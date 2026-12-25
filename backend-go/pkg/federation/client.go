package federation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

const DefaultTimeout, MaxResponseBytes, MaxConcurrency, StatusOnline, StatusDegraded, StatusOffline = 5 * time.Second, 2 << 20, 4, "online", "degraded", "offline"

type PeerStatus struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	BaseURL         string   `json:"baseURL"`
	Tags            []string `json:"tags"`
	Status          string   `json:"status"`
	NodeCount       int      `json:"nodeCount"`
	OnlineNodeCount int      `json:"onlineNodeCount"`
	OpenAlertCount  int      `json:"openAlertCount"`
	LatencyMs       int64    `json:"latencyMs"`
	Error           string   `json:"error,omitempty"`
}
type OverviewSummary struct {
	TotalPeers    int `json:"totalPeers"`
	OnlinePeers   int `json:"onlinePeers"`
	DegradedPeers int `json:"degradedPeers"`
	OfflinePeers  int `json:"offlinePeers"`
	TotalNodes    int `json:"totalNodes"`
	OnlineNodes   int `json:"onlineNodes"`
	OpenAlerts    int `json:"openAlerts"`
}
type Overview struct {
	CheckedAt time.Time       `json:"checkedAt"`
	Summary   OverviewSummary `json:"summary"`
	Peers     []PeerStatus    `json:"peers"`
}
type ClientOptions struct {
	HTTPClient *http.Client
	Timeout    time.Duration
}
type Client struct {
	store      *Store
	httpClient *http.Client
}

func NewClient(store *Store, opts ClientOptions) *Client {
	if opts.Timeout <= 0 {
		opts.Timeout = DefaultTimeout
	}
	hc := http.Client{}
	if opts.HTTPClient != nil {
		hc = *opts.HTTPClient
	}
	hc.Timeout = opts.Timeout
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{store: store, httpClient: &hc}
}
func (c *Client) Overview(ctx context.Context) (Overview, error) {
	if c == nil || c.store == nil {
		return Overview{}, errors.New("federation: store unavailable")
	}
	peers, err := c.store.ListEnabledCredentials(ctx)
	if err != nil {
		return Overview{}, err
	}
	results, sem := make([]PeerStatus, len(peers)), make(chan struct{}, MaxConcurrency)
	var wg sync.WaitGroup
	for i, peer := range peers {
		wg.Add(1)
		go func(idx int, p PeerCredentials) {
			sem <- struct{}{}
			defer func() { <-sem; wg.Done() }()
			results[idx] = c.queryPeer(ctx, p)
		}(i, peer)
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return Overview{}, err
	}
	sort.Slice(results, func(i, j int) bool {
		return results[i].Name < results[j].Name || (results[i].Name == results[j].Name && results[i].ID < results[j].ID)
	})
	sum := OverviewSummary{TotalPeers: len(results)}
	counts := map[string]*int{StatusOnline: &sum.OnlinePeers, StatusDegraded: &sum.DegradedPeers, StatusOffline: &sum.OfflinePeers}
	for _, p := range results {
		*counts[p.Status]++
		sum.TotalNodes += p.NodeCount
		sum.OnlineNodes += p.OnlineNodeCount
		sum.OpenAlerts += p.OpenAlertCount
	}
	return Overview{CheckedAt: time.Now().UTC(), Summary: sum, Peers: results}, nil
}
func (c *Client) queryPeer(ctx context.Context, peer PeerCredentials) PeerStatus {
	start := time.Now()
	pCtx, cancel := context.WithTimeout(ctx, c.httpClient.Timeout)
	defer cancel()
	ps := PeerStatus{ID: peer.ID, Name: peer.Name, BaseURL: peer.BaseURL, Tags: peer.Tags, Status: StatusOffline}
	if _, err := c.fetchJSON(pCtx, peer, "/api/health"); err != nil {
		ps.LatencyMs, ps.Error = time.Since(start).Milliseconds(), "health: "+err.Error()
		return ps
	}
	var errs []string
	step := func(name, path string, parse func([]byte) error) {
		b, e := c.fetchJSON(pCtx, peer, path)
		if e == nil {
			e = parse(b)
		}
		if e != nil {
			errs = append(errs, name+": "+e.Error())
		}
	}
	step("nodes", "/api/nodes", func(b []byte) (e error) { ps.NodeCount, ps.OnlineNodeCount, e = parseNodes(b); return })
	step("alerts", "/api/alerts", func(b []byte) (e error) { ps.OpenAlertCount, e = parseAlerts(b); return })
	ps.LatencyMs, ps.Status = time.Since(start).Milliseconds(), StatusOnline
	if len(errs) > 0 {
		ps.Status, ps.Error = StatusDegraded, strings.Join(errs, "; ")
	}
	return ps
}
func (c *Client) fetchJSON(ctx context.Context, peer PeerCredentials, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, peer.BaseURL+path, nil)
	if err != nil {
		return nil, sanitizeURLError("build request", err)
	}
	req.Header.Set("Accept", "application/json")
	if peer.AuthToken != "" {
		req.Header.Set("Authorization", "Bearer "+peer.AuthToken)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, sanitizeURLError("request failed", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode <= 399 {
		return nil, fmt.Errorf("redirect refused (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes+1))
	if err != nil {
		return nil, sanitizeURLError("read response", err)
	}
	if len(body) > MaxResponseBytes {
		return nil, errors.New("response exceeded 2 MiB limit")
	}
	return body, nil
}
func parseNodes(raw []byte) (int, int, error) {
	var nodes []struct{ Status string }
	if json.Unmarshal(raw, &nodes) != nil || nodes == nil {
		return 0, 0, errors.New("invalid JSON response")
	}
	online := 0
	for _, n := range nodes {
		if strings.EqualFold(strings.TrimSpace(n.Status), "online") {
			online++
		}
	}
	return len(nodes), online, nil
}
func parseAlerts(raw []byte) (int, error) {
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) == nil && list != nil {
		return len(list), nil
	}
	var p struct {
		Alerts *[]json.RawMessage
		Totals *struct{ Critical, Warning int }
	}
	if json.Unmarshal(raw, &p) != nil || (p.Alerts == nil && p.Totals == nil) {
		return 0, errors.New("invalid JSON response")
	}
	if p.Alerts != nil {
		return len(*p.Alerts), nil
	}
	return p.Totals.Critical + p.Totals.Warning, nil
}
func sanitizeURLError(prefix string, err error) error {
	for u := (*url.Error)(nil); errors.As(err, &u); err = u.Err {
	}
	return fmt.Errorf("%s: %w", prefix, err)
}
