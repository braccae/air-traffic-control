package clusterapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFakeBinary(t *testing.T, name, script string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatalf("write fake %s: %v", name, err)
	}
	t.Setenv("PATH", dir)
}

func strPtr(s string) *string { return &s }

func TestTailscalePingValidation(t *testing.T) {
	api, _ := newTestAPI(t, Options{})

	if rec := serveAPI(api, http.MethodGet, "/api/tailscale/ping", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for GET, got %d", rec.Code)
	}
	for name, body := range map[string]string{
		"empty body":    "",
		"bad json":      `{"target":`,
		"blank target":  `{"target":"   "}`,
		"missing field": `{"other":"value"}`,
	} {
		rec := serveAPI(api, http.MethodPost, "/api/tailscale/ping", strings.NewReader(body))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: expected 400, got %d: %s", name, rec.Code, rec.Body.String())
		}
	}
}

func TestTailscalePingUsesTsnetWhenAvailable(t *testing.T) {
	api, _ := newTestAPI(t, Options{
		TsnetPing: func(ctx context.Context, target string) (string, bool, *string, error) {
			if target != "node-1" {
				t.Errorf("unexpected target %q", target)
			}
			return "pong", true, strPtr("9ms"), nil
		},
	})

	rec := serveAPI(api, http.MethodPost, "/api/tailscale/ping", strings.NewReader(`{"target":" node-1 "}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var res struct {
		Success  bool    `json:"success"`
		Target   string  `json:"target"`
		Output   string  `json:"output"`
		IsDirect bool    `json:"isDirect"`
		RTT      *string `json:"rtt"`
		Source   string  `json:"source"`
	}
	decodeBody(t, rec, &res)
	if !res.Success || res.Target != "node-1" || res.Output != "pong" || !res.IsDirect || res.Source != "tsnet" {
		t.Fatalf("unexpected tsnet ping response: %+v", res)
	}
	if res.RTT == nil || *res.RTT != "9ms" {
		t.Fatalf("unexpected rtt: %+v", res.RTT)
	}
}

func TestTailscalePingTsnetErrorIsReported(t *testing.T) {
	api, _ := newTestAPI(t, Options{
		TsnetPing: func(ctx context.Context, target string) (string, bool, *string, error) {
			return "", false, nil, errors.New("tsnet dial failed")
		},
	})

	rec := serveAPI(api, http.MethodPost, "/api/tailscale/ping", strings.NewReader(`{"target":"node-1"}`))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", rec.Code)
	}
	var res map[string]any
	decodeBody(t, rec, &res)
	if res["source"] != "tsnet" || res["error"] != "tsnet dial failed" {
		t.Fatalf("unexpected error response: %+v", res)
	}
}

func TestTailscalePingFallsBackToCLI(t *testing.T) {
	hostSocketErr := errors.New("ping requires host-socket mode")

	tests := []struct {
		name       string
		script     string
		wantCode   int
		wantDirect bool
		wantRTT    string
		wantErr    string
	}{
		{
			name:       "direct route",
			script:     `echo "pong from node-1 (100.64.0.1) via 192.168.1.5:41641 in 12ms"`,
			wantCode:   http.StatusOK,
			wantDirect: true,
			wantRTT:    "12ms",
		},
		{
			name:       "derp relay",
			script:     `echo "pong from node-1 (100.64.0.1) via DERP(nyc) in 42ms"`,
			wantCode:   http.StatusOK,
			wantDirect: false,
			wantRTT:    "42ms",
		},
		{
			name:     "command failure",
			script:   `echo "tailscale: failed to connect"; exit 1`,
			wantCode: http.StatusInternalServerError,
			wantErr:  "tailscale: failed to connect",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			writeFakeBinary(t, "tailscale", tc.script)
			api, _ := newTestAPI(t, Options{
				TsnetPing: func(ctx context.Context, target string) (string, bool, *string, error) {
					return "", false, nil, hostSocketErr
				},
			})

			rec := serveAPI(api, http.MethodPost, "/api/tailscale/ping", strings.NewReader(`{"target":"node-1"}`))
			if rec.Code != tc.wantCode {
				t.Fatalf("expected %d, got %d: %s", tc.wantCode, rec.Code, rec.Body.String())
			}
			var res struct {
				Success  bool    `json:"success"`
				Output   string  `json:"output"`
				IsDirect bool    `json:"isDirect"`
				RTT      *string `json:"rtt"`
				Error    string  `json:"error"`
			}
			decodeBody(t, rec, &res)
			if tc.wantCode != http.StatusOK {
				if res.Error != tc.wantErr {
					t.Fatalf("expected error %q, got %q", tc.wantErr, res.Error)
				}
				return
			}
			if !res.Success || res.IsDirect != tc.wantDirect {
				t.Fatalf("unexpected ping result: %+v", res)
			}
			if res.RTT == nil || *res.RTT != tc.wantRTT {
				t.Fatalf("expected rtt %q, got %+v", tc.wantRTT, res.RTT)
			}
		})
	}
}

func TestTailscalePingMissingCLI(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	api, _ := newTestAPI(t, Options{
		TsnetPing: func(ctx context.Context, target string) (string, bool, *string, error) {
			return "", false, nil, errors.New("host-socket mode unavailable")
		},
	})

	rec := serveAPI(api, http.MethodPost, "/api/tailscale/ping", strings.NewReader(`{"target":"node-1"}`))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", rec.Code)
	}
	var res map[string]any
	decodeBody(t, rec, &res)
	if res["success"] != false || res["target"] != "node-1" {
		t.Fatalf("unexpected response: %+v", res)
	}
	if _, ok := res["error"].(string); !ok {
		t.Fatalf("expected string error field, got %+v", res["error"])
	}
}

func TestTailscalePingResponseIsJSON(t *testing.T) {
	api, _ := newTestAPI(t, Options{
		TsnetPing: func(ctx context.Context, target string) (string, bool, *string, error) {
			return "pong", false, nil, nil
		},
	})
	rec := serveAPI(api, http.MethodPost, "/api/tailscale/ping", strings.NewReader(`{"target":"node-1"}`))
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("expected JSON content type, got %q", ct)
	}
	var raw map[string]json.RawMessage
	decodeBody(t, rec, &raw)
	if _, ok := raw["rtt"]; !ok {
		t.Fatalf("expected rtt key (possibly null): %+v", raw)
	}
}
