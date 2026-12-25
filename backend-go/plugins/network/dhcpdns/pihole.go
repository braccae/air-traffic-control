package dhcpdns

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// piHoleAPITimeout bounds a single Pi-hole HTTP request when the caller's
	// context has no earlier deadline.
	piHoleAPITimeout = 10 * time.Second

	// maxPiHoleResponseBytes caps how much of a Pi-hole response is read so a
	// misbehaving server cannot exhaust daemon memory.
	maxPiHoleResponseBytes = 1 << 20
)

// piHoleClient speaks the Pi-hole v6 HTTP API (FTL). It authenticates with the
// configured application password and keeps the returned session id in memory
// for the lifetime of the client; the password itself is never attached to a
// request after login and never appears in an error string.
type piHoleClient struct {
	baseURL string
	token   string
	http    *http.Client
	sid     string
	csrf    string
}

// newPiHoleClient validates the configured base URL and prepares a client. A
// nil httpClient gets a bounded default client.
func newPiHoleClient(baseURL, token string, httpClient *http.Client) (*piHoleClient, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, fmt.Errorf("Pi-hole base URL must be an absolute http(s) URL, e.g. http://pi.hole")
	}
	if httpClient == nil {
		httpClient = &http.Client{
			Timeout: piHoleAPITimeout,
			// Refuse redirects so a Pi-hole 3xx cannot forward the request (and
			// its session/CSRF headers) to an unintended target.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return &piHoleClient{
		baseURL: baseURL,
		token:   strings.TrimSpace(token),
		http:    httpClient,
	}, nil
}

// redactSecret removes every occurrence of secret from s. It is applied to all
// error strings that leave the client so a token can never leak through a
// server-provided error message.
func redactSecret(secret, s string) string {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return s
	}
	return strings.ReplaceAll(s, secret, "••••••••")
}

// do issues one JSON request against the Pi-hole API. Every request is built
// with http.NewRequestWithContext; the caller's context (and the client
// timeout) bound it. The returned status is kept so callers can treat
// already-applied mutations as idempotent successes.
func (c *piHoleClient) do(ctx context.Context, method, path string, body any) ([]byte, int, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, 0, fmt.Errorf("encode Pi-hole request body: %w", err)
		}
		reader = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return nil, 0, fmt.Errorf("build Pi-hole request %s %s: %w", method, path, err)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.sid != "" {
		req.Header.Set("X-FTL-SID", c.sid)
		if c.csrf != "" {
			req.Header.Set("X-FTL-CSRF", c.csrf)
		}
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("Pi-hole API %s %s: %s", method, path, redactSecret(c.token, err.Error()))
	}
	defer resp.Body.Close()

	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxPiHoleResponseBytes))
	if readErr != nil {
		return nil, resp.StatusCode, fmt.Errorf("read Pi-hole API %s %s response: %s", method, path, redactSecret(c.token, readErr.Error()))
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		message := strings.TrimSpace(string(raw))
		var apiErr struct {
			Error struct {
				Key     string `json:"key"`
				Message string `json:"message"`
				Hint    any    `json:"hint"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &apiErr) == nil && apiErr.Error.Message != "" {
			message = apiErr.Error.Message
		}
		if message == "" {
			message = http.StatusText(resp.StatusCode)
		}
		return nil, resp.StatusCode, fmt.Errorf("Pi-hole API %s %s: %s (HTTP %d)", method, path, redactSecret(c.token, message), resp.StatusCode)
	}

	return raw, resp.StatusCode, nil
}

// login exchanges the configured password for a Pi-hole session. An empty
// token means the Pi-hole has no password and unauthenticated requests are
// attempted as-is.
func (c *piHoleClient) login(ctx context.Context) error {
	if c.token == "" {
		return nil
	}
	raw, _, err := c.do(ctx, http.MethodPost, "/api/auth", map[string]any{"password": c.token})
	if err != nil {
		return err
	}
	var payload struct {
		Session struct {
			Valid bool   `json:"valid"`
			SID   string `json:"sid"`
			CSRF  string `json:"csrf"`
		} `json:"session"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return fmt.Errorf("decode Pi-hole auth response: %w", err)
	}
	if !payload.Session.Valid || payload.Session.SID == "" {
		return fmt.Errorf("Pi-hole authentication failed: no valid session returned")
	}
	c.sid = payload.Session.SID
	c.csrf = payload.Session.CSRF
	return nil
}

// leases reads the active DHCP leases Pi-hole serves.
func (c *piHoleClient) leases(ctx context.Context) ([]Lease, error) {
	raw, _, err := c.do(ctx, http.MethodGet, "/api/dhcp/leases", nil)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Leases []struct {
			Expires int64  `json:"expires"`
			Name    string `json:"name"`
			Hwaddr  string `json:"hwaddr"`
			IP      string `json:"ip"`
		} `json:"leases"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("decode Pi-hole DHCP leases: %w", err)
	}
	out := make([]Lease, 0, len(payload.Leases))
	for _, l := range payload.Leases {
		if net.ParseIP(l.IP) == nil {
			continue // never surface an entry we cannot trust
		}
		hostname := strings.TrimSpace(l.Name)
		if hostname == "*" {
			hostname = ""
		}
		out = append(out, Lease{
			IP:        l.IP,
			MAC:       l.Hwaddr,
			Hostname:  hostname,
			ExpiresAt: formatLeaseExpiry(l.Expires),
			Source:    SourcePiHole,
		})
	}
	return out, nil
}

// localHosts reads Pi-hole's local DNS host records (dns.hosts), which are
// stored as "IP hostname" strings.
func (c *piHoleClient) localHosts(ctx context.Context) ([]Record, error) {
	raw, _, err := c.do(ctx, http.MethodGet, "/api/config/dns/hosts", nil)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Config struct {
			DNS struct {
				Hosts []string `json:"hosts"`
			} `json:"dns"`
		} `json:"config"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("decode Pi-hole local DNS hosts: %w", err)
	}
	out := make([]Record, 0, len(payload.Config.DNS.Hosts))
	for _, entry := range payload.Config.DNS.Hosts {
		fields := strings.Fields(entry)
		if len(fields) < 2 {
			continue
		}
		ip := net.ParseIP(fields[0])
		if ip == nil {
			continue
		}
		recordType := "A"
		if ip.To4() == nil {
			recordType = "AAAA"
		}
		out = append(out, Record{
			Name:   fields[1],
			Type:   recordType,
			Value:  ip.String(),
			Source: SourcePiHole,
		})
	}
	return out, nil
}

