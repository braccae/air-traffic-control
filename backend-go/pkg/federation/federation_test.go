package federation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"
)

const testSecret = "super-secret-peer-token"

func ptr[T any](v T) *T  { return &v }
func testNow() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }
func check(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}
func noErr(t *testing.T, err error) {
	t.Helper()
	check(t, err == nil, "unexpected error: %v", err)
}
func wantErr(t *testing.T, err, target error) {
	t.Helper()
	check(t, errors.Is(err, target), "error = %v, want %v", err, target)
}
func mustStore(t *testing.T, opts StoreOptions) *Store {
	t.Helper()
	s, err := OpenStore(":memory:", opts)
	noErr(t, err)
	t.Cleanup(func() { _ = s.Close() })
	return s
}
func mustCreate(t *testing.T, s *Store, in CreatePeerInput) PeerView {
	t.Helper()
	p, err := s.Create(context.Background(), in)
	noErr(t, err)
	return p
}

func TestOpenStorePermissionsAndPersistence(t *testing.T) {
	_, err := OpenStore("   ", StoreOptions{})
	check(t, err != nil, "empty database path must fail")
	_, err = OpenStore(filepath.Join(t.TempDir(), "bad\x00name"), StoreOptions{})
	check(t, err != nil, "invalid database path must fail")
	path := filepath.Join(t.TempDir(), "federation.sqlite")
	s, err := OpenStore(path, StoreOptions{Now: func() time.Time { return testNow() }})
	noErr(t, err)
	check(t, s.opts.Now != nil, "injected clock must be retained")
	noErr(t, s.Close())
	info, err := os.Stat(path)
	noErr(t, err)
	if runtime.GOOS != "windows" {
		check(t, info.Mode().Perm() == 0o600, "mode = %o, want 600", info.Mode().Perm())
	}
	reopened, err := OpenStore(path, StoreOptions{})
	noErr(t, err)
	check(t, reopened.opts.Now != nil, "default clock must be installed")
	peer := mustCreate(t, reopened, CreatePeerInput{Name: "persisted", BaseURL: "https://peer.example/"})
	check(t, peer.BaseURL == "https://peer.example", "baseURL = %q", peer.BaseURL)
	noErr(t, reopened.Close())
	mem, err := OpenStore(":memory:", StoreOptions{})
	noErr(t, err)
	noErr(t, mem.Close())
}

func TestValidateBaseURL(t *testing.T) {
	valid := []struct {
		raw           string
		allowInsecure bool
		want          string
	}{
		{"https://example.com/", false, "https://example.com"},
		{"https://example.com/base/", false, "https://example.com/base"},
		{"http://localhost:8080/", false, "http://localhost:8080"},
		{"http://127.0.0.1:8080", false, "http://127.0.0.1:8080"},
		{"http://[::1]:8080/", false, "http://[::1]:8080"},
		{"http://example.com/", true, "http://example.com"},
		{"  https://example.com  ", false, "https://example.com"},
	}
	for _, tc := range valid {
		got, err := ValidateBaseURL(tc.raw, tc.allowInsecure)
		check(t, err == nil && got == tc.want, "ValidateBaseURL(%q, %v) = %q, %v; want %q", tc.raw, tc.allowInsecure, got, err, tc.want)
	}
	invalid := []struct {
		raw           string
		allowInsecure bool
		want          string
	}{
		{"", false, "invalid characters"},
		{"ftp://example.com", false, "absolute https"},
		{"https://user:secret@example.com", false, "credentials"},
		{"https://example.com/?token=secret", false, "invalid characters"},
		{"https://example.com/#secret", false, "invalid characters"},
		{"https://example.com/\x01", false, "invalid characters"},
		{"https://", false, "absolute https"},
		{"http://example.com", false, "https unless"},
		{"https://example.com/" + strings.Repeat("a", MaxURLLen), false, "invalid characters"},
		{"://bad", false, "not a valid URL"},
	}
	for _, tc := range invalid {
		got, err := ValidateBaseURL(tc.raw, tc.allowInsecure)
		check(t, err != nil && errors.Is(err, ErrInvalidInput) && got == "", "ValidateBaseURL(%q) = %q, %v; want ErrInvalidInput", tc.raw, got, err)
		check(t, strings.Contains(err.Error(), tc.want), "ValidateBaseURL(%q) error = %v; want %q", tc.raw, err, tc.want)
		check(t, !strings.Contains(err.Error(), "secret"), "ValidateBaseURL(%q) echoed secret: %v", tc.raw, err)
	}
}

