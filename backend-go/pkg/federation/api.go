package federation

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

const maxBodyBytes int64 = 16 << 10 // 16 KiB

type APIOptions struct {
	Store  *Store
	Client *Client
}
type API struct {
	store  *Store
	client *Client
}

func NewAPI(opts APIOptions) *API {
	if opts.Client == nil && opts.Store != nil {
		opts.Client = NewClient(opts.Store, ClientOptions{})
	}
	return &API{store: opts.Store, client: opts.Client}
}
func (a *API) Register(mux *http.ServeMux) {
	if a == nil || mux == nil {
		return
	}
	for _, p := range []string{"GET /api/federation/peers", "POST /api/federation/peers", "GET /api/federation/peers/{id}", "PUT /api/federation/peers/{id}", "DELETE /api/federation/peers/{id}", "GET /api/federation/overview"} {
		mux.HandleFunc(p, a.handle)
	}
}
func (a *API) handle(w http.ResponseWriter, r *http.Request) {
	if a == nil || a.store == nil || a.client == nil {
		writeErr(w, http.StatusServiceUnavailable, "federation store unavailable")
		return
	}
	id := r.PathValue("id")
	switch {
	case r.URL.Path == "/api/federation/overview":
		ov, err := a.client.Overview(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "could not collect federation overview")
			return
		}
		writeJSON(w, http.StatusOK, ov)
	case id != "" && r.Method == http.MethodGet:
		peer, err := a.store.Get(r.Context(), id)
		writeResp(w, http.StatusOK, peer, err)
	case id != "" && r.Method == http.MethodPut:
		var in UpdatePeerInput
		if decodeBody(w, r, &in) {
			peer, err := a.store.Update(r.Context(), id, in)
			writeResp(w, http.StatusOK, peer, err)
		}
	case id != "" && r.Method == http.MethodDelete:
		if err := a.store.Delete(r.Context(), id); err != nil {
			writeResp(w, 0, nil, err)
		} else {
			w.WriteHeader(http.StatusNoContent)
		}
	case id == "" && r.Method == http.MethodPost:
		var in CreatePeerInput
		if decodeBody(w, r, &in) {
			peer, err := a.store.Create(r.Context(), in)
			writeResp(w, http.StatusCreated, peer, err)
		}
	default:
		peers, err := a.store.List(r.Context())
		writeResp(w, http.StatusOK, map[string]any{"peers": peers, "count": len(peers)}, err)
	}
}
func decodeBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	err := dec.Decode(dst)
	if err == nil {
		if err = dec.Decode(new(any)); err == io.EOF {
			return true
		}
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeErr(w, http.StatusRequestEntityTooLarge, "request body too large")
	} else {
		writeErr(w, http.StatusBadRequest, "invalid JSON request body")
	}
	return false
}
func writeResp(w http.ResponseWriter, status int, v any, err error) {
	switch {
	case err == nil:
		writeJSON(w, status, v)
	case errors.Is(err, ErrInvalidInput):
		writeErr(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), ErrInvalidInput.Error()+": "))
	case errors.Is(err, ErrNotFound):
		writeErr(w, http.StatusNotFound, "peer not found")
	case errors.Is(err, ErrConflict):
		writeErr(w, http.StatusConflict, "peer with this name or baseURL already exists")
	default:
		writeErr(w, http.StatusInternalServerError, "federation store error")
	}
}
func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"success": false, "error": msg})
}
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