// blocking reads whether Pi-hole blocking is enabled.
func (c *piHoleClient) blocking(ctx context.Context) (bool, error) {
	raw, _, err := c.do(ctx, http.MethodGet, "/api/dns/blocking", nil)
	if err != nil {
		return false, err
	}
	var payload struct {
		Blocking json.RawMessage `json:"blocking"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return false, fmt.Errorf("decode Pi-hole blocking status: %w", err)
	}
	return parseBlockingValue(payload.Blocking)
}

// parseBlockingValue accepts both documented shapes: a boolean (POST payload)
// and the string enum "enabled"/"disabled" (GET payload).
func parseBlockingValue(raw json.RawMessage) (bool, error) {
	var enabled bool
	if err := json.Unmarshal(raw, &enabled); err == nil {
		return enabled, nil
	}
	var state string
	if err := json.Unmarshal(raw, &state); err == nil {
		switch strings.ToLower(strings.TrimSpace(state)) {
		case "enabled":
			return true, nil
		case "disabled":
			return false, nil
		default:
			return false, fmt.Errorf("Pi-hole reported unknown blocking state %q", state)
		}
	}
	return false, fmt.Errorf("Pi-hole returned an unrecognized blocking value %s", strings.TrimSpace(string(raw)))
}

// gravity reads the blocklist size and last update time from the Pi-hole
// summary. It is best effort: callers keep the blocking state when this fails.
func (c *piHoleClient) gravity(ctx context.Context) (domains int, updatedAt string, err error) {
	raw, _, err := c.do(ctx, http.MethodGet, "/api/stats/summary", nil)
	if err != nil {
		return 0, "", err
	}
	var payload struct {
		Gravity struct {
			DomainsBeingBlocked int   `json:"domains_being_blocked"`
			LastUpdate          int64 `json:"last_update"`
		} `json:"gravity"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return 0, "", fmt.Errorf("decode Pi-hole summary: %w", err)
	}
	if payload.Gravity.LastUpdate > 0 {
		updatedAt = time.Unix(payload.Gravity.LastUpdate, 0).UTC().Format(time.RFC3339)
	}
	return payload.Gravity.DomainsBeingBlocked, updatedAt, nil
}

// addLocalHost adds one "IP hostname" entry to dns.hosts. Pi-hole answers 400
// "Item already present" for an existing entry, which is an idempotent success.
func (c *piHoleClient) addLocalHost(ctx context.Context, ip, name string) error {
	entry := ip + " " + name
	_, status, err := c.do(ctx, http.MethodPut, "/api/config/dns/hosts/"+url.PathEscape(entry), nil)
	if err != nil {
		if status == http.StatusBadRequest && strings.Contains(err.Error(), "already present") {
			return nil
		}
		return err
	}
	return nil
}

// removeLocalHost removes one "IP hostname" entry from dns.hosts. A 404 means
// the entry is already gone, which is an idempotent success.
func (c *piHoleClient) removeLocalHost(ctx context.Context, ip, name string) error {
	entry := ip + " " + name
	_, status, err := c.do(ctx, http.MethodDelete, "/api/config/dns/hosts/"+url.PathEscape(entry), nil)
	if err != nil {
		if status == http.StatusNotFound {
			return nil
		}
		return err
	}
	return nil
}

// setBlocking enables or disables Pi-hole blocking permanently (timer null).
func (c *piHoleClient) setBlocking(ctx context.Context, enabled bool) error {
	_, _, err := c.do(ctx, http.MethodPost, "/api/dns/blocking", map[string]any{
		"blocking": enabled,
		"timer":    nil,
	})
	return err
}

// formatLeaseExpiry renders a lease expiry epoch as RFC 3339 UTC, leaving an
// infinite lease (0) empty rather than inventing a timestamp.
func formatLeaseExpiry(expires int64) string {
	if expires <= 0 {
		return ""
	}
	return time.Unix(expires, 0).UTC().Format(time.RFC3339)
}
