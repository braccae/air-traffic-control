package tailscale

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

func TestNewTailscaleAPIClientDefaults(t *testing.T) {
	orig := tailscaleAPIBaseURL
	tailscaleAPIBaseURL = "https://api.example.test/api/v2/"
	t.Cleanup(func() { tailscaleAPIBaseURL = orig })

	c := newTailscaleAPIClient("  secret-key  ", "   ")
	if c.apiKey != "secret-key" {
		t.Fatalf("apiKey = %q", c.apiKey)
	}
	if c.tailnet != "-" {
		t.Fatalf("tailnet = %q, want the default %q", c.tailnet, "-")
	}
	if c.baseURL != "https://api.example.test/api/v2" {
		t.Fatalf("baseURL = %q, want the trimmed seam URL", c.baseURL)
	}
	if c.http == nil || c.http.Timeout <= 0 {
		t.Fatalf("http client = %+v, want a bounded client", c.http)
	}
	if c.http.CheckRedirect == nil {
		t.Fatal("http client has no CheckRedirect")
	}
	if err := c.http.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("CheckRedirect() = %v, want http.ErrUseLastResponse", err)
	}

	if c := newTailscaleAPIClient("k", " my-tailnet "); c.tailnet != "my-tailnet" {
		t.Fatalf("tailnet = %q", c.tailnet)
	}
}

func TestTailscaleAPIClientDoesNotFollowRedirect(t *testing.T) {
	var mu sync.Mutex
	var targetHits int
	var targetAuth []string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		targetHits++
		targetAuth = append(targetAuth, r.Header.Get("Authorization"))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/leaked", http.StatusFound)
	}))
	defer redirector.Close()

	c := newTailscaleAPIClient("secret-key", "my-tailnet")
	c.baseURL = redirector.URL

	_, err := c.do(context.Background(), http.MethodGet, "/api/v2/tailnet/x/devices", nil)
	if err == nil {
		t.Fatal("do succeeded on a redirect response, want an HTTP 302 error")
	}
	if !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("error = %q, want it to contain %q", err, "HTTP 302")
	}

	mu.Lock()
	defer mu.Unlock()
	if targetHits != 0 {
		t.Fatalf("redirect target was contacted %d time(s), want 0", targetHits)
	}
	if len(targetAuth) != 0 {
		t.Fatalf("redirect target received Authorization headers: %q", targetAuth)
	}
}

func TestTailscaleAPIClientDoRequestErrors(t *testing.T) {
	ctx := context.Background()

	// Invalid base URL: the request cannot even be built.
	c := &tailscaleAPIClient{baseURL: "://bad", http: http.DefaultClient}
	if _, err := c.do(ctx, http.MethodGet, "/x", nil); err == nil {
		t.Fatal("do succeeded with an invalid base URL")
	}

	// Unmarshalable body.
	c = &tailscaleAPIClient{baseURL: "http://example.invalid", http: http.DefaultClient}
	if _, err := c.do(ctx, http.MethodPost, "/x", map[string]any{"bad": make(chan int)}); err == nil {
		t.Fatal("do succeeded with an unmarshalable body")
	}

	// Transport failure.
	c = &tailscaleAPIClient{
		baseURL: "http://example.invalid",
		http:    &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("transport boom") })},
	}
	if _, err := c.do(ctx, http.MethodGet, "/x", nil); err == nil || !strings.Contains(err.Error(), "transport boom") {
		t.Fatalf("do transport error = %v", err)
	}

	// Response body read failure.
	c = &tailscaleAPIClient{
		baseURL: "http://example.invalid",
		http: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(failingReader{})}, nil
		})},
	}
	if _, err := c.do(ctx, http.MethodGet, "/x", nil); err == nil {
		t.Fatal("do succeeded although the response body could not be read")
	}
}

func TestTailscaleAPIClientDoStatusErrors(t *testing.T) {
	cases := []struct {
		name string
		code int
		body string
		want string
	}{
		{"json message", http.StatusUnauthorized, `{"message":"denied by control"}`, "denied by control"},
		{"plain text", http.StatusBadGateway, "upstream exploded", "upstream exploded"},
		{"empty body", http.StatusInternalServerError, "", http.StatusText(http.StatusInternalServerError)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.code)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()

			c := &tailscaleAPIClient{baseURL: srv.URL, http: srv.Client()}
			_, err := c.do(context.Background(), http.MethodGet, "/x", nil)
			if err == nil {
				t.Fatal("do succeeded on a non-2xx response")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q missing %q", err, tc.want)
			}
			if !strings.Contains(err.Error(), "HTTP ") {
				t.Fatalf("error %q does not carry the HTTP status", err)
			}
		})
	}
}

func TestTailscaleAPIClientDoSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()

	c := &tailscaleAPIClient{apiKey: "k", baseURL: srv.URL, http: srv.Client()}
	raw, err := c.do(context.Background(), http.MethodGet, "/x", nil)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	if string(raw) != `{"ok":true}` {
		t.Fatalf("raw = %q", raw)
	}
}

func TestListDevicesReportsDecodeFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "not-json")
	}))
	defer srv.Close()

	c := &tailscaleAPIClient{tailnet: "-", baseURL: srv.URL, http: srv.Client()}
	if _, err := c.listDevices(context.Background()); err == nil || !strings.Contains(err.Error(), "decode tailscale devices") {
		t.Fatalf("listDevices error = %v", err)
	}
}

func TestCleanupStaleDevicesReportsDeleteAndRenameFailures(t *testing.T) {
	var mu sync.Mutex
	var renameAttempts int
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v2/tailnet/-/devices", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"devices": []map[string]any{
				{"id": "n1", "name": "atc.tailnet.ts.net", "hostname": "atc", "connectedToControl": true},
				{"id": "n2", "name": "atc.tailnet.ts.net", "hostname": "atc", "connectedToControl": false},
			},
		})
	})
	mux.HandleFunc("/api/v2/device/", func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodDelete:
			http.Error(w, `{"message":"delete refused"}`, http.StatusBadRequest)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/name"):
			mu.Lock()
			renameAttempts++
			mu.Unlock()
			http.Error(w, `{"message":"rename refused"}`, http.StatusBadRequest)
		default:
			http.Error(w, "unexpected", http.StatusBadRequest)
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	client := &tailscaleAPIClient{apiKey: "k", tailnet: "-", baseURL: srv.URL + "/api/v2", http: srv.Client()}
	result, err := cleanupStaleDevices(context.Background(), client, "atc", "n1", "atc-1")
	if err != nil {
		t.Fatalf("cleanupStaleDevices: %v", err)
	}
	if len(result.Deleted) != 0 || result.Renamed {
		t.Fatalf("result claims changes that failed: %+v", result)
	}
	if len(result.Skipped) != 2 {
		t.Fatalf("Skipped = %+v, want the failed delete and rename", result.Skipped)
	}
	for _, ref := range result.Skipped {
		if ref.Reason == "" {
			t.Fatalf("skipped ref without a reason: %+v", ref)
		}
	}
	if !strings.Contains(result.Skipped[1].Reason, "rename failed") {
		t.Fatalf("rename failure reason = %q", result.Skipped[1].Reason)
	}
	if result.Message != "no stale devices found; nothing changed" {
		t.Fatalf("Message = %q", result.Message)
	}
	mu.Lock()
	defer mu.Unlock()
	if renameAttempts != 1 {
		t.Fatalf("rename attempts = %d, want 1", renameAttempts)
	}
}

func TestCleanupStaleDevicesMessagesForDeletedAndRenamed(t *testing.T) {
	t.Run("deleted only", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/api/v2/tailnet/-/devices", func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"devices": []map[string]any{
					{"id": "n2", "name": "atc.tailnet.ts.net", "hostname": "atc", "connectedToControl": false},
				},
			})
		})
		mux.HandleFunc("/api/v2/device/n2", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
		srv := httptest.NewServer(mux)
		defer srv.Close()

		client := &tailscaleAPIClient{apiKey: "k", tailnet: "-", baseURL: srv.URL + "/api/v2", http: srv.Client()}
		result, err := cleanupStaleDevices(context.Background(), client, "atc", "n1", "atc")
		if err != nil {
			t.Fatalf("cleanupStaleDevices: %v", err)
		}
		if len(result.Deleted) != 1 || result.Renamed {
			t.Fatalf("result = %+v", result)
		}
		if !strings.Contains(result.Message, "kept its current name") {
			t.Fatalf("Message = %q", result.Message)
		}
	})

	t.Run("renamed only", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/api/v2/tailnet/-/devices", func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"devices": []map[string]any{}})
		})
		mux.HandleFunc("/api/v2/device/n1/name", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
		srv := httptest.NewServer(mux)
		defer srv.Close()

		client := &tailscaleAPIClient{apiKey: "k", tailnet: "-", baseURL: srv.URL + "/api/v2", http: srv.Client()}
		result, err := cleanupStaleDevices(context.Background(), client, "atc", "n1", "atc-1")
		if err != nil {
			t.Fatalf("cleanupStaleDevices: %v", err)
		}
		if !result.Renamed || result.CurrentName != "atc" {
			t.Fatalf("result = %+v", result)
		}
		if result.Message != "renamed this node to atc" {
			t.Fatalf("Message = %q", result.Message)
		}
	})
}