func TestStoreCRUDAndOrdering(t *testing.T) {
	now := testNow()
	s := mustStore(t, StoreOptions{Now: func() time.Time { return now }})
	ctx := context.Background()
	beta, err := s.Create(ctx, CreatePeerInput{Name: " beta ", BaseURL: "https://beta.example/", AuthToken: " secret-beta ", Tags: []string{"prod", "edge"}})
	noErr(t, err)
	check(t, beta.Name == "beta" && beta.BaseURL == "https://beta.example" && beta.HasToken && beta.Enabled, "unexpected beta: %+v", beta)
	check(t, len(beta.Tags) == 2 && beta.Tags[0] == "prod" && beta.Tags[1] == "edge", "beta tags = %v", beta.Tags)
	check(t, beta.CreatedAt.Equal(now) && beta.UpdatedAt.Equal(now), "timestamps = %v/%v", beta.CreatedAt, beta.UpdatedAt)
	alpha, err := s.Create(ctx, CreatePeerInput{Name: "alpha", BaseURL: "http://localhost:8080/", Enabled: ptr(false)})
	noErr(t, err)
	check(t, !alpha.Enabled && !alpha.HasToken && alpha.Tags != nil && len(alpha.Tags) == 0 && alpha.BaseURL == "http://localhost:8080", "unexpected alpha: %+v", alpha)
	list, err := s.List(ctx)
	check(t, err == nil && len(list) == 2 && list[0].Name == "alpha" && list[1].Name == "beta", "List = %v, %v", list, err)
	enabled, err := s.ListEnabledCredentials(ctx)
	check(t, err == nil && len(enabled) == 1 && enabled[0].ID == beta.ID && enabled[0].AuthToken == "secret-beta", "ListEnabledCredentials = %v, %v", enabled, err)
	creds, err := s.GetCredentials(ctx, beta.ID)
	check(t, err == nil && creds.AuthToken == "secret-beta" && creds.HasToken, "GetCredentials = %+v, %v", creds, err)
	_, err = s.Get(ctx, "missing")
	wantErr(t, err, ErrNotFound)
	_, err = s.GetCredentials(ctx, "missing")
	wantErr(t, err, ErrNotFound)
	now = now.Add(2 * time.Second)
	updated, err := s.Update(ctx, beta.ID, UpdatePeerInput{Name: ptr("gamma"), BaseURL: ptr("https://gamma.example/"), Tags: ptr([]string{"blue"})})
	noErr(t, err)
	check(t, updated.Name == "gamma" && updated.BaseURL == "https://gamma.example" && updated.HasToken && updated.CreatedAt.Equal(beta.CreatedAt) && updated.UpdatedAt.Equal(now), "unexpected updated: %+v", updated)
	creds, err = s.GetCredentials(ctx, beta.ID)
	check(t, err == nil && creds.AuthToken == "secret-beta", "token was not preserved: %+v, %v", creds, err)
	updated, err = s.Update(ctx, beta.ID, UpdatePeerInput{AuthToken: ptr("")})
	check(t, err == nil && !updated.HasToken, "clear token = %+v, %v", updated, err)
	creds, _ = s.GetCredentials(ctx, beta.ID)
	check(t, creds.AuthToken == "", "token remained after clear: %q", creds.AuthToken)
	updated, err = s.Update(ctx, beta.ID, UpdatePeerInput{AuthToken: ptr("new-token")})
	check(t, err == nil && updated.HasToken, "set token = %+v, %v", updated, err)
	delta := mustCreate(t, s, CreatePeerInput{Name: "delta", BaseURL: "https://delta.example"})
	_, err = s.Create(ctx, CreatePeerInput{Name: "GAMMA", BaseURL: "https://other.example"})
	wantErr(t, err, ErrConflict)
	_, err = s.Create(ctx, CreatePeerInput{Name: "other", BaseURL: "https://gamma.example"})
	wantErr(t, err, ErrConflict)
	_, err = s.Update(ctx, delta.ID, UpdatePeerInput{Name: ptr("gamma")})
	wantErr(t, err, ErrConflict)
	_, err = s.Update(ctx, "missing", UpdatePeerInput{Name: ptr("x")})
	wantErr(t, err, ErrNotFound)
	noErr(t, s.Delete(ctx, alpha.ID))
	_, err = s.Get(ctx, alpha.ID)
	wantErr(t, err, ErrNotFound)
	wantErr(t, s.Delete(ctx, alpha.ID), ErrNotFound)
}

