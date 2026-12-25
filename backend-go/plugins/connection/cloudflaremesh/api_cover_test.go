package cloudflaremesh

// Coverage tests for api.go: the do() encode/build/read/decode arms, redaction,
// apiError formatting and every typed wrapper's do-error and decode-error
// returns. Everything is offline: httptest loopback servers and direct
// injection through apiClient's own fields only.

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// roundTripFunc adapts a function into an http.RoundTripper so a test can inject
// transport-level faults through apiClient.http without any real network.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// errReader is a response body whose Read always fails.
type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("body read failed") }
func (errReader) Close() error             { return nil }

// withAPIServer points the Cloudflare API base at a loopback server running
// handler for the duration of the test.
func withAPIServer(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	withAPIBase(t, srv.URL)
}

func TestAPIClientDoInternalArms(t *testing.T) {
	ctx := context.Background()

	t.Run("nil client", func(t *testing.T) {
		var c *apiClient
		_, err := c.do(ctx, http.MethodGet, "/x", nil)
		if err == nil || !strings.Contains(err.Error(), "cloudflare api client is nil") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("unencodable body", func(t *testing.T) {
		c := newAPIClient("token", "acct")
		_, err := c.do(ctx, http.MethodPost, "/x", map[string]any{"bad": func() {}})
		if err == nil || !strings.Contains(err.Error(), "encode cloudflare api body") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("invalid method", func(t *testing.T) {
		c := newAPIClient("token", "acct")
		_, err := c.do(ctx, "BAD METHOD", "/x", nil)
		if err == nil || !strings.Contains(err.Error(), "build cloudflare api request") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("response body read failure", func(t *testing.T) {
		c := newAPIClient("token", "acct")
		c.http = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{},
				Body:       errReader{},
			}, nil
		})}
		_, err := c.do(ctx, http.MethodGet, "/x", nil)
		if err == nil || !strings.Contains(err.Error(), "read cloudflare api response") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("empty success body", func(t *testing.T) {
		withAPIServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		})
		c := newAPIClient("token", "acct")
		raw, err := c.do(ctx, http.MethodGet, "/x", nil)
		if err != nil {
			t.Fatalf("do: %v", err)
		}
		if raw != nil {
			t.Fatalf("raw = %q, want nil", raw)
		}
	})

	t.Run("undecodable success body", func(t *testing.T) {
		withAPIServer(t, func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, "not json")
		})
		c := newAPIClient("token", "acct")
		_, err := c.do(ctx, http.MethodGet, "/x", nil)
		if err == nil || !strings.Contains(err.Error(), "decode cloudflare api GET /x response") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestAPIClientRedactAndRedactError(t *testing.T) {
	var nilClient *apiClient
	if got := nilClient.redact("plain text"); got != "plain text" {
		t.Fatalf("nil client redact = %q", got)
	}
	if got := (&apiClient{token: "   "}).redact("plain text"); got != "plain text" {
		t.Fatalf("blank token redact = %q", got)
	}
	if got := (&apiClient{token: "secret"}).redact("a secret b"); got != "a •••••••• b" {
		t.Fatalf("token redact = %q", got)
	}

	c := newAPIClient("secret", "acct")
	if err := c.redactError(nil); err != nil {
		t.Fatalf("redactError(nil) = %v, want nil", err)
	}
	if err := c.redactError(errors.New("leaked secret")); err == nil || strings.Contains(err.Error(), "secret") || !strings.Contains(err.Error(), "••••••••") {
		t.Fatalf("redactError = %v", err)
	}
}

func TestAPIClientAPIErrorFormatting(t *testing.T) {
	c := newAPIClient("token", "acct")

	err := c.apiError(http.MethodGet, "/x", http.StatusBadRequest, apiEnvelope{Errors: []apiError{
		{Code: 1, Message: ""},
		{Code: 2, Message: "boom"},
	}}, nil)
	if err == nil || !strings.Contains(err.Error(), "boom (code 2)") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "(code 1)") || strings.Contains(err.Error(), "; ") {
		t.Fatalf("empty message was not skipped: %v", err)
	}

	err = c.apiError(http.MethodGet, "/x", http.StatusBadRequest, apiEnvelope{Errors: []apiError{
		{Code: 0, Message: "plain"},
	}}, nil)
	if err == nil || !strings.Contains(err.Error(), ": plain (HTTP 400)") {
		t.Fatalf("code-0 message = %v", err)
	}

	err = c.apiError(http.MethodGet, "/x", http.StatusInternalServerError, apiEnvelope{}, nil)
	if err == nil || !strings.Contains(err.Error(), "Internal Server Error") || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("status fallback = %v", err)
	}
}

// wrapperCall is one typed API wrapper invocation. decodes marks the wrappers
// that unmarshal the envelope result, so a bogus result must surface an error.
type wrapperCall struct {
	name    string
	decodes bool
	run     func() error
}

func apiWrapperCalls(c *apiClient) []wrapperCall {
	ctx := context.Background()
	nat := true
	return []wrapperCall{
		{"getMeshNode", true, func() error { _, err := c.getMeshNode(ctx, "node-1"); return err }},
		{"createMeshNode", true, func() error { _, err := c.createMeshNode(ctx, "web", true); return err }},
		{"updateMeshNode", true, func() error { _, err := c.updateMeshNode(ctx, "node-1", "web2"); return err }},
		{"deleteMeshNode", true, func() error { _, err := c.deleteMeshNode(ctx, "node-1"); return err }},
		{"meshNodeToken", true, func() error { _, err := c.meshNodeToken(ctx, "node-1"); return err }},
		{"listMeshNodeConnections", true, func() error { _, err := c.listMeshNodeConnections(ctx, "node-1"); return err }},
		{"getMeshNodeConfiguration", true, func() error { _, err := c.getMeshNodeConfiguration(ctx, "node-1"); return err }},
		{"updateMeshNodeConfiguration", true, func() error {
			_, err := c.updateMeshNodeConfiguration(ctx, "node-1", "local", &nat)
			return err
		}},
		{"failoverMeshNode", false, func() error { return c.failoverMeshNode(ctx, "node-1", "client-1") }},
		{"listRoutes", true, func() error { _, err := c.listRoutes(ctx); return err }},
		{"createRoute", true, func() error { _, err := c.createRoute(ctx, "10.0.0.0/24", "node-1", "staging", "vnet-1"); return err }},
		{"updateRoute", true, func() error { _, err := c.updateRoute(ctx, "route-1", "10.0.1.0/24", "updated", "vnet-2"); return err }},
		{"deleteRoute", false, func() error { return c.deleteRoute(ctx, "route-1") }},
		{"listHostnameRoutes", true, func() error { _, err := c.listHostnameRoutes(ctx); return err }},
		{"createHostnameRoute", true, func() error {
			_, err := c.createHostnameRoute(ctx, "wiki.internal.local", "node-1", "wiki", "exact")
			return err
		}},
		{"deleteHostnameRoute", false, func() error { return c.deleteHostnameRoute(ctx, "route-1") }},
	}
}

func TestAPIClientDoesNotFollowRedirect(t *testing.T) {
	const token = "redirect-secret-token"

	var targetHits atomic.Int32
	targetAuth := make(chan string, 1)
	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		select {
		case targetAuth <- r.Header.Get("Authorization"):
		default:
		}
		io.WriteString(w, envelopeJSON(map[string]any{"id": "should-not-be-reached"}))
	}))
	defer srvB.Close()

	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, srvB.URL+"/leak", http.StatusFound)
	}))
	defer srvA.Close()

	c := newAPIClient(token, "acct-123")
	c.baseURL = srvA.URL

	_, err := c.do(context.Background(), http.MethodGet, "/zones", nil)
	if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("err = %v, want an HTTP 302 error", err)
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("error leaked the token: %v", err)
	}
	if got := targetHits.Load(); got != 0 {
		t.Fatalf("redirect target was hit %d time(s), want 0", got)
	}
	select {
	case auth := <-targetAuth:
		t.Fatalf("redirect target received Authorization header %q", auth)
	default:
	}
}

func TestAPIClientWrapperDoErrorArms(t *testing.T) {
	withAPIServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		io.WriteString(w, `{"success":false,"errors":[{"code":1,"message":"boom"}]}`)
	})
	c := newAPIClient("token", "acct")

	for _, call := range apiWrapperCalls(c) {
		if err := call.run(); err == nil || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("%s: err = %v, want the API error", call.name, err)
		}
	}
}

func TestAPIClientWrapperDecodeErrorArms(t *testing.T) {
	withAPIServer(t, func(w http.ResponseWriter, r *http.Request) {
		result := any("unexpected shape")
		if strings.HasSuffix(r.URL.Path, "/token") {
			// meshNodeToken decodes into a string, so only a non-string fails.
			result = map[string]any{"unexpected": "object"}
		}
		io.WriteString(w, envelopeJSON(result))
	})
	c := newAPIClient("token", "acct")

	for _, call := range apiWrapperCalls(c) {
		err := call.run()
		if !call.decodes {
			if err != nil {
				t.Fatalf("%s: err = %v, want nil", call.name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "decode") {
			t.Fatalf("%s: err = %v, want a decode error", call.name, err)
		}
	}
}
