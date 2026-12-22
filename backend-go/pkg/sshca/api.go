package sshca

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"
)

const maxBodyBytes = 4 << 10

// APIOptions configures the HTTP API.
type APIOptions struct {
	CA  *CA
	Now func() time.Time
}

// API serves the SSH CA. A nil CA answers 503 on every route so the daemon can
// start while issuance fails closed.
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

// Register mounts exactly the status route and its subtree on mux.
func (a *API) Register(mux *http.ServeMux) {
	if a == nil || mux == nil {
		return
	}
	mux.HandleFunc("/api/sshca", a.handleStatus)
	mux.HandleFunc("/api/sshca/", a.handleSubtree)
}

func (a *API) handleStatus(w http.ResponseWriter, r *http.Request) {
	if !a.available(w) {
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, a.ca.Status())
}

func (a *API) handleSubtree(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/sshca/")
	switch {
	case path == "certificates":
		if !a.available(w) {
			return
		}
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, map[string]any{"certificates": certificateList(a.ca.List())})
		case http.MethodPost:
			a.issue(w, r, "host", a.ca.IssueHost)
		default:
			w.Header().Set("Allow", http.MethodGet+", "+http.MethodPost)
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	case path == "user-certificates":
		if !a.available(w) {
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		a.issue(w, r, "user", a.ca.IssueUser)
	case strings.HasPrefix(path, "certificates/"):
		if !a.available(w) {
			return
		}
		if r.Method != http.MethodDelete {
			w.Header().Set("Allow", http.MethodDelete)
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		a.revoke(w, r, strings.TrimPrefix(path, "certificates/"))
	case path == "known-hosts":
		if !a.available(w) {
			return
		}
		switch r.Method {
		case http.MethodGet:
			a.knownHosts(w, r)
		case http.MethodPost:
			a.trustKnownHosts(w, r)
		default:
			w.Header().Set("Allow", http.MethodGet+", "+http.MethodPost)
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	case path == "krl":
		if !a.available(w) {
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		a.krl(w)
	default:
		writeError(w, http.StatusNotFound, "not found")
	}
}

// certificateInfo is the list DTO: the library hides the revocation fields
// from JSON, but the API exposes them.
type certificateInfo struct {
	CertificateInfo
	Revoked       bool   `json:"revoked"`
	RevokedReason string `json:"revokedReason"`
}

func certificateList(in []CertificateInfo) []certificateInfo {
	out := make([]certificateInfo, 0, len(in))
	for _, c := range in {
		if c.CertType == "" {
			c.CertType = "host" // legacy records carry no marker
		}
		out = append(out, certificateInfo{CertificateInfo: c, Revoked: c.Revoked, RevokedReason: c.RevokedReason})
	}
	return out
}

// issueRequest is the POST payload. ttlSeconds is optional; a pointer tells an
// omitted value (library default) from an explicit zero (rejected).
type issueRequest struct {
	PublicKey  string   `json:"publicKey"`
	Principals []string `json:"principals"`
	KeyID      string   `json:"keyId"`
	TTLSeconds *int     `json:"ttlSeconds"`
}

type issueResponse struct {
	Serial        string   `json:"serial"`
	AuthorizedKey string   `json:"authorizedKey"`
	Principals    []string `json:"principals"`
	KeyID         string   `json:"keyId"`
	NotAfter      string   `json:"notAfter"`
}

// issue is the only route that returns a certificate; the private key never
// leaves the host. issue mints the profile named by label.
func (a *API) issue(w http.ResponseWriter, r *http.Request, label string, mint func(context.Context, Request) (Issued, error)) {
	var body issueRequest
	if err := decodeBody(w, r, &body); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("body: must be at most %d bytes", maxBodyBytes))
			return
		}
		writeError(w, http.StatusBadRequest, "body: must be valid JSON")
		return
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(strings.TrimSpace(body.PublicKey)))
	if err != nil {
		writeError(w, http.StatusBadRequest, "publicKey: must be an authorized_keys line")
		return
	}
	if isCertificateKey(pub) {
		writeError(w, http.StatusBadRequest, "publicKey: must not be a certificate")
		return
	}
	principals, err := normalizePrincipals(body.Principals, label)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var ttl time.Duration
	if body.TTLSeconds != nil {
		if *body.TTLSeconds <= 0 {
			writeError(w, http.StatusBadRequest, "ttlSeconds: must be a positive integer")
			return
		}
		ttl = time.Duration(*body.TTLSeconds) * time.Second
	}
	issued, err := mint(r.Context(), Request{PublicKey: pub, Principals: principals, KeyID: body.KeyID, TTL: ttl})
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			writeError(w, http.StatusBadRequest, "request canceled")
			return
		}
		// The internal error may name file paths, so it is not echoed.
		writeError(w, http.StatusInternalServerError, "could not issue the certificate")
		return
	}
	writeJSON(w, http.StatusOK, issueResponse{
		Serial:        issued.Serial,
		AuthorizedKey: string(issued.AuthorizedKey),
		Principals:    issued.Certificate.ValidPrincipals,
		KeyID:         issued.Certificate.KeyId,
		NotAfter:      issued.NotAfter.Format(time.RFC3339),
	})
}

