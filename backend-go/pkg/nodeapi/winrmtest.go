package nodeapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/connection/winrm"
)

// winrmTestRequest is the payload for POST /api/winrm/test. It lets the Add Node
// modal verify a Windows host over WinRM before a node is saved.
type winrmTestRequest struct {
	Host          string `json:"host"`
	Port          int    `json:"port"`
	HTTPS         bool   `json:"https"`
	Transport     string `json:"transport"`
	User          string `json:"user"`
	VaultSecretID string `json:"vaultSecretId"`
	TimeoutMs     int    `json:"timeoutMs"`
}

// winrmTestResponse reports the real result of a WinRM connection attempt.
// Output comes from the remote host, never synthesized.
type winrmTestResponse struct {
	Success   bool   `json:"success"`
	Host      string `json:"host"`
	Port      int    `json:"port"`
	User      string `json:"user"`
	Transport string `json:"transport"`
	HTTPS     bool   `json:"https"`
	Output    string `json:"output,omitempty"`
	LatencyMs int64  `json:"latencyMs"`
	Error     string `json:"error,omitempty"`
}

// WinRMRunnerFactory builds a WinRM runner for one host. main.go injects the
// connection/winrm plugin's NewRunner; tests inject fakes so nothing dials.
type WinRMRunnerFactory func(plugin.HostFacts) (plugin.Runner, error)

const (
	winrmTestDefaultTimeout = 15 * time.Second
	winrmTestMinTimeout     = time.Second
	winrmTestMaxTimeout     = 60 * time.Second

	// winrmTestScript is the bounded identity probe. Both values are produced
	// by the remote host; the handler never fabricates them.
	winrmTestScript = `Write-Output "host=$env:COMPUTERNAME"; Write-Output "user=$(whoami)"`
)

// normalizeWinRMTransport maps operator spellings onto the transport names the
// WinRM plugin understands. An unknown value returns "" so no override is set
// and the plugin's own default applies.
func normalizeWinRMTransport(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "ntlm", "negotiate":
		return winrm.AuthNTLM
	case "basic", "plaintext":
		return winrm.AuthBasic
	case "kerberos", "krb5":
		return winrm.AuthKerberos
	case "credssp":
		return winrm.AuthCredSSP
	default:
		return ""
	}
}

// winrmTestTimeout bounds one connection test: 15s by default, clamped to
// [1s, 60s] when the caller asks for something else.
func winrmTestTimeout(ms int) time.Duration {
	timeout := time.Duration(ms) * time.Millisecond
	if timeout <= 0 {
		return winrmTestDefaultTimeout
	}
	if timeout < winrmTestMinTimeout {
		return winrmTestMinTimeout
	}
	if timeout > winrmTestMaxTimeout {
		return winrmTestMaxTimeout
	}
	return timeout
}

// NewWinRMTestHandler builds the POST /api/winrm/test handler. It resolves the
// credential through the WinRM plugin, runs a bounded identity script on the
// host, and reports exactly what the host returned. Failures return 502 with the
// exact transport error; the password and resolved secret are never echoed.
func NewWinRMTestHandler(factory WinRMRunnerFactory) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{
				"success": false,
				"error":   "Method not allowed",
			})
			return
		}

		var req winrmTestRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"success": false,
				"error":   "Invalid request payload",
			})
			return
		}

		req.Host = strings.TrimSpace(req.Host)
		if req.Host == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"success": false,
				"error":   "host is required",
			})
			return
		}
		req.User = strings.TrimSpace(req.User)
		if req.User == "" {
			// Zero-mock invariant: never guess a login user. The UI defaults to
			// Administrator, but an unset or mistyped field must fail loudly.
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"success": false,
				"error":   `user is required (set it explicitly, e.g. "Administrator")`,
			})
			return
		}
		if req.Port <= 0 || req.Port > 65535 {
			if req.HTTPS {
				req.Port = winrm.DefaultHTTPSPort
			} else {
				req.Port = winrm.DefaultPort
			}
		}

		transport := normalizeWinRMTransport(req.Transport)
		timeout := winrmTestTimeout(req.TimeoutMs)
		resp := winrmTestResponse{
			Host:      req.Host,
			Port:      req.Port,
			User:      req.User,
			Transport: transport,
			HTTPS:     req.HTTPS,
		}

		if factory == nil {
			resp.Error = "winrm runner factory is not configured"
			writeJSON(w, http.StatusBadGateway, resp)
			return
		}

		overrides := map[string]string{
			winrm.OverrideUser:       req.User,
			winrm.OverrideWinRMPort:  strconv.Itoa(req.Port),
			winrm.OverrideWinRMHTTPS: strconv.FormatBool(req.HTTPS),
			// The plugin reads this key as a Go duration for its dial timeout.
			"timeout": timeout.String(),
		}
		if transport != "" {
			overrides[winrm.OverrideWinRMType] = transport
		}
		if vaultID := strings.TrimSpace(req.VaultSecretID); vaultID != "" {
			overrides[winrm.OverrideVaultSecret] = vaultID
		}

		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()

		runner, err := factory(plugin.HostFacts{
			HostRoute: req.Host,
			OSFamily:  "windows",
			Overrides: overrides,
		})
		if err != nil {
			resp.Error = strings.TrimSpace(err.Error())
			if resp.Error == "" {
				resp.Error = fmt.Sprintf("WinRM runner for %s:%d could not be created", req.Host, req.Port)
			}
			writeJSON(w, http.StatusBadGateway, resp)
			return
		}
		if runner == nil {
			resp.Error = "winrm runner is not configured"
			writeJSON(w, http.StatusBadGateway, resp)
			return
		}

		started := time.Now()
		out, err := runner.RunCommand(ctx, winrmTestScript)
		resp.LatencyMs = time.Since(started).Milliseconds()
		if err != nil {
			resp.Error = strings.TrimSpace(err.Error())
			if resp.Error == "" {
				resp.Error = fmt.Sprintf("WinRM test to %s@%s:%d failed", req.User, req.Host, req.Port)
			}
			writeJSON(w, http.StatusBadGateway, resp)
			return
		}

		resp.Success = true
		resp.Output = strings.TrimSpace(out)
		writeJSON(w, http.StatusOK, resp)
	}
}
