package tlsca

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

const maxBodyBytes = 4 << 10

// APIOptions configures the HTTP API.
type APIOptions struct {
	CA  *CA
	Now func() time.Time
}

// API serves the Internal TLS CA. A nil CA answers 503 on every route so the
// daemon can start while issuance fails closed.
type API struct {
	ca  *CA
	now func() time.Time
}

// NewAPI builds the API; a nil CA is allowed and disables issuance.
func NewAPI(opts APIOptions) *API {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &API{ca: opts.CA, now: opts.Now}
}

// Register mounts the routes on mux.
func (a *API) Register(mux *http.ServeMux) {
	if a == nil || mux == nil {
		return
	}
	mux.HandleFunc("/api/tlsca", a.handleStatus)
	mux.HandleFunc("/api/tlsca/", a.handleSubtree)
}

func (a *API) handleStatus(w http.ResponseWriter, r *http.Request) {
	if !a.available(w) {
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSON(w, http.StatusMethodNotAllowed, errorBody("method not allowed"))
		return
	}
	writeJSON(w, http.StatusOK, a.ca.Status())
}

func (a *API) handleSubtree(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/tlsca/")
	switch {
	case path == "certificates":
		if !a.available(w) {
			return
		}
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, map[string]any{"certificates": a.ca.List()})
		case http.MethodPost:
			a.issue(w, r)
		default:
			w.Header().Set("Allow", http.MethodGet+", "+http.MethodPost)
			writeJSON(w, http.StatusMethodNotAllowed, errorBody("method not allowed"))
		}
	case strings.HasPrefix(path, "certificates/"):
		if !a.available(w) {
			return
		}
		if r.Method != http.MethodDelete {
			w.Header().Set("Allow", http.MethodDelete)
			writeJSON(w, http.StatusMethodNotAllowed, errorBody("method not allowed"))
			return
		}
		a.revoke(w, r, strings.TrimPrefix(path, "certificates/"))
	case path == "rotate":
		if !a.available(w) {
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeJSON(w, http.StatusMethodNotAllowed, errorBody("method not allowed"))
			return
		}
		a.rotate(w, r)
	case path == "trust":
		if !a.available(w) {
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeJSON(w, http.StatusMethodNotAllowed, errorBody("method not allowed"))
			return
		}
		w.Header().Set("Content-Type", "application/x-pem-file")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(a.ca.TrustBundlePEM())
	case path == "crl":
		if !a.available(w) {
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeJSON(w, http.StatusMethodNotAllowed, errorBody("method not allowed"))
			return
		}
		crlPEM, err := a.ca.RevocationListPEM(a.now())
		if err != nil {
			// The internal error may name a corrupt serial, so it is not echoed.
			writeJSON(w, http.StatusInternalServerError, errorBody("could not build the revocation list"))
			return
		}
		w.Header().Set("Content-Type", "application/x-pem-file")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(crlPEM)
	default:
		writeJSON(w, http.StatusNotFound, errorBody("not found"))
	}
}

// issueRequest is the POST payload. ttlSeconds is optional and clamped by the
// CA; IP addresses are strings so they parse like every other JSON field.
type issueRequest struct {
	CommonName  string   `json:"commonName"`
	DNSNames    []string `json:"dnsNames"`
	IPAddresses []string `json:"ipAddresses"`
	TTLSeconds  int      `json:"ttlSeconds"`
}

type issueResponse struct {
	Serial         string    `json:"serial"`
	CertificatePEM string    `json:"certificatePem"`
	PrivateKeyPEM  string    `json:"privateKeyPem"`
	NotAfter       time.Time `json:"notAfter"`
}

// issue is the only route that returns a private key; it is never stored.
func (a *API) issue(w http.ResponseWriter, r *http.Request) {
	var body issueRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeJSON(w, http.StatusBadRequest, errorBody(fmt.Sprintf("body: must be at most %d bytes", maxBodyBytes)))
			return
		}
		writeJSON(w, http.StatusBadRequest, errorBody("body: must be valid JSON"))
		return
	}
	req := Request{CommonName: body.CommonName, DNSNames: body.DNSNames, TTL: time.Duration(body.TTLSeconds) * time.Second}
	for _, raw := range body.IPAddresses {
		ip := net.ParseIP(strings.TrimSpace(raw))
		if ip == nil {
			writeJSON(w, http.StatusBadRequest, errorBody("ipAddresses: invalid IP address"))
			return
		}
		req.IPAddresses = append(req.IPAddresses, ip)
	}
	issued, err := a.ca.Issue(r.Context(), req)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody(err.Error()))
		return
	}
	writeJSON(w, http.StatusCreated, issueResponse{
		Serial:         issued.Serial,
		CertificatePEM: string(issued.CertificatePEM),
		PrivateKeyPEM:  string(issued.PrivateKeyPEM),
		NotAfter:       issued.NotAfter,
	})
}

// maxRotateBodyBytes caps the rotate payload: it only carries a confirmation.
const maxRotateBodyBytes = 1 << 10

// rotateRequest is the POST /api/tlsca/rotate payload. Rotation replaces the
// root, so it only happens with an explicit confirm.
type rotateRequest struct {
	Confirm bool `json:"confirm"`
}

// rotate replaces the root and answers the fresh Status. Without
// {"confirm":true} nothing is rotated.
func (a *API) rotate(w http.ResponseWriter, r *http.Request) {
	var body rotateRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRotateBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeJSON(w, http.StatusBadRequest, errorBody(fmt.Sprintf("body: must be at most %d bytes", maxRotateBodyBytes)))
			return
		}
		writeJSON(w, http.StatusBadRequest, errorBody("body: must be valid JSON"))
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeJSON(w, http.StatusBadRequest, errorBody("body: must be a single JSON object"))
		return
	}
	if !body.Confirm {
		writeJSON(w, http.StatusBadRequest, errorBody("confirm: must be true"))
		return
	}
	if _, err := a.ca.Rotate(r.Context()); err != nil {
		switch {
		case errors.Is(err, ErrTooManyRoots):
			writeJSON(w, http.StatusConflict, errorBody(err.Error()))
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			writeJSON(w, http.StatusBadRequest, errorBody(err.Error()))
		default:
			// The internal error may name file paths, so it is not echoed.
			writeJSON(w, http.StatusInternalServerError, errorBody("could not rotate the root"))
		}
		return
	}
	writeJSON(w, http.StatusOK, a.ca.Status())
}

func (a *API) revoke(w http.ResponseWriter, r *http.Request, serial string) {
	if serial == "" || strings.Contains(serial, "/") {
		writeJSON(w, http.StatusBadRequest, errorBody("serial: must be a single path segment"))
		return
	}
	err := a.ca.Revoke(r.Context(), serial, r.URL.Query().Get("reason"))
	switch {
	case errors.Is(err, ErrUnknownSerial):
		writeJSON(w, http.StatusNotFound, errorBody("certificate not found"))
	case err != nil:
		writeJSON(w, http.StatusBadRequest, errorBody(err.Error()))
	default:
		writeJSON(w, http.StatusOK, map[string]any{"revoked": true})
	}
}

// available writes 503 when the CA was not opened at startup.
func (a *API) available(w http.ResponseWriter) bool {
	if a == nil || a.ca == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("internal TLS CA unavailable"))
		return false
	}
	return true
}

func errorBody(message string) map[string]string { return map[string]string{"error": message} }

// writeJSON always disables caching, including on error responses.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
