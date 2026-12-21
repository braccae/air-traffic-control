package nodeapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/nodeapi"
	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/connection/winrm"
)

type fakeWinRMRunner struct {
	output string
	err    error
	run    func(ctx context.Context, cmd string) (string, error)
	script string
}

func (f *fakeWinRMRunner) RunCommand(ctx context.Context, cmd string) (string, error) {
	f.script = cmd
	if f.run != nil {
		return f.run(ctx, cmd)
	}
	return f.output, f.err
}

func winrmTestRequest(t *testing.T, handler http.HandlerFunc, method, body string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, "/api/winrm/test", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler(rec, req)
	var decoded map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return rec, decoded
}

func TestWinRMTestHandlerRejectsInvalidRequests(t *testing.T) {
	handler := nodeapi.NewWinRMTestHandler(nil)

	rec, data := winrmTestRequest(t, handler, http.MethodGet, "")
	if rec.Code != http.StatusMethodNotAllowed || data["success"] != false {
		t.Fatalf("GET: %d %+v", rec.Code, data)
	}

	rec, data = winrmTestRequest(t, handler, http.MethodPost, "{")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed json: %d %+v", rec.Code, data)
	}

	rec, data = winrmTestRequest(t, handler, http.MethodPost, `{"user":"Administrator"}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(data["error"].(string), "host is required") {
		t.Fatalf("missing host: %d %+v", rec.Code, data)
	}

	rec, data = winrmTestRequest(t, handler, http.MethodPost, `{"host":"192.0.2.10"}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(data["error"].(string), "user is required") {
		t.Fatalf("missing user: %d %+v", rec.Code, data)
	}
}

func TestWinRMTestHandlerRunsIdentityScript(t *testing.T) {
	var got plugin.HostFacts
	runner := &fakeWinRMRunner{output: "host=WIN-SERVER-01\r\nuser=WIN-SERVER-01\\Administrator\r\n"}
	handler := nodeapi.NewWinRMTestHandler(func(h plugin.HostFacts) (plugin.Runner, error) {
		got = h
		return runner, nil
	})

	rec, data := winrmTestRequest(t, handler, http.MethodPost, `{
		"host":" 192.0.2.10 ",
		"port":5985,
		"https":false,
		"transport":"negotiate",
		"user":" Administrator ",
		"vaultSecretId":"win_admin_password"
	}`)
	if rec.Code != http.StatusOK || data["success"] != true {
		t.Fatalf("POST /api/winrm/test = %d %+v", rec.Code, data)
	}
	if got.HostRoute != "192.0.2.10" {
		t.Errorf("HostRoute = %q", got.HostRoute)
	}
	wantOverrides := map[string]string{
		winrm.OverrideUser:        "Administrator",
		winrm.OverrideWinRMPort:   "5985",
		winrm.OverrideWinRMHTTPS:  "false",
		winrm.OverrideWinRMType:   winrm.AuthNTLM,
		winrm.OverrideVaultSecret: "win_admin_password",
		"timeout":                 "15s",
	}
	for key, want := range wantOverrides {
		if got.Overrides[key] != want {
			t.Errorf("override %q = %q, want %q", key, got.Overrides[key], want)
		}
	}
	if !strings.Contains(runner.script, "COMPUTERNAME") || !strings.Contains(runner.script, "whoami") {
		t.Errorf("identity script = %q", runner.script)
	}
	output, _ := data["output"].(string)
	if !strings.Contains(output, "WIN-SERVER-01") || !strings.Contains(output, `WIN-SERVER-01\Administrator`) {
		t.Errorf("output = %q, want the remote identity report", output)
	}
	if _, ok := data["latencyMs"]; !ok {
		t.Errorf("latencyMs missing from %+v", data)
	}
	if _, ok := data["vaultSecretId"]; ok {
		t.Errorf("response must not echo the vault reference: %+v", data)
	}
	if strings.Contains(rec.Body.String(), "win_admin_password") {
		t.Errorf("response leaked the vault reference: %s", rec.Body.String())
	}
}

