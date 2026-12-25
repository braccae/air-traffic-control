package dhcpdns

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// apiCall records one HTTP request a fake Pi-hole received.
type apiCall struct {
	Method      string
	Path        string // decoded path
	EscapedPath string
	Body        string
	SID         string
}

// recorder collects fake Pi-hole requests. The mutex keeps -race happy because
// handlers run on the server goroutine.
type recorder struct {
	mu    sync.Mutex
	calls []apiCall
}

func (rec *recorder) record(r *http.Request) {
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}
	rec.mu.Lock()
	rec.calls = append(rec.calls, apiCall{
		Method:      r.Method,
		Path:        r.URL.Path,
		EscapedPath: r.URL.EscapedPath(),
		Body:        string(body),
		SID:         r.Header.Get("X-FTL-SID"),
	})
	rec.mu.Unlock()
}

func (rec *recorder) snapshot() []apiCall {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	out := make([]apiCall, len(rec.calls))
	copy(out, rec.calls)
	return out
}

func (rec *recorder) last() apiCall {
	calls := rec.snapshot()
	if len(calls) == 0 {
		return apiCall{}
	}
	return calls[len(calls)-1]
}

// newPiHoleServer starts an httptest server that records every request and
// delegates to handler.
func newPiHoleServer(t *testing.T, handler http.HandlerFunc) (*httptest.Server, *recorder) {
	t.Helper()
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, rec
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

// authOK answers a successful Pi-hole login.
func authOK(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, `{"session":{"valid":true,"sid":"test-sid","csrf":"test-csrf"},"took":0.001}`)
}

func TestPiHoleReadSnapshot(t *testing.T) {
	srv, rec := newPiHoleServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth":
			authOK(w, r)
		case "/api/dhcp/leases":
			writeJSON(w, http.StatusOK, `{"leases":[
				{"expires":1700000000,"name":"laptop","hwaddr":"aa:bb:cc:dd:ee:01","ip":"192.168.1.10","clientid":"01:aa"},
				{"expires":0,"name":"*","hwaddr":"aa:bb:cc:dd:ee:02","ip":"192.168.1.11","clientid":"*"},
				{"expires":1700000000,"name":"bogus","hwaddr":"aa:bb:cc:dd:ee:03","ip":"not-an-ip","clientid":"*"}
			]}`)
		case "/api/config/dns/hosts":
			writeJSON(w, http.StatusOK, `{"config":{"dns":{"hosts":["192.168.1.20 nas.lan","fd00::5 v6.lan","garbage"]}},"took":0.001}`)
		case "/api/dns/blocking":
			writeJSON(w, http.StatusOK, `{"blocking":"enabled","timer":null,"took":0.001}`)
		case "/api/stats/summary":
			writeJSON(w, http.StatusOK, `{"gravity":{"domains_being_blocked":104756,"last_update":1725194639},"took":0.001}`)
		default:
			http.NotFound(w, r)
		}
	})

	client, err := newPiHoleClient(srv.URL, "test-token", &http.Client{Timeout: time.Second})
	if err != nil {
		t.Fatalf("newPiHoleClient: %v", err)
	}
	result := readPiHole(context.Background(), client)

	if !result.ok {
		t.Fatalf("readPiHole failed: %v", result.errs)
	}
	if len(result.errs) != 0 {
		t.Errorf("unexpected errors: %v", result.errs)
	}
	if len(result.leases) != 2 {
		t.Fatalf("leases = %+v, want 2", result.leases)
	}
	if result.leases[0].ExpiresAt != time.Unix(1_700_000_000, 0).UTC().Format(time.RFC3339) {
		t.Errorf("lease expiry = %q", result.leases[0].ExpiresAt)
	}
	if result.leases[1].ExpiresAt != "" || result.leases[1].Hostname != "" {
		t.Errorf("infinite/star lease = %+v, want empty expiry and hostname", result.leases[1])
	}
	if len(result.records) != 2 {
		t.Fatalf("records = %+v, want 2", result.records)
	}
	if result.records[0].Type != "A" || result.records[1].Type != "AAAA" {
		t.Errorf("record types = %q, %q; want A, AAAA", result.records[0].Type, result.records[1].Type)
	}
	if result.blocklist == nil || !result.blocklist.Enabled {
		t.Fatalf("blocklist = %+v, want enabled", result.blocklist)
	}
	if result.blocklist.Domains != 104756 {
		t.Errorf("blocklist domains = %d, want 104756", result.blocklist.Domains)
	}
	if result.blocklist.UpdatedAt == "" {
		t.Error("blocklist updatedAt is empty, want the gravity timestamp")
	}

	// The session id from /api/auth must be reused on later calls and the
	// password must never be attached to them.
	for _, call := range rec.snapshot() {
		if call.Path == "/api/auth" {
			if call.SID != "" {
				t.Errorf("auth call unexpectedly carried a session id")
			}
			continue
		}
		if call.SID != "test-sid" {
			t.Errorf("%s %s missing X-FTL-SID header", call.Method, call.Path)
		}
	}
}

func TestPiHoleUnauthorizedRedactsToken(t *testing.T) {
	const token = "super-secret-token"
	srv, _ := newPiHoleServer(t, func(w http.ResponseWriter, r *http.Request) {
		// A hostile/buggy server echoes the submitted password in its error.
		writeJSON(w, http.StatusUnauthorized, `{"error":{"key":"unauthorized","message":"bad password `+token+`","hint":null}}`)
	})

	client, err := newPiHoleClient(srv.URL, token, &http.Client{Timeout: time.Second})
	if err != nil {
		t.Fatalf("newPiHoleClient: %v", err)
	}
	err = client.login(context.Background())
	if err == nil {
		t.Fatal("login should fail with 401")
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("error leaks the token: %v", err)
	}
	if !strings.Contains(err.Error(), "HTTP 401") {
		t.Errorf("error = %v, want the real 401 status", err)
	}
	if !strings.Contains(err.Error(), "••••••••") {
		t.Errorf("error = %v, want the echoed token masked", err)
	}
}