func TestStoreTokenWriteOnly(t *testing.T) {
	s := mustStore(t, StoreOptions{Now: func() time.Time { return testNow() }})
	p := mustCreate(t, s, CreatePeerInput{Name: "token-peer", BaseURL: "https://peer.example", AuthToken: testSecret})
	creds, err := s.GetCredentials(context.Background(), p.ID)
	noErr(t, err)
	viewJSON, _ := json.Marshal(p)
	credsJSON, _ := json.Marshal(creds)
	for _, raw := range []string{string(viewJSON), string(credsJSON), creds.String(), fmt.Sprintf("%v", creds), fmt.Sprintf("%+v", creds)} {
		check(t, !strings.Contains(raw, testSecret) && !strings.Contains(raw, "authToken"), "token leaked in %q", raw)
	}
	check(t, strings.Contains(string(viewJSON), `"hasToken":true`), "view JSON = %s", viewJSON)
	list, err := s.List(context.Background())
	check(t, err == nil && len(list) == 1 && list[0].HasToken, "List = %+v, %v", list, err)
}

func TestStoreValidationAndNil(t *testing.T) {
	s := mustStore(t, StoreOptions{Now: func() time.Time { return testNow() }})
	ctx := context.Background()
	bad := []CreatePeerInput{
		{Name: "", BaseURL: "https://ok.example"},
		{Name: "bad\nname", BaseURL: "https://ok.example"},
		{Name: strings.Repeat("a", MaxNameLen+1), BaseURL: "https://ok.example"},
		{Name: "ok", BaseURL: "https://user:pass@ok.example"},
		{Name: "ok", BaseURL: "https://ok.example/?token=secret"},
		{Name: "ok", BaseURL: "https://ok.example", AuthToken: "bad\x01token"},
		{Name: "ok", BaseURL: "https://ok.example", AuthToken: strings.Repeat("t", MaxTokenLen+1)},
	}
	for i, in := range bad {
		_, err := s.Create(ctx, in)
		check(t, err != nil && errors.Is(err, ErrInvalidInput), "bad create %d = %v", i, err)
		check(t, !strings.Contains(err.Error(), "secret") && !strings.Contains(err.Error(), "pass"), "bad create %d echoed input: %v", i, err)
	}
	valid := mustCreate(t, s, CreatePeerInput{Name: "valid", BaseURL: "https://valid.example"})
	_, err := s.Update(ctx, valid.ID, UpdatePeerInput{Name: ptr(" ")})
	wantErr(t, err, ErrInvalidInput)
	check(t, !hasControlChar("ok") && hasControlChar("a\x01b") && isCtrl(0x7f) && !isCtrl('a'), "control character helper mismatch")
	var nilStore *Store
	noErr(t, nilStore.Close())
	nilChecks := []func() error{
		func() error {
			_, err := nilStore.Create(ctx, CreatePeerInput{Name: "a", BaseURL: "https://a.example"})
			return err
		},
		func() error { _, err := nilStore.Get(ctx, "x"); return err },
		func() error { _, err := nilStore.List(ctx); return err },
		func() error { _, err := nilStore.ListEnabledCredentials(ctx); return err },
		func() error { return nilStore.Delete(ctx, "x") },
	}
	for _, f := range nilChecks {
		check(t, f() != nil, "nil store call must fail")
	}
	closed, err := OpenStore(":memory:", StoreOptions{})
	noErr(t, err)
	noErr(t, closed.Close())
	closedChecks := []func() error{
		func() error {
			_, err := closed.Create(ctx, CreatePeerInput{Name: "a", BaseURL: "https://a.example"})
			return err
		},
		func() error { _, err := closed.Get(ctx, "x"); return err },
		func() error { _, err := closed.List(ctx); return err },
		func() error { return closed.Delete(ctx, "x") },
	}
	for _, f := range closedChecks {
		check(t, f() != nil, "closed store call must fail")
	}
}

type peerCfg struct {
	health, nodes, alerts             string
	healthCode, nodesCode, alertsCode int
	wantAuth                          string
}