func TestWinRMTestHandlerNormalizesPortAndTransport(t *testing.T) {
	tests := []struct {
		name          string
		body          string
		wantPort      int
		wantTransport string
		wantType      string
		wantTimeout   string
	}{
		{
			name:          "http default port",
			body:          `{"host":"192.0.2.10","user":"Administrator","port":70000}`,
			wantPort:      5985,
			wantTransport: "",
			wantType:      "",
			wantTimeout:   "15s",
		},
		{
			name:          "https default port",
			body:          `{"host":"192.0.2.10","user":"Administrator","https":true,"port":-1}`,
			wantPort:      5986,
			wantTransport: "",
			wantType:      "",
			wantTimeout:   "15s",
		},
		{
			name:          "explicit port kept",
			body:          `{"host":"192.0.2.10","user":"Administrator","port":6000}`,
			wantPort:      6000,
			wantTransport: "",
			wantType:      "",
			wantTimeout:   "15s",
		},
		{
			name:          "basic alias",
			body:          `{"host":"192.0.2.10","user":"Administrator","transport":"Basic"}`,
			wantPort:      5985,
			wantTransport: winrm.AuthBasic,
			wantType:      winrm.AuthBasic,
			wantTimeout:   "15s",
		},
		{
			name:          "kerberos alias",
			body:          `{"host":"192.0.2.10","user":"Administrator","transport":"krb5"}`,
			wantPort:      5985,
			wantTransport: winrm.AuthKerberos,
			wantType:      winrm.AuthKerberos,
			wantTimeout:   "15s",
		},
		{
			name:          "unknown transport defers to the plugin default",
			body:          `{"host":"192.0.2.10","user":"Administrator","transport":"carrier-pigeon"}`,
			wantPort:      5985,
			wantTransport: "",
			wantType:      "",
			wantTimeout:   "15s",
		},
		{
			name:          "short timeout clamped",
			body:          `{"host":"192.0.2.10","user":"Administrator","timeoutMs":100}`,
			wantPort:      5985,
			wantTransport: "",
			wantType:      "",
			wantTimeout:   "1s",
		},
		{
			name:          "long timeout clamped",
			body:          `{"host":"192.0.2.10","user":"Administrator","timeoutMs":120000}`,
			wantPort:      5985,
			wantTransport: "",
			wantType:      "",
			wantTimeout:   "1m0s",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got plugin.HostFacts
			handler := nodeapi.NewWinRMTestHandler(func(h plugin.HostFacts) (plugin.Runner, error) {
				got = h
				return &fakeWinRMRunner{output: "host=WIN-SERVER-01\r\nuser=WIN-SERVER-01\\Administrator"}, nil
			})
			rec, data := winrmTestRequest(t, handler, http.MethodPost, tt.body)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d %+v", rec.Code, data)
			}
			if port, _ := data["port"].(float64); int(port) != tt.wantPort {
				t.Errorf("response port = %v, want %d", data["port"], tt.wantPort)
			}
			if got.Overrides[winrm.OverrideWinRMPort] != strconv.Itoa(tt.wantPort) {
				t.Errorf("port override = %q, want %d", got.Overrides[winrm.OverrideWinRMPort], tt.wantPort)
			}
			if tt.wantTransport == "" {
				if _, ok := got.Overrides[winrm.OverrideWinRMType]; ok {
					t.Errorf("unknown transport must not be forwarded: %v", got.Overrides)
				}
				if data["transport"] != "" {
					t.Errorf("response transport = %v, want empty", data["transport"])
				}
			} else {
				if got.Overrides[winrm.OverrideWinRMType] != tt.wantType {
					t.Errorf("transport override = %q, want %q", got.Overrides[winrm.OverrideWinRMType], tt.wantType)
				}
				if data["transport"] != tt.wantTransport {
					t.Errorf("response transport = %v, want %q", data["transport"], tt.wantTransport)
				}
			}
			if got.Overrides["timeout"] != tt.wantTimeout {
				t.Errorf("timeout override = %q, want %q", got.Overrides["timeout"], tt.wantTimeout)
			}
		})
	}
}

