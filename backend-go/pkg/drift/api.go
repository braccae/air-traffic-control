package drift

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"
)

const requestTimeout = 5 * time.Second

// Options configures the read-only drift HTTP API.
type Options struct {
	Store        CacheReader
	BaselineYAML []byte
	LoadBaseline func(ctx context.Context) ([]byte, error)
	Now          func() time.Time
}

// API serves read-only configuration drift evaluation endpoints.
type API struct{ Options }

// NewAPI constructs a drift API. A nil Store causes handlers to return 503.
func NewAPI(opts Options) *API {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	opts.BaselineYAML = bytes.Clone(opts.BaselineYAML)
	return &API{Options: opts}
}

// Register mounts GET /api/drift and POST /api/drift/evaluate on mux.
func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("/api/drift", func(w http.ResponseWriter, r *http.Request) {
		a.serve(w, r, http.MethodGet, http.StatusInternalServerError)
	})
	mux.HandleFunc("/api/drift/evaluate", func(w http.ResponseWriter, r *http.Request) { a.serve(w, r, http.MethodPost, http.StatusBadRequest) })
}
func (a *API) serve(w http.ResponseWriter, r *http.Request, method string, badStatus int) {
	rep, code, msg := a.run(w, r, method, badStatus)
	if code != 0 {
		writeJSON(w, code, map[string]any{"success": false, "error": msg})
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Success bool `json:"success"`
		Report
	}{Success: true, Report: rep})
}
func (a *API) run(w http.ResponseWriter, r *http.Request, method string, badStatus int) (Report, int, string) {
	if r.Method != method {
		return Report{}, http.StatusMethodNotAllowed, "method not allowed"
	}
	if a.Store == nil {
		return Report{}, http.StatusServiceUnavailable, "host cache store unavailable"
	}
	ctx, cancel := context.WithTimeout(r.Context(), requestTimeout)
	defer cancel()
	raw, code, msg := a.BaselineYAML, 0, ""
	if method == http.MethodPost {
		raw, code, msg = readBody(w, r)
	} else if a.LoadBaseline != nil {
		var err error
		if raw, err = a.LoadBaseline(ctx); err != nil {
			return Report{}, http.StatusInternalServerError, "failed to load configured baseline"
		}
	}
	if code != 0 {
		return Report{}, code, msg
	}
	baseline, err := ParseBaseline(raw)
	if err != nil {
		return Report{}, badStatus, err.Error()
	}
	rep, err := Evaluate(ctx, a.Store, baseline, a.Now)
	if err != nil {
		if errors.Is(err, ErrInvalidBaseline) {
			return Report{}, badStatus, err.Error()
		}
		return Report{}, http.StatusInternalServerError, "drift evaluation failed"
	}
	return rep, 0, ""
}
func readBody(w http.ResponseWriter, r *http.Request) ([]byte, int, string) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxYAMLBytes))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return nil, http.StatusRequestEntityTooLarge, "request body exceeds maximum size"
		}
		return nil, http.StatusBadRequest, "failed to read request body"
	}
	mt := ""
	if ct := strings.TrimSpace(r.Header.Get("Content-Type")); ct != "" {
		if mt, _, err = mime.ParseMediaType(ct); err != nil {
			return nil, http.StatusBadRequest, "invalid content type"
		}
		mt = strings.ToLower(mt)
	}
	if mt == "application/json" {
		var body struct {
			YAML string `json:"yaml"`
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		var extra any
		if dec.Decode(&body) != nil || !errors.Is(dec.Decode(&extra), io.EOF) {
			return nil, http.StatusBadRequest, "invalid JSON request body"
		}
		raw = []byte(body.YAML)
	} else if mt != "" && mt != "application/x-yaml" && mt != "text/yaml" && mt != "text/plain" {
		return nil, http.StatusBadRequest, "unsupported content type"
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, http.StatusBadRequest, "baseline YAML is required"
	}
	return raw, 0, ""
}
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