func TestPiHoleTimeout(t *testing.T) {
	srv, _ := newPiHoleServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/auth" {
			authOK(w, r)
			return
		}
		// Block until the client gives up; no sleep longer than the timeout.
		<-r.Context().Done()
	})

	client, err := newPiHoleClient(srv.URL, "test-token", &http.Client{Timeout: 25 * time.Millisecond})
	if err != nil {
		t.Fatalf("newPiHoleClient: %v", err)
	}
	if err := client.login(context.Background()); err != nil {
		t.Fatalf("login: %v", err)
	}
	_, err = client.leases(context.Background())
	if err == nil {
		t.Fatal("leases should time out")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "timeout") && !strings.Contains(err.Error(), "deadline exceeded") {
		t.Errorf("error = %v, want a timeout/deadline error", err)
	}
}

func TestPiHoleMalformedJSON(t *testing.T) {
	srv, _ := newPiHoleServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/auth" {
			authOK(w, r)
			return
		}
		writeJSON(w, http.StatusOK, `{"leases": [`)
	})

	client, err := newPiHoleClient(srv.URL, "test-token", &http.Client{Timeout: time.Second})
	if err != nil {
		t.Fatalf("newPiHoleClient: %v", err)
	}
	if err := client.login(context.Background()); err != nil {
		t.Fatalf("login: %v", err)
	}
	if _, err := client.leases(context.Background()); err == nil || !strings.Contains(err.Error(), "decode Pi-hole DHCP leases") {
		t.Fatalf("leases error = %v, want a decode error", err)
	}
}

func TestPiHoleBlockingValueShapes(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    bool
		wantErr bool
	}{
		{name: "bool true", raw: `true`, want: true},
		{name: "bool false", raw: `false`, want: false},
		{name: "string enabled", raw: `"enabled"`, want: true},
		{name: "string disabled", raw: `"disabled"`, want: false},
		{name: "unknown state", raw: `"failed"`, wantErr: true},
		{name: "malformed", raw: `[1]`, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseBlockingValue([]byte(tc.raw))
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseBlockingValue(%s) = %v, want error", tc.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseBlockingValue(%s): %v", tc.raw, err)
			}
			if got != tc.want {
				t.Errorf("parseBlockingValue(%s) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}

func TestPiHoleDefaultClientDoesNotFollowRedirect(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		writeJSON(w, http.StatusOK, `{"leases":[{"expires":1700000000,"name":"leaked","hwaddr":"aa:bb:cc:dd:ee:01","ip":"192.168.1.10"}]}`)
	}))
	t.Cleanup(target.Close)

	cases := []struct {
		name       string
		httpClient func() *http.Client
	}{
		{name: "nil client uses hardened default", httpClient: func() *http.Client { return nil }},
		{name: "newHTTPClient is hardened", httpClient: newHTTPClient},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var redirectHits atomic.Int32
			redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/auth" {
					authOK(w, r)
					return
				}
				redirectHits.Add(1)
				http.Redirect(w, r, target.URL+r.URL.Path, http.StatusFound)
			}))
			t.Cleanup(redirectSrv.Close)

			client, err := newPiHoleClient(redirectSrv.URL, "test-token", tc.httpClient())
			if err != nil {
				t.Fatalf("newPiHoleClient: %v", err)
			}

			result := readPiHole(context.Background(), client)
			if result.ok {
				t.Fatalf("readPiHole succeeded via redirect: %+v", result)
			}
			if len(result.leases) != 0 {
				t.Fatalf("leases = %+v, want none from redirect target", result.leases)
			}
			if len(result.errs) == 0 || !strings.Contains(strings.Join(result.errs, "; "), "HTTP 302") {
				t.Fatalf("errors = %v, want the redirect HTTP 302 status", result.errs)
			}
			if hits := targetHits.Load(); hits != 0 {
				t.Fatalf("redirect target received %d requests, want 0", hits)
			}
			if hits := redirectHits.Load(); hits == 0 {
				t.Fatal("redirecting server was never contacted")
			}
		})
	}
}

func TestNewPiHoleClientLeavesCustomHTTPClientUnchanged(t *testing.T) {
	custom := &http.Client{Timeout: time.Second}
	client, err := newPiHoleClient("http://pi.hole", "test-token", custom)
	if err != nil {
		t.Fatalf("newPiHoleClient: %v", err)
	}
	if client.http != custom {
		t.Fatal("newPiHoleClient replaced the custom HTTP client")
	}
	if custom.Timeout != time.Second {
		t.Errorf("custom client Timeout = %v, want 1s", custom.Timeout)
	}
	if custom.CheckRedirect != nil {
		t.Error("custom client CheckRedirect was modified, want nil")
	}
}

func TestNewPiHoleClientRejectsBadBaseURL(t *testing.T) {
	for _, raw := range []string{"", "pi.hole", "ftp://pi.hole", "http://"} {
		if _, err := newPiHoleClient(raw, "", nil); err == nil {
			t.Errorf("newPiHoleClient(%q) should fail", raw)
		}
	}
	if _, err := newPiHoleClient("http://pi.hole/", "", nil); err != nil {
		t.Errorf("newPiHoleClient with trailing slash: %v", err)
	}
}
