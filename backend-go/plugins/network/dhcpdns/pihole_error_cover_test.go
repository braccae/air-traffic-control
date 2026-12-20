package dhcpdns

// Error and tolerance arms of the Pi-hole HTTP client: encode/build/read
// failures, empty non-2xx bodies, login responses and per-endpoint failures.
// Every case is served by an offline httptest fake; nothing touches a network.

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// newTestClient builds a client against srvURL with a bounded HTTP client.
func newTestClient(t *testing.T, srvURL, token string) *piHoleClient {
	t.Helper()
	client, err := newPiHoleClient(srvURL, token, &http.Client{Timeout: time.Second})
	if err != nil {
		t.Fatalf("newPiHoleClient: %v", err)
	}
	return client
}

func TestRedactSecretEmptySecret(t *testing.T) {
	for _, secret := range []string{"", "   "} {
		if got := redactSecret(secret, "boom"); got != "boom" {
			t.Errorf("redactSecret(%q, boom) = %q, want the message unchanged", secret, got)
		}
	}
}

func TestPiHoleDoEncodeAndBuildErrors(t *testing.T) {
	client := &piHoleClient{baseURL: "http://pi.hole", http: &http.Client{Timeout: time.Second}}
	if _, _, err := client.do(context.Background(), http.MethodPost, "/x", make(chan int)); err == nil ||
		!strings.Contains(err.Error(), "encode Pi-hole request body") {
		t.Errorf("do(non-marshalable body) = %v, want the encode error", err)
	}

	badURL := &piHoleClient{baseURL: "http://pi.hole/%zz", http: &http.Client{Timeout: time.Second}}
	if _, _, err := badURL.do(context.Background(), http.MethodGet, "/x", nil); err == nil ||
		!strings.Contains(err.Error(), "build Pi-hole request") {
		t.Errorf("do(invalid URL escape) = %v, want the request build error", err)
	}
}

func TestPiHoleDoResponseReadError(t *testing.T) {
	srv, _ := newPiHoleServer(t, func(w http.ResponseWriter, _ *http.Request) {
		// Promise more than is written: the client's io.ReadAll sees EOF short
		// of Content-Length and reports it instead of trusting a truncated body.
		w.Header().Set("Content-Length", "10")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "abc")
	})
	client := newTestClient(t, srv.URL, "test-token")
	if _, _, err := client.do(context.Background(), http.MethodGet, "/x", nil); err == nil ||
		!strings.Contains(err.Error(), "read Pi-hole API") {
		t.Fatalf("do(truncated body) = %v, want a response read error", err)
	}
}

func TestPiHoleDoNon2xxEmptyBodyUsesStatusText(t *testing.T) {
	srv, _ := newPiHoleServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	client := newTestClient(t, srv.URL, "test-token")
	_, status, err := client.do(context.Background(), http.MethodGet, "/x", nil)
	if err == nil || status != http.StatusInternalServerError {
		t.Fatalf("do = (%d, %v), want HTTP 500 with an error", status, err)
	}
	if !strings.Contains(err.Error(), http.StatusText(http.StatusInternalServerError)) {
		t.Errorf("error = %v, want the HTTP status text fallback", err)
	}
}

func TestPiHoleLoginEmptyTokenSkipsRequest(t *testing.T) {
	srv, rec := newPiHoleServer(t, func(w http.ResponseWriter, _ *http.Request) {
		t.Errorf("an empty token must not issue a request")
	})
	if err := newTestClient(t, srv.URL, "").login(context.Background()); err != nil {
		t.Fatalf("login: %v", err)
	}
	if calls := rec.snapshot(); len(calls) != 0 {
		t.Fatalf("calls = %+v, want none", calls)
	}
}

func TestPiHoleLoginRejectsBadResponses(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{"decode error", `not-json`, "decode Pi-hole auth response"},
		{"invalid session", `{"session":{"valid":false,"sid":""}}`, "authentication failed"},
		{"missing sid", `{"session":{"valid":true,"sid":""}}`, "authentication failed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := newPiHoleServer(t, func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, http.StatusOK, tc.body)
			})
			err := newTestClient(t, srv.URL, "test-token").login(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("login(%s) = %v, want %q", tc.body, err, tc.want)
			}
		})
	}
}

func TestPiHoleEndpointFailures(t *testing.T) {
	calls := map[string]func(context.Context, *piHoleClient) error{
		"leases":     func(ctx context.Context, c *piHoleClient) error { _, err := c.leases(ctx); return err },
		"localHosts": func(ctx context.Context, c *piHoleClient) error { _, err := c.localHosts(ctx); return err },
		"blocking":   func(ctx context.Context, c *piHoleClient) error { _, err := c.blocking(ctx); return err },
		"gravity":    func(ctx context.Context, c *piHoleClient) error { _, _, err := c.gravity(ctx); return err },
	}
	tests := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"request error", http.StatusInternalServerError, `{"error":{"key":"internal","message":"boom","hint":null}}`, "boom"},
		{"decode error", http.StatusOK, `not-json`, "decode Pi-hole"},
	}
	for callName, call := range calls {
		for _, tc := range tests {
			t.Run(callName+"/"+tc.name, func(t *testing.T) {
				srv, _ := newPiHoleServer(t, func(w http.ResponseWriter, _ *http.Request) {
					writeJSON(w, tc.status, tc.body)
				})
				err := call(context.Background(), newTestClient(t, srv.URL, "test-token"))
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("%s = %v, want %q", callName, err, tc.want)
				}
			})
		}
	}
}

func TestPiHoleLocalHostsSkipsNonIPEntry(t *testing.T) {
	srv, _ := newPiHoleServer(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, `{"config":{"dns":{"hosts":["not-an-ip host.example","192.168.1.5 nas.lan"]}}}`)
	})
	records, err := newTestClient(t, srv.URL, "").localHosts(context.Background())
	if err != nil {
		t.Fatalf("localHosts: %v", err)
	}
	if len(records) != 1 || records[0].Name != "nas.lan" || records[0].Value != "192.168.1.5" {
		t.Fatalf("records = %+v, want only the parseable entry", records)
	}
}
