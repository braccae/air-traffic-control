package profiles

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

const maxBodyBytes int64 = 16 << 10

type API struct {
	store *Store
	cache CacheReader
}

func NewAPI(store *Store, cache CacheReader) *API { return &API{store: store, cache: cache} }
func (a *API) Register(mux *http.ServeMux) {
	if a == nil || mux == nil {
		return
	}
	mux.HandleFunc("GET /api/profiles", a.guard(false, a.handleList))
	mux.HandleFunc("POST /api/profiles", a.guard(false, a.handleCreate))
	mux.HandleFunc("GET /api/profiles/compliance", a.guard(true, a.handleCompliance))
	mux.HandleFunc("GET /api/profiles/{id}", a.guard(false, a.handleProfile))
	mux.HandleFunc("PUT /api/profiles/{id}", a.guard(false, a.handleProfile))
	mux.HandleFunc("DELETE /api/profiles/{id}", a.guard(false, a.handleProfile))
	mux.HandleFunc("POST /api/profiles/{id}/hosts/{hostId}", a.guard(false, a.handleHost))
	mux.HandleFunc("DELETE /api/profiles/{id}/hosts/{hostId}", a.guard(false, a.handleHost))
	mux.HandleFunc("POST /api/profiles/{id}/compile/{hostId}", a.guard(false, a.handleCompile))
}
func (a *API) handleList(w http.ResponseWriter, r *http.Request) {
	list, err := a.store.List(r.Context())
	respond(w, http.StatusOK, map[string]any{"profiles": list, "count": len(list)}, err)
}
func (a *API) handleCreate(w http.ResponseWriter, r *http.Request) {
	var in Profile
	if readJSONBody(w, r, &in) {
		p, err := a.store.Create(r.Context(), in)
		respond(w, http.StatusCreated, p, err)
	}
}
func (a *API) handleProfile(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if r.Method == http.MethodGet {
		p, err := a.store.Get(r.Context(), id)
		respond(w, http.StatusOK, p, err)
		return
	}
	if r.Method == http.MethodPut {
		var in Profile
		if readJSONBody(w, r, &in) {
			p, err := a.store.Update(r.Context(), id, in)
			respond(w, http.StatusOK, p, err)
		}
		return
	}
	if err := a.store.Delete(r.Context(), id); err != nil {
		respond(w, http.StatusOK, nil, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true})
}
func (a *API) handleHost(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		as, err := a.store.AssignHost(r.Context(), r.PathValue("id"), r.PathValue("hostId"))
		respond(w, http.StatusCreated, as, err)
		return
	}
	if err := a.store.UnassignHost(r.Context(), r.PathValue("id"), r.PathValue("hostId")); err != nil {
		respond(w, http.StatusOK, nil, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true})
}
func (a *API) handleCompliance(w http.ResponseWriter, r *http.Request) {
	rep, err := EvaluateCompliance(r.Context(), a.store, a.cache, a.store.now)
	respond(w, http.StatusOK, rep, err)
}
func (a *API) handleCompile(w http.ResponseWriter, r *http.Request) {
	p, err := a.store.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		respond(w, http.StatusOK, nil, err)
		return
	}
	spec, err := Compile(p, r.PathValue("hostId"))
	respond(w, http.StatusOK, map[string]any{"profileId": p.ID, "hostId": r.PathValue("hostId"), "task": spec}, err)
}
func (a *API) guard(needCache bool, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if a == nil || a.store == nil || (needCache && a.cache == nil) {
			writeError(w, http.StatusServiceUnavailable, "profile service unavailable")
			return
		}
		next(w, r)
	}
}
func readJSONBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	err := dec.Decode(dst)
	if err == nil {
		var extra any
		if err = dec.Decode(&extra); errors.Is(err, io.EOF) {
			return true
		}
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
	} else {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
	}
	return false
}
func respond(w http.ResponseWriter, status int, v any, err error) {
	switch {
	case err == nil:
		writeJSON(w, status, v)
	case errors.Is(err, ErrValidation):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, "host profile not found")
	case errors.Is(err, ErrConflict):
		writeError(w, http.StatusConflict, "host profile already exists or host is already assigned")
	default:
		writeError(w, http.StatusInternalServerError, "internal server error")
	}
}
func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"success": false, "error": msg})
}
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
