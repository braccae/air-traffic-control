package agent

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/agent"
)

// API mounts the agent control-plane routes: enrollment token minting,
// status, CA distribution and revocation. The routes sit behind the daemon's
// auth middleware like every other /api endpoint.
type API struct {
	server *agent.Server
}

// NewAPI wraps a running agent server.
func NewAPI(server *agent.Server) (*API, error) {
	if server == nil {
		return nil, fmt.Errorf("connection/agent: an agent server is required")
	}
	return &API{server: server}, nil
}

// Register mounts the routes on mux.
func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("/api/agent/status", a.handleStatus)
	mux.HandleFunc("/api/agent/ca", a.handleCA)
	mux.HandleFunc("/api/agent/enrollment-tokens", a.handleEnrollmentTokens)
	mux.HandleFunc("/api/agent/revoke", a.handleRevoke)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, format string, args ...any) {
	writeJSON(w, status, map[string]any{"success": false, "error": fmt.Sprintf(format, args...)})
}

// handleStatus implements GET /api/agent/status.
func (a *API) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method %s not allowed", r.Method)
		return
	}
	cfg := a.server.Config()
	payload := map[string]any{
		"enabled":    true,
		"listen":     cfg.Listen,
		"serverName": cfg.ServerName,
		"sessions":   a.server.Registry().List(),
	}
	if addr := a.server.Addr(); addr != nil {
		payload["boundAddress"] = addr.String()
	}
	if cert := a.caCertificate(); cert != nil {
		payload["caNotAfter"] = cert.NotAfter
	}
	writeJSON(w, http.StatusOK, payload)
}

// handleCA implements GET /api/agent/ca: the public trust bundle operators
// install on hosts before enrollment.
func (a *API) handleCA(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method %s not allowed", r.Method)
		return
	}
	w.Header().Set("Content-Type", "application/x-pem-file")
	w.Header().Set("Content-Disposition", `inline; filename="atc-agent-ca.crt"`)
	_, _ = w.Write(a.server.CA().TrustBundlePEM())
}

type enrollmentRequest struct {
	HostID     string `json:"hostId"`
	TTLMinutes int    `json:"ttlMinutes,omitempty"`
}

type enrollmentResponse struct {
	HostID    string    `json:"hostId"`
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// handleEnrollmentTokens implements POST /api/agent/enrollment-tokens. The
// plaintext token is returned exactly once and is never persisted.
func (a *API) handleEnrollmentTokens(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method %s not allowed", r.Method)
		return
	}
	var req enrollmentRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: %v", err)
		return
	}
	hostID := strings.TrimSpace(req.HostID)
	if hostID == "" {
		writeError(w, http.StatusBadRequest, "hostId is required")
		return
	}
	ttl := EffectiveServerConfig().EnrollmentTokenTTL
	if req.TTLMinutes > 0 {
		ttl = time.Duration(req.TTLMinutes) * time.Minute
	}
	token, record, err := a.server.Enrollment().Create(r.Context(), hostID, ttl)
	if err != nil {
		writeError(w, http.StatusBadRequest, "%v", err)
		return
	}
	if audit := a.server.Audit(); audit != nil {
		if err := audit.Log(agent.AuditEvent{
			Event:     agent.AuditEnrollmentCreated,
			HostID:    hostID,
			Operation: "enrollment.create",
			Outcome:   "ok",
		}); err != nil {
			writeError(w, http.StatusInternalServerError, "audit trail unavailable: %v", err)
			return
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, enrollmentResponse{HostID: hostID, Token: token, ExpiresAt: record.ExpiresAt})
}

type revokeRequest struct {
	HostID string `json:"hostId"`
	Reason string `json:"reason,omitempty"`
}

// handleRevoke implements POST /api/agent/revoke: every certificate for the
// host is revoked and its live session is disconnected.
func (a *API) handleRevoke(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method %s not allowed", r.Method)
		return
	}
	var req revokeRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: %v", err)
		return
	}
	hostID := strings.TrimSpace(req.HostID)
	if hostID == "" {
		writeError(w, http.StatusBadRequest, "hostId is required")
		return
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		reason = "revoked by operator"
	}
	count, err := a.server.RevokeHost(r.Context(), hostID, reason)
	if err != nil {
		if strings.Contains(err.Error(), "does not support revoking by host") {
			writeError(w, http.StatusNotImplemented, "%v", err)
			return
		}
		writeError(w, http.StatusInternalServerError, "revoke %s: %v", hostID, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "hostId": hostID, "revoked": count, "reason": reason})
}

func (a *API) caCertificate() *x509.Certificate {
	provider, ok := a.server.CA().(interface{ Certificate() *x509.Certificate })
	if ok {
		return provider.Certificate()
	}
	block, _ := pem.Decode(a.server.CA().TrustBundlePEM())
	if block == nil {
		return nil
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil
	}
	return cert
}
