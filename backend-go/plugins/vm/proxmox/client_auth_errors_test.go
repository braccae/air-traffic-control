package proxmox_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"air-traffic-control/backend/plugins/vm/proxmox"
)

// roundTripFunc adapts a function into an http.RoundTripper so a test can fail
// a request before any socket is opened.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestClient_LoginTransportErrorIsWrapped(t *testing.T) {
	c := proxmox.NewClient(proxmox.Config{
		Host:     "https://pve.example:8006",
		Password: "hunter2",
		HTTPClient: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("dial tcp 10.0.0.1:8006: connection refused")
		})},
	})

	_, err := c.Version(context.Background())
	if err == nil || !strings.Contains(err.Error(), "proxmox login request failed") {
		t.Fatalf("expected the wrapped login transport error, got %v", err)
	}
	if !strings.Contains(err.Error(), "connection refused") {
		t.Errorf("expected the underlying transport error to be preserved, got %v", err)
	}
}

func TestClientDoesNotFollowRedirect(t *testing.T) {
	var bHits int
	var bAuth string
	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bHits++
		if auth := r.Header.Get("Authorization"); auth != "" {
			bAuth = auth
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srvB.Close()

	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, srvB.URL+"/leak", http.StatusFound)
	}))
	defer srvA.Close()

	c := proxmox.NewClient(proxmox.Config{
		Host:        srvA.URL,
		TokenID:     "root@pam!atc",
		TokenSecret: "secret",
		Insecure:    true,
	})
	_, err := c.Version(context.Background())
	if err == nil {
		t.Fatal("expected an error for the redirect response, got nil")
	}
	if !strings.Contains(err.Error(), "HTTP 302") {
		t.Errorf("expected error to contain HTTP 302, got %v", err)
	}
	if strings.Contains(err.Error(), "secret") {
		t.Errorf("expected error not to contain the token secret, got %v", err)
	}
	if bHits != 0 {
		t.Errorf("expected redirect target to receive 0 requests, got %d", bHits)
	}
	if bAuth != "" {
		t.Errorf("expected redirect target to receive no Authorization header, got %q", bAuth)
	}
}

func TestClient_PasswordAuthPostSendsCSRF(t *testing.T) {
	var gotCookie, gotCSRF string
	mux := http.NewServeMux()
	mux.HandleFunc("/api2/json/access/ticket", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
			"ticket": "PVE-TICKET", "CSRFPreventionToken": "CSRF-XYZ",
		}})
	})
	mux.HandleFunc("/api2/json/nodes/pve/qemu/100/status/start", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		gotCookie = r.Header.Get("Cookie")
		gotCSRF = r.Header.Get("CSRFPreventionToken")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": "UPID:pve:start"})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := proxmox.NewClient(proxmox.Config{Host: srv.URL, User: "root@pam", Password: "hunter2"})
	if _, err := c.LifecycleAction(context.Background(), "qemu", "pve", 100, "start", nil); err != nil {
		t.Fatalf("LifecycleAction: %v", err)
	}
	if gotCookie != "PVEAuthCookie=PVE-TICKET" {
		t.Errorf("expected ticket cookie, got %q", gotCookie)
	}
	if gotCSRF != "CSRF-XYZ" {
		t.Errorf("expected the CSRF token on a POST, got %q", gotCSRF)
	}
}
