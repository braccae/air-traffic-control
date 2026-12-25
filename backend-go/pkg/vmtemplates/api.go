package vmtemplates

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

const maxBodyBytes int64 = 32 << 10

type API struct{ store *Store }

func NewAPI(store *Store) *API { return &API{store: store} }
func (a *API) Register(mux *http.ServeMux) {
	guard := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if a == nil || a.store == nil {
				writeError(w, http.StatusServiceUnavailable, "vm template store unavailable")
				return
			}
			h(w, r)
		}
	}
	mux.HandleFunc("GET /api/vm-templates", guard(a.handleList))
	mux.HandleFunc("POST /api/vm-templates", guard(a.handleCreate))
	mux.HandleFunc("GET /api/vm-templates/{id}", guard(a.handleGet))
	mux.HandleFunc("PUT /api/vm-templates/{id}", guard(a.handleUpdate))
	mux.HandleFunc("DELETE /api/vm-templates/{id}", guard(a.handleDelete))
	mux.HandleFunc("POST /api/vm-templates/{id}/render-cloudinit", guard(a.handleRenderCloudInit))
	mux.HandleFunc("POST /api/vm-templates/{id}/compile-provision", guard(a.handleCompileProvision))
}
func (a *API) handleList(w http.ResponseWriter, r *http.Request) {
	items, err := a.store.List(r.Context())
	finish(w, http.StatusOK, map[string]any{"templates": items, "count": len(items)}, err)
}
func (a *API) handleCreate(w http.ResponseWriter, r *http.Request) {
	var in TemplateInput
	if !decodeJSON(w, r, &in) {
		return
	}
	t, err := a.store.Create(r.Context(), in)
	finish(w, http.StatusCreated, t, err)
}
func (a *API) handleGet(w http.ResponseWriter, r *http.Request) {
	t, err := a.store.Get(r.Context(), r.PathValue("id"))
	finish(w, http.StatusOK, t, err)
}
func (a *API) handleUpdate(w http.ResponseWriter, r *http.Request) {
	var in TemplateInput
	if !decodeJSON(w, r, &in) {
		return
	}
	t, err := a.store.Update(r.Context(), r.PathValue("id"), in)
	finish(w, http.StatusOK, t, err)
}
func (a *API) handleDelete(w http.ResponseWriter, r *http.Request) {
	if err := a.store.Delete(r.Context(), r.PathValue("id")); err != nil {
		finish(w, 0, nil, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
func (a *API) handleRenderCloudInit(w http.ResponseWriter, r *http.Request) {
	tmpl, err := a.store.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		finish(w, 0, nil, err)
		return
	}
	var req CloudInitRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Username) == "" {
		req.Username = tmpl.DefaultUser
	}
	ci, err := RenderCloudInit(req)
	finish(w, http.StatusOK, ci, err)
}
func (a *API) handleCompileProvision(w http.ResponseWriter, r *http.Request) {
	tmpl, err := a.store.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		finish(w, 0, nil, err)
		return
	}
	var req ProvisionRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	spec, err := CompileProvision(tmpl, req)
	finish(w, http.StatusOK, spec, err)
}
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	err := dec.Decode(dst)
	if err == nil {
		if err = dec.Decode(new(struct{})); errors.Is(err, io.EOF) {
			return true
		}
	}
	if errors.As(err, new(*http.MaxBytesError)) {
		writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
		return false
	}
	writeError(w, http.StatusBadRequest, "invalid JSON body")
	return false
}
func finish(w http.ResponseWriter, status int, v any, err error) {
	if err != nil {
		code, msg := http.StatusInternalServerError, "internal server error"
		switch {
		case errors.Is(err, ErrValidation):
			code, msg = http.StatusBadRequest, err.Error()
		case errors.Is(err, ErrNotFound):
			code, msg = http.StatusNotFound, "vm template not found"
		case errors.Is(err, ErrConflict):
			code, msg = http.StatusConflict, "vm template name already exists"
		}
		writeError(w, code, msg)
		return
	}
	writeJSON(w, status, v)
}
func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"success": false, "error": msg})
}
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