func TestCleanupDevicesEndToEndOverHostSocket(t *testing.T) {
	fakeTailscaleCLI(t, "printf '%s\\n' '"+fakeHostStatusJSON+"'")
	p := hostSocketPlugin(t)
	store := plugin.GlobalSettingsStore()
	if store == nil {
		t.Fatal("no global settings store")
	}
	if err := store.Save(SettingsPageID, map[string]any{
		FieldAPIKey:  "test-key",
		FieldTailnet: "my-tailnet",
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	var mu sync.Mutex
	var deleted, renamed []string
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v2/tailnet/my-tailnet/devices", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-key" {
			http.Error(w, `{"message":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"devices": []map[string]any{
				{"id": "n1", "name": "atc-1.tailnet.ts.net", "hostname": "atc", "connectedToControl": true},
				{"id": "n2", "name": "atc.tailnet.ts.net", "hostname": "atc", "connectedToControl": false},
				{"id": "n3", "name": "atc.tailnet.ts.net", "hostname": "atc", "connectedToControl": true},
			},
		})
	})
	mux.HandleFunc("/api/v2/device/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v2/device/n2":
			deleted = append(deleted, "n2")
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/device/n1/name":
			var body struct {
				Name string `json:"name"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			renamed = append(renamed, body.Name)
			w.WriteHeader(http.StatusOK)
		default:
			http.Error(w, `{"message":"unexpected"}`, http.StatusBadRequest)
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	orig := tailscaleAPIBaseURL
	tailscaleAPIBaseURL = srv.URL + "/api/v2"
	t.Cleanup(func() { tailscaleAPIBaseURL = orig })

	result, err := p.CleanupDevices(context.Background())
	if err != nil {
		t.Fatalf("CleanupDevices: %v", err)
	}
	if result.Requested != "atc" || result.CurrentNodeID != "n1" {
		t.Fatalf("result identity = %+v", result)
	}
	if !result.Renamed || result.CurrentName != "atc" {
		t.Fatalf("rename result = %+v", result)
	}
	if len(result.Deleted) != 1 || result.Deleted[0].ID != "n2" {
		t.Fatalf("Deleted = %+v", result.Deleted)
	}
	if len(result.Skipped) != 1 || result.Skipped[0].ID != "n3" {
		t.Fatalf("Skipped = %+v", result.Skipped)
	}
	if !strings.Contains(result.Message, "removed 1 stale device(s) and renamed") {
		t.Fatalf("Message = %q", result.Message)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(deleted) != 1 || deleted[0] != "n2" {
		t.Fatalf("deleted = %v", deleted)
	}
	if len(renamed) != 1 || renamed[0] != "atc" {
		t.Fatalf("renamed = %v", renamed)
	}
}

func TestCleanupDevicesRequiresAPIKeyAndIdentity(t *testing.T) {
	store := withSettingsStore(t)
	t.Setenv("TS_AUTHKEY", "")
	t.Setenv("TS_CONTROL_URL", "")

	p := New(WithStateDir(t.TempDir()))
	result, err := p.CleanupDevices(context.Background())
	if err == nil || !strings.Contains(err.Error(), "API key is not configured") {
		t.Fatalf("CleanupDevices error = %v", err)
	}
	if result.Requested == "" {
		t.Fatalf("result = %+v, want the requested hostname", result)
	}

	if err := store.Save(SettingsPageID, map[string]any{FieldAPIKey: "test-key", FieldProxyMode: "off"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if _, err := p.CleanupDevices(context.Background()); err == nil || !strings.Contains(err.Error(), "identity is unavailable") {
		t.Fatalf("CleanupDevices without a node identity = %v", err)
	}
}