func newMockPeer(t *testing.T, cfg peerCfg) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.Header.Get("Authorization") != cfg.wantAuth {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var body string
		var code int
		switch r.URL.Path {
		case "/api/health":
			body, code = cfg.health, cfg.healthCode
		case "/api/nodes":
			body, code = cfg.nodes, cfg.nodesCode
		case "/api/alerts":
			body, code = cfg.alerts, cfg.alertsCode
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if code == 0 {
			code = http.StatusOK
		}
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestNewClientDefaultsAndCopy(t *testing.T) {
	s := mustStore(t, StoreOptions{})
	orig := &http.Client{Timeout: 99 * time.Second}
	c := NewClient(s, ClientOptions{HTTPClient: orig})
	check(t, c.httpClient != orig, "must copy injected client")
	check(t, orig.Timeout == 99*time.Second && c.httpClient.Timeout == DefaultTimeout, "timeouts = %v / %v", orig.Timeout, c.httpClient.Timeout)
	req, _ := http.NewRequest(http.MethodGet, "https://example.com", nil)
	check(t, errors.Is(c.httpClient.CheckRedirect(req, nil), http.ErrUseLastResponse), "CheckRedirect must refuse redirects")
	check(t, NewClient(s, ClientOptions{Timeout: 2 * time.Second}).httpClient.Timeout == 2*time.Second, "custom timeout not applied")
	_, err := (*Client)(nil).Overview(context.Background())
	check(t, err != nil, "nil client Overview must fail")
	_, err = NewClient(nil, ClientOptions{}).Overview(context.Background())
	check(t, err != nil, "nil store Overview must fail")
}

func TestClientOverviewStatuses(t *testing.T) {
	wantAuth := "Bearer " + testSecret
	degradedNodes := newMockPeer(t, peerCfg{health: `{"status":"healthy"}`, nodesCode: http.StatusInternalServerError, nodes: `{}`, alerts: `{"totals":{"critical":1,"warning":2}}`, wantAuth: wantAuth})
	degradedAlerts := newMockPeer(t, peerCfg{health: `{"status":"healthy"}`, nodes: `[{"status":"online"}]`, alerts: `not-json`, wantAuth: wantAuth})
	offline := newMockPeer(t, peerCfg{healthCode: http.StatusInternalServerError, health: `{}`, nodes: `[]`, alerts: `[]`, wantAuth: wantAuth})
	online := newMockPeer(t, peerCfg{health: `{"status":"healthy"}`, nodes: `[{"status":"online"},{"status":" online "},{"status":"offline"}]`, alerts: `{"alerts":[{"id":"a1"},{"id":"a2"}]}`, wantAuth: wantAuth})
	noToken := newMockPeer(t, peerCfg{health: `{"status":"healthy"}`, nodes: `[]`, alerts: `[]`, wantAuth: ""})
	var disabledHits atomic.Int32
	disabled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		disabledHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer disabled.Close()
	s := mustStore(t, StoreOptions{Now: func() time.Time { return testNow() }})
	for _, in := range []CreatePeerInput{
		{Name: "zeta", BaseURL: online.URL, AuthToken: testSecret},
		{Name: "alpha", BaseURL: degradedNodes.URL, AuthToken: testSecret},
		{Name: "beta", BaseURL: degradedAlerts.URL, AuthToken: testSecret},
		{Name: "mid", BaseURL: offline.URL, AuthToken: testSecret},
		{Name: "notoken", BaseURL: noToken.URL},
		{Name: "zzz-disabled", BaseURL: disabled.URL, Enabled: ptr(false)},
	} {
		mustCreate(t, s, in)
	}
	ov, err := NewClient(s, ClientOptions{Timeout: time.Second}).Overview(context.Background())
	noErr(t, err)
	check(t, len(ov.Peers) == 5 && ov.Peers[0].Name == "alpha" && ov.Peers[1].Name == "beta" && ov.Peers[2].Name == "mid" && ov.Peers[3].Name == "notoken" && ov.Peers[4].Name == "zeta", "peer order = %+v", ov.Peers)
	check(t, ov.Peers[0].Status == StatusDegraded && ov.Peers[0].NodeCount == 0 && ov.Peers[0].OpenAlertCount == 3 && strings.Contains(ov.Peers[0].Error, "nodes: HTTP 500"), "alpha = %+v", ov.Peers[0])
	check(t, ov.Peers[1].Status == StatusDegraded && ov.Peers[1].NodeCount == 1 && strings.Contains(ov.Peers[1].Error, "alerts: invalid JSON response"), "beta = %+v", ov.Peers[1])
	check(t, ov.Peers[2].Status == StatusOffline && strings.Contains(ov.Peers[2].Error, "health: HTTP 500"), "mid = %+v", ov.Peers[2])
	check(t, ov.Peers[3].Status == StatusOnline && ov.Peers[3].NodeCount == 0, "notoken = %+v", ov.Peers[3])
	check(t, ov.Peers[4].Status == StatusOnline && ov.Peers[4].NodeCount == 3 && ov.Peers[4].OnlineNodeCount == 2 && ov.Peers[4].OpenAlertCount == 2, "zeta = %+v", ov.Peers[4])
	for _, p := range ov.Peers {
		check(t, !strings.Contains(p.Error, testSecret) && p.LatencyMs >= 0, "unsafe peer status: %+v", p)
	}
	want := OverviewSummary{TotalPeers: 5, OnlinePeers: 2, DegradedPeers: 2, OfflinePeers: 1, TotalNodes: 4, OnlineNodes: 3, OpenAlerts: 5}
	check(t, ov.Summary == want, "summary = %+v, want %+v", ov.Summary, want)
	check(t, !ov.CheckedAt.IsZero(), "CheckedAt must be set")
	check(t, disabledHits.Load() == 0, "disabled peer was queried %d times", disabledHits.Load())
}

func TestClientRedirectRefusal(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		_, _ = io.WriteString(w, `{"status":"healthy"}`)
	}))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/capture", http.StatusFound)
	}))
	defer redirect.Close()
	s := mustStore(t, StoreOptions{Now: func() time.Time { return testNow() }})
	mustCreate(t, s, CreatePeerInput{Name: "redirector", BaseURL: redirect.URL, AuthToken: testSecret})
	ov, err := NewClient(s, ClientOptions{Timeout: time.Second}).Overview(context.Background())
	noErr(t, err)
	check(t, len(ov.Peers) == 1 && ov.Peers[0].Status == StatusOffline && strings.Contains(ov.Peers[0].Error, "redirect refused"), "redirect peer = %+v", ov.Peers)
	check(t, !strings.Contains(ov.Peers[0].Error, testSecret), "token leaked: %q", ov.Peers[0].Error)
	check(t, targetHits.Load() == 0, "redirect target was called %d times", targetHits.Load())
}