func TestWinRMTestHandlerReportsFactoryError(t *testing.T) {
	handler := nodeapi.NewWinRMTestHandler(func(h plugin.HostFacts) (plugin.Runner, error) {
		return nil, errors.New(`vault secret "win_admin_password" could not be resolved`)
	})
	rec, data := winrmTestRequest(t, handler, http.MethodPost, `{"host":"192.0.2.10","user":"Administrator"}`)
	if rec.Code != http.StatusBadGateway || data["success"] != false {
		t.Fatalf("factory error: %d %+v", rec.Code, data)
	}
	if data["error"] != `vault secret "win_admin_password" could not be resolved` {
		t.Errorf("error = %v, want the exact factory error", data["error"])
	}
}

func TestWinRMTestHandlerReportsCommandError(t *testing.T) {
	runnerErr := errors.New("winrm command failed: dial tcp 192.0.2.10:5985: connect: connection refused")
	handler := nodeapi.NewWinRMTestHandler(func(h plugin.HostFacts) (plugin.Runner, error) {
		return &fakeWinRMRunner{err: runnerErr}, nil
	})
	rec, data := winrmTestRequest(t, handler, http.MethodPost, `{"host":"192.0.2.10","user":"Administrator"}`)
	if rec.Code != http.StatusBadGateway || data["success"] != false {
		t.Fatalf("command error: %d %+v", rec.Code, data)
	}
	if data["error"] != runnerErr.Error() {
		t.Errorf("error = %v, want the exact transport error", data["error"])
	}
}

func TestWinRMTestHandlerRequiresFactoryAndRunner(t *testing.T) {
	handler := nodeapi.NewWinRMTestHandler(nil)
	rec, data := winrmTestRequest(t, handler, http.MethodPost, `{"host":"192.0.2.10","user":"Administrator"}`)
	if rec.Code != http.StatusBadGateway || !strings.Contains(data["error"].(string), "factory is not configured") {
		t.Fatalf("nil factory: %d %+v", rec.Code, data)
	}

	handler = nodeapi.NewWinRMTestHandler(func(h plugin.HostFacts) (plugin.Runner, error) {
		return nil, nil
	})
	rec, data = winrmTestRequest(t, handler, http.MethodPost, `{"host":"192.0.2.10","user":"Administrator"}`)
	if rec.Code != http.StatusBadGateway || !strings.Contains(data["error"].(string), "runner is not configured") {
		t.Fatalf("nil runner: %d %+v", rec.Code, data)
	}
}

func TestWinRMTestHandlerBoundsCommandWithTimeout(t *testing.T) {
	var remaining time.Duration
	handler := nodeapi.NewWinRMTestHandler(func(h plugin.HostFacts) (plugin.Runner, error) {
		return &fakeWinRMRunner{run: func(ctx context.Context, _ string) (string, error) {
			if deadline, ok := ctx.Deadline(); ok {
				remaining = time.Until(deadline)
			}
			return "", errors.New("timed out")
		}}, nil
	})

	rec, data := winrmTestRequest(t, handler, http.MethodPost, `{"host":"192.0.2.10","user":"Administrator","timeoutMs":1000}`)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("timeout test: %d %+v", rec.Code, data)
	}
	if remaining <= 0 || remaining > 1100*time.Millisecond {
		t.Errorf("runner deadline = %v, want ~1s", remaining)
	}
}

func TestWinRMTestHandlerPropagatesRequestCancellation(t *testing.T) {
	var seen error
	handler := nodeapi.NewWinRMTestHandler(func(h plugin.HostFacts) (plugin.Runner, error) {
		return &fakeWinRMRunner{run: func(ctx context.Context, _ string) (string, error) {
			seen = ctx.Err()
			return "", seen
		}}, nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodPost, "/api/winrm/test", strings.NewReader(`{"host":"192.0.2.10","user":"Administrator"}`))
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()
	handler(rec, req)

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("canceled request: %d %s", rec.Code, rec.Body.String())
	}
	if !errors.Is(seen, context.Canceled) {
		t.Errorf("runner context error = %v, want context.Canceled", seen)
	}
}