const (
	maxReasonChars = 200
	maxHostChars   = 253
)

func (a *API) revoke(w http.ResponseWriter, r *http.Request, serial string) {
	if _, err := strconv.ParseUint(serial, 10, 64); err != nil {
		writeError(w, http.StatusBadRequest, "serial: must be a decimal uint64")
		return
	}
	reason := strings.TrimSpace(r.URL.Query().Get("reason"))
	if utf8.RuneCountInString(reason) > maxReasonChars {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("reason: must be at most %d characters", maxReasonChars))
		return
	}
	if err := a.ca.Revoke(r.Context(), serial, reason); err != nil {
		switch {
		case errors.Is(err, ErrUnknownSerial):
			writeError(w, http.StatusNotFound, "certificate not found")
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			writeError(w, http.StatusBadRequest, "request canceled")
		default:
			writeError(w, http.StatusInternalServerError, "could not revoke the certificate")
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"serial": serial, "revoked": true})
}

func (a *API) knownHosts(w http.ResponseWriter, r *http.Request) {
	pattern := strings.TrimSpace(r.URL.Query().Get("host"))
	if len(pattern) > maxHostChars {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("host: must be at most %d characters", maxHostChars))
		return
	}
	w.Header().Set("Content-Type", "text/plain")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, a.ca.KnownHostsAuthorityLine(pattern))
}

// trustKnownHostsRequest is the POST payload: the host pattern to trust.
type trustKnownHostsRequest struct {
	Host string `json:"host"`
}

// knownHostsPatternChars are the characters a known_hosts host pattern may
// use in addition to ASCII letters and digits.
const knownHostsPatternChars = ".-_:*?!,[]"

// trustKnownHosts appends the CA trust line to the daemon user's
// ~/.ssh/known_hosts. The target path is fixed server-side and never taken
// from the request.
func (a *API) trustKnownHosts(w http.ResponseWriter, r *http.Request) {
	var body trustKnownHostsRequest
	if err := decodeBody(w, r, &body); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("body: must be at most %d bytes", maxBodyBytes))
			return
		}
		writeError(w, http.StatusBadRequest, "body: must be valid JSON")
		return
	}
	pattern := strings.TrimSpace(body.Host)
	if pattern == "" {
		pattern = "*"
	}
	if len(pattern) > maxHostChars {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("host: must be at most %d characters", maxHostChars))
		return
	}
	if !validKnownHostsPattern(pattern) {
		writeError(w, http.StatusBadRequest, "host: must be a known_hosts pattern (letters, digits, . - _ : * ? ! , [ ])")
		return
	}
	line := a.ca.KnownHostsAuthorityLine(pattern)
	file, err := defaultKnownHostsFile()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not resolve the known_hosts file")
		return
	}
	added, err := EnsureKnownHostsLine(file, line)
	if err != nil {
		if errors.Is(err, ErrConflictingAuthority) {
			writeError(w, http.StatusConflict, "known_hosts already trusts a different CA for this pattern; edit the file by hand")
			return
		}
		// The OS error may name the path, so it is not echoed.
		writeError(w, http.StatusInternalServerError, "could not write the known_hosts file")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"file": file, "line": line, "added": added})
}

// validKnownHostsPattern reports whether pattern only uses characters a
// known_hosts host pattern may contain: ASCII letters, digits and
// ".-_:*?!,[]". Everything else (whitespace, #, quotes, backslash, $, ...) is
// refused so a pattern can never forge a second field or a new line.
func validKnownHostsPattern(pattern string) bool {
	for _, c := range pattern {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.ContainsRune(knownHostsPatternChars, c):
		default:
			return false
		}
	}
	return true
}

// krl serves the unsigned revocation list as raw bytes.
func (a *API) krl(w http.ResponseWriter) {
	krl, err := a.ca.KRL()
	if err != nil {
		// The internal error may name state contents, so it is not echoed.
		writeError(w, http.StatusInternalServerError, "could not generate the KRL")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(krl)
}

// decodeBody decodes exactly one strict JSON object, capped at maxBodyBytes.
func decodeBody(w http.ResponseWriter, r *http.Request, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(new(struct{})); err != io.EOF {
		return errors.New("body: must be a single JSON object")
	}
	return nil
}

// available writes 503 when the CA was not opened at startup.
func (a *API) available(w http.ResponseWriter) bool {
	if a == nil || a.ca == nil {
		writeError(w, http.StatusServiceUnavailable, "SSH CA unavailable")
		return false
	}
	return true
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

// writeJSON always disables caching, including on error responses.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