func TestClientResponseCap(t *testing.T) {
	srv := newMockPeer(t, peerCfg{health: strings.Repeat("a", MaxResponseBytes+1), nodes: `[]`, alerts: `[]`, wantAuth: "Bearer " + testSecret})
	s := mustStore(t, StoreOptions{Now: func() time.Time { return testNow() }})
	mustCreate(t, s, CreatePeerInput{Name: "bige", BaseURL: srv.URL, AuthToken: testSecret})
	ov, err := NewClient(s, ClientOptions{Timeout: time.Second}).Overview(context.Background())
	noErr(t, err)
	check(t, len(ov.Peers) == 1 && ov.Peers[0].Status == StatusOffline && strings.Contains(ov.Peers[0].Error, "response exceeded 2 MiB limit"), "oversized peer = %+v", ov.Peers)
	check(t, !strings.Contains(ov.Peers[0].Error, testSecret), "token leaked: %q", ov.Peers[0].Error)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSanitizeURLErrorAndClientErrors(t *testing.T) {
	base := errors.New("connection refused")
	raw := &url.Error{Op: "Get", URL: "https://peer.example/api/health?token=" + testSecret, Err: base}
	nested := &url.Error{Op: "Get", URL: "https://outer.example/" + testSecret, Err: raw}
	for _, err := range []error{raw, nested} {
		got := sanitizeURLError("request failed", err)
		check(t, errors.Is(got, base) && strings.Contains(got.Error(), "request failed"), "sanitizeURLError = %v", got)
		check(t, !strings.Contains(got.Error(), "peer.example") && !strings.Contains(got.Error(), "outer.example") && !strings.Contains(got.Error(), testSecret), "sanitizeURLError leaked URL: %v", got)
	}
	plain := errors.New("plain failure")
	got := sanitizeURLError("prefix", plain)
	check(t, errors.Is(got, plain) && strings.Contains(got.Error(), "prefix"), "plain sanitizeURLError = %v", got)
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closedURL := srv.URL
	srv.Close()
	s := mustStore(t, StoreOptions{Now: func() time.Time { return testNow() }})
	mustCreate(t, s, CreatePeerInput{Name: "unreachable", BaseURL: closedURL, AuthToken: testSecret})
	ov, err := NewClient(s, ClientOptions{Timeout: 500 * time.Millisecond}).Overview(context.Background())
	noErr(t, err)
	msg := ov.Peers[0].Error
	check(t, ov.Peers[0].Status == StatusOffline && msg != "" && !strings.Contains(msg, testSecret) && !strings.Contains(msg, "http://") && !strings.Contains(msg, closedURL), "unreachable peer = %+v", ov.Peers[0])
	c := NewClient(nil, ClientOptions{})
	_, err = c.fetchJSON(context.Background(), PeerCredentials{PeerView: PeerView{BaseURL: "://bad-" + testSecret}}, "/api/health")
	check(t, err != nil && strings.Contains(err.Error(), "build request") && !strings.Contains(err.Error(), testSecret) && !strings.Contains(err.Error(), "://bad"), "build request error = %v", err)
	c2 := NewClient(nil, ClientOptions{HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		body := io.NopCloser(iotest.ErrReader(errors.New("read boom")))
		return &http.Response{StatusCode: http.StatusOK, Body: body, Header: make(http.Header), Request: req}, nil
	})}})
	_, err = c2.fetchJSON(context.Background(), PeerCredentials{PeerView: PeerView{BaseURL: "http://peer.invalid"}}, "/api/health")
	check(t, err != nil && strings.Contains(err.Error(), "read response") && strings.Contains(err.Error(), "read boom"), "read error = %v", err)
}

func TestClientTimeoutAndCancellation(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	defer slow.Close()
	s := mustStore(t, StoreOptions{Now: func() time.Time { return testNow() }})
	mustCreate(t, s, CreatePeerInput{Name: "slow", BaseURL: slow.URL, AuthToken: testSecret})
	start := time.Now()
	ov, err := NewClient(s, ClientOptions{Timeout: 75 * time.Millisecond}).Overview(context.Background())
	noErr(t, err)
	check(t, time.Since(start) <= 2*time.Second, "timeout took too long: %v", time.Since(start))
	check(t, ov.Peers[0].Status == StatusOffline && ov.Peers[0].Error != "" && !strings.Contains(ov.Peers[0].Error, testSecret), "timeout peer = %+v", ov.Peers[0])
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = NewClient(s, ClientOptions{Timeout: time.Second}).Overview(ctx)
	check(t, err != nil && strings.Contains(err.Error(), "context canceled"), "canceled Overview error = %v", err)
}

func TestClientConcurrencyBounded(t *testing.T) {
	var current, max atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := current.Add(1)
		for {
			m := max.Load()
			if n <= m || max.CompareAndSwap(m, n) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		defer current.Add(-1)
		switch {
		case strings.HasSuffix(r.URL.Path, "/api/health"):
			_, _ = io.WriteString(w, `{"status":"healthy"}`)
		case strings.HasSuffix(r.URL.Path, "/api/nodes"):
			_, _ = io.WriteString(w, `[]`)
		case strings.HasSuffix(r.URL.Path, "/api/alerts"):
			_, _ = io.WriteString(w, `[]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s := mustStore(t, StoreOptions{Now: func() time.Time { return testNow() }})
	for i := 0; i < 8; i++ {
		mustCreate(t, s, CreatePeerInput{Name: fmt.Sprintf("peer-%d", i), BaseURL: fmt.Sprintf("%s/p%d", srv.URL, i)})
	}
	c := NewClient(s, ClientOptions{Timeout: 2 * time.Second})
	ov, err := c.Overview(context.Background())
	check(t, err == nil && len(ov.Peers) == 8, "Overview = %d peers, %v", len(ov.Peers), err)
	check(t, max.Load() <= MaxConcurrency && max.Load() >= 1, "max concurrent requests = %d, want 1..%d", max.Load(), MaxConcurrency)
	max.Store(0)
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ov, err := c.Overview(context.Background())
			if err != nil || len(ov.Peers) != 8 {
				t.Errorf("concurrent Overview = %d peers, %v", len(ov.Peers), err)
			}
		}()
	}
	wg.Wait()
}

func TestParseHelpers(t *testing.T) {
	n, online, err := parseNodes([]byte(`[{"status":"online"},{"status":" online "},{"status":"offline"}]`))
	check(t, err == nil && n == 3 && online == 2, "parseNodes array = %d, %d, %v", n, online, err)
	n, online, err = parseNodes([]byte(`[]`))
	check(t, err == nil && n == 0 && online == 0, "parseNodes empty = %d, %d, %v", n, online, err)
	for _, raw := range []string{`null`, `{}`, `bad`, `{"nodes":[]}`} {
		_, _, err := parseNodes([]byte(raw))
		check(t, err != nil, "parseNodes(%q) must fail", raw)
	}
	alerts := []struct {
		raw  string
		want int
		fail bool
	}{
		{`[{"id":"a"},{"id":"b"}]`, 2, false},
		{`[]`, 0, false},
		{`{"alerts":[{"id":"a"}]}`, 1, false},
		{`{"totals":{"critical":1,"warning":2}}`, 3, false},
		{`{"alerts":[],"totals":{"critical":5}}`, 0, false},
		{`{"alerts":null,"totals":{"critical":1,"warning":1}}`, 2, false},
		{`null`, 0, true},
		{`{}`, 0, true},
		{`bad`, 0, true},
	}
	for _, tc := range alerts {
		got, err := parseAlerts([]byte(tc.raw))
		if tc.fail {
			check(t, err != nil, "parseAlerts(%q) must fail", tc.raw)
		} else {
			check(t, err == nil && got == tc.want, "parseAlerts(%q) = %d, %v; want %d", tc.raw, got, err, tc.want)
		}
	}
}

func doReq(t *testing.T, c *http.Client, method, target, body string) (int, string, http.Header) {
	t.Helper()
	req, err := http.NewRequest(method, target, strings.NewReader(body))
	noErr(t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(req)
	noErr(t, err)
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	noErr(t, err)
	return resp.StatusCode, string(b), resp.Header
}
func newAPIServer(t *testing.T, api *API) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestAPICRUDAndTokenHygiene(t *testing.T) {
	s := mustStore(t, StoreOptions{Now: func() time.Time { return testNow() }})
	srv := newAPIServer(t, NewAPI(APIOptions{Store: s}))
	c := srv.Client()
	status, body, headers := doReq(t, c, http.MethodGet, srv.URL+"/api/federation/peers", "")
	check(t, status == http.StatusOK && strings.Contains(body, `"peers":[]`) && strings.Contains(body, `"count":0`), "empty list = %d %s", status, body)
	check(t, headers.Get("Content-Type") == "application/json" && headers.Get("Cache-Control") == "no-store", "headers = %v", headers)
	token := "api-super-secret-token"
	status, body, _ = doReq(t, c, http.MethodPost, srv.URL+"/api/federation/peers", `{"name":"edge-1","baseURL":"https://peer.example/","authToken":"`+token+`","tags":["prod"]}`)
	check(t, status == http.StatusCreated && !strings.Contains(body, token) && !strings.Contains(body, "authToken") && strings.Contains(body, `"hasToken":true`), "create = %d %s", status, body)
	var created PeerView
	noErr(t, json.Unmarshal([]byte(body), &created))
	check(t, created.ID != "", "created peer has no id")
	itemPath := srv.URL + "/api/federation/peers/" + created.ID
	status, body, _ = doReq(t, c, http.MethodGet, srv.URL+"/api/federation/peers", "")
	check(t, status == http.StatusOK && strings.Contains(body, `"count":1`) && !strings.Contains(body, token) && !strings.Contains(body, "authToken"), "list = %d %s", status, body)
	status, body, _ = doReq(t, c, http.MethodGet, itemPath, "")
	check(t, status == http.StatusOK && !strings.Contains(body, token) && strings.Contains(body, `"hasToken":true`), "get = %d %s", status, body)
	status, body, _ = doReq(t, c, http.MethodPut, itemPath, `{"name":"edge-renamed","tags":["prod","blue"]}`)
	check(t, status == http.StatusOK && !strings.Contains(body, token) && strings.Contains(body, `"edge-renamed"`) && strings.Contains(body, `"hasToken":true`), "update = %d %s", status, body)
	creds, err := s.GetCredentials(context.Background(), created.ID)
	check(t, err == nil && creds.AuthToken == token, "token after update = %+v, %v", creds, err)
	status, body, _ = doReq(t, c, http.MethodPut, itemPath, `{"authToken":""}`)
	check(t, status == http.StatusOK && !strings.Contains(body, token) && strings.Contains(body, `"hasToken":false`), "clear token = %d %s", status, body)
	creds, err = s.GetCredentials(context.Background(), created.ID)
	check(t, err == nil && creds.AuthToken == "", "token after clear = %+v, %v", creds, err)
	status, body, _ = doReq(t, c, http.MethodPost, srv.URL+"/api/federation/peers", `{"name":"edge-renamed","baseURL":"https://other.example"}`)
	check(t, status == http.StatusConflict && !strings.Contains(body, token), "duplicate name = %d %s", status, body)
	status, body, _ = doReq(t, c, http.MethodPost, srv.URL+"/api/federation/peers", `{"name":"other","baseURL":"https://peer.example"}`)
	check(t, status == http.StatusConflict && !strings.Contains(body, token), "duplicate baseURL = %d %s", status, body)
	status, body, _ = doReq(t, c, http.MethodDelete, itemPath, "")
	check(t, status == http.StatusNoContent && body == "", "delete = %d %s", status, body)
	status, _, _ = doReq(t, c, http.MethodGet, itemPath, "")
	check(t, status == http.StatusNotFound, "get after delete = %d", status)
	status, _, _ = doReq(t, c, http.MethodDelete, itemPath, "")
	check(t, status == http.StatusNotFound, "delete missing = %d", status)
}

func TestAPIErrorsAndLimits(t *testing.T) {
	s := mustStore(t, StoreOptions{Now: func() time.Time { return testNow() }})
	srv := newAPIServer(t, NewAPI(APIOptions{Store: s}))
	c := srv.Client()
	token := "leaky-secret-token"
	cases := []struct {
		name, method, path, body string
		want                     int
	}{
		{"malformed JSON", http.MethodPost, "/api/federation/peers", "{", http.StatusBadRequest},
		{"unknown field", http.MethodPost, "/api/federation/peers", `{"name":"a","baseURL":"https://a.example","extra":1}`, http.StatusBadRequest},
		{"trailing JSON", http.MethodPost, "/api/federation/peers", `{"name":"a","baseURL":"https://a.example"}{"x":1}`, http.StatusBadRequest},
		{"empty body", http.MethodPost, "/api/federation/peers", "", http.StatusBadRequest},
		{"bad URL non-echo", http.MethodPost, "/api/federation/peers", `{"name":"a","baseURL":"http://evil.example/?token=` + token + `","authToken":"` + token + `"}`, http.StatusBadRequest},
		{"control name", http.MethodPost, "/api/federation/peers", `{"name":"bad\u0001name","baseURL":"https://a.example"}`, http.StatusBadRequest},
		{"control token", http.MethodPost, "/api/federation/peers", `{"name":"a","baseURL":"https://a.example","authToken":"bad\u0002token"}`, http.StatusBadRequest},
		{"too large", http.MethodPost, "/api/federation/peers", `{"name":"` + strings.Repeat("a", int(maxBodyBytes)) + `","baseURL":"https://a.example"}`, http.StatusRequestEntityTooLarge},
		{"method collection", http.MethodPatch, "/api/federation/peers", "", http.StatusMethodNotAllowed},
		{"method item", http.MethodPost, "/api/federation/peers/some-id", "{}", http.StatusMethodNotAllowed},
		{"method overview", http.MethodPost, "/api/federation/overview", "", http.StatusMethodNotAllowed},
		{"missing get", http.MethodGet, "/api/federation/peers/missing", "", http.StatusNotFound},
		{"missing put", http.MethodPut, "/api/federation/peers/missing", `{}`, http.StatusNotFound},
		{"missing delete", http.MethodDelete, "/api/federation/peers/missing", "", http.StatusNotFound},
		{"extra path", http.MethodGet, "/api/federation/peers/a/b", "", http.StatusNotFound},
		{"unknown path", http.MethodGet, "/api/federation/unknown", "", http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, body, _ := doReq(t, c, tc.method, srv.URL+tc.path, tc.body)
			check(t, status == tc.want, "status = %d, want %d; body=%s", status, tc.want, body)
			check(t, !strings.Contains(body, token) && !strings.Contains(body, "evil.example") && !strings.Contains(body, "bad"), "response echoed input: %s", body)
		})
	}
	p := mustCreate(t, s, CreatePeerInput{Name: "valid", BaseURL: "https://valid.example"})
	status, body, _ := doReq(t, c, http.MethodPut, srv.URL+"/api/federation/peers/"+p.ID, `{"unknown":true}`)
	check(t, status == http.StatusBadRequest && !strings.Contains(body, "unknown"), "invalid update = %d %s", status, body)
}

func TestAPINilStoreAndStoreErrors(t *testing.T) {
	srv := newAPIServer(t, NewAPI(APIOptions{}))
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/federation/peers", ""},
		{http.MethodPost, "/api/federation/peers", `{"name":"a","baseURL":"https://a.example"}`},
		{http.MethodGet, "/api/federation/overview", ""},
		{http.MethodDelete, "/api/federation/peers/x", ""},
	} {
		status, body, _ := doReq(t, srv.Client(), tc.method, srv.URL+tc.path, tc.body)
		check(t, status == http.StatusServiceUnavailable && strings.Contains(body, "unavailable"), "nil store %s %s = %d %s", tc.method, tc.path, status, body)
	}
	var nilAPI *API
	nilAPI.Register(http.NewServeMux())
	nilAPI.Register(nil)
	rec := httptest.NewRecorder()
	nilAPI.handle(rec, httptest.NewRequest(http.MethodGet, "/api/federation/peers", nil))
	check(t, rec.Code == http.StatusServiceUnavailable, "nil API handle = %d", rec.Code)
	closed, err := OpenStore(":memory:", StoreOptions{})
	noErr(t, err)
	noErr(t, closed.Close())
	closedSrv := newAPIServer(t, NewAPI(APIOptions{Store: closed}))
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/federation/peers", ""},
		{http.MethodPost, "/api/federation/peers", `{"name":"a","baseURL":"https://a.example"}`},
		{http.MethodGet, "/api/federation/overview", ""},
		{http.MethodDelete, "/api/federation/peers/x", ""},
	} {
		status, body, _ := doReq(t, closedSrv.Client(), tc.method, closedSrv.URL+tc.path, tc.body)
		check(t, status == http.StatusInternalServerError, "closed store %s %s = %d %s", tc.method, tc.path, status, body)
	}
}

func TestAPIOverview(t *testing.T) {
	mock := newMockPeer(t, peerCfg{health: `{"status":"healthy"}`, nodes: `[{"status":"online"}]`, alerts: `{"alerts":[]}`, wantAuth: "Bearer " + testSecret})
	s := mustStore(t, StoreOptions{Now: func() time.Time { return testNow() }})
	mustCreate(t, s, CreatePeerInput{Name: "alpha", BaseURL: mock.URL, AuthToken: testSecret})
	srv := newAPIServer(t, NewAPI(APIOptions{Store: s}))
	status, body, _ := doReq(t, srv.Client(), http.MethodGet, srv.URL+"/api/federation/overview", "")
	check(t, status == http.StatusOK && strings.Contains(body, `"totalPeers":1`) && strings.Contains(body, `"status":"online"`) && !strings.Contains(body, testSecret), "overview = %d %s", status, body)
}
