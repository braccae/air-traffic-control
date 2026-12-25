package approval

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"air-traffic-control/backend/pkg/auth"
)

const maxBodyBytes int64 = 16 << 10

// API serves the HTTP approval workflow routes. A nil store fails closed with 503.
type API struct{ store *Store }

func NewAPI(store *Store) *API { return &API{store: store} }
func (a *API) Register(mux *http.ServeMux) {
	if a != nil && mux != nil {
		mux.HandleFunc("/api/approvals", a.handle)
		mux.HandleFunc("/api/approvals/", a.handle)
	}
}

func (a *API) handle(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/approvals")
	switch path {
	case "":
		if !allowMethod(w, r, http.MethodGet, http.MethodPost) || !a.available(w) {
			return
		}
		if r.Method == http.MethodGet {
			a.handleList(w, r)
			return
		}
		var in CreateInput
		if actor, ok := readAuthedJSON(w, r, &in, false); ok {
			req, err := a.store.Create(r.Context(), in, actor)
			respond(w, http.StatusCreated, req, err)
		}
	case "/policy":
		if !allowMethod(w, r, http.MethodGet, http.MethodPut) || !a.available(w) {
			return
		}
		if r.Method == http.MethodGet {
			pol, err := a.store.GetPolicy(r.Context())
			respond(w, http.StatusOK, pol, err)
			return
		}
		var body Policy
		if actor, ok := readAuthedJSON(w, r, &body, false); ok {
			pol, err := a.store.UpdatePolicy(r.Context(), body, actor)
			respond(w, http.StatusOK, pol, err)
		}
	default:
		parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
		if len(parts) == 1 && parts[0] != "" {
			if allowMethod(w, r, http.MethodGet) && a.available(w) {
				req, err := a.store.Get(r.Context(), parts[0])
				respond(w, http.StatusOK, req, err)
			}
			return
		}
		var target Status
		if len(parts) == 2 && parts[0] != "" && parts[0] != "policy" {
			target = map[string]Status{"approve": StatusApproved, "reject": StatusRejected, "cancel": StatusCancelled}[parts[1]]
		}
		if target == "" {
			writeError(w, http.StatusNotFound, "not found")
		} else if allowMethod(w, r, http.MethodPost) && a.available(w) {
			var body struct {
				Note string `json:"note"`
			}
			if actor, ok := readAuthedJSON(w, r, &body, true); ok {
				req, err := a.store.decide(r.Context(), parts[0], target, body.Note, actor)
				respond(w, http.StatusOK, req, err)
			}
		}
	}
}

func (a *API) handleList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	filter := ListFilter{Status: Status(strings.TrimSpace(q.Get("status"))), RequestedBy: q.Get("requestedBy"), TargetHost: q.Get("targetHost")}
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, "limit must be a positive integer")
			return
		}
		filter.Limit = n
	}
	reqs, err := a.store.List(r.Context(), filter)
	respond(w, http.StatusOK, map[string]any{"requests": reqs, "count": len(reqs)}, err)
}

func (a *API) available(w http.ResponseWriter) bool {
	if a != nil && a.store != nil {
		return true
	}
	writeError(w, http.StatusServiceUnavailable, "approval store unavailable")
	return false
}
func allowMethod(w http.ResponseWriter, r *http.Request, allowed ...string) bool {
	if slices.Contains(allowed, r.Method) {
		return true
	}
	w.Header().Set("Allow", strings.Join(allowed, ", "))
	writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	return false
}

func readAuthedJSON(w http.ResponseWriter, r *http.Request, dst any, allowEmpty bool) (auth.Principal, bool) {
	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok || !validActor(p) {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return auth.Principal{}, false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	err := dec.Decode(dst)
	if errors.Is(err, io.EOF) && allowEmpty {
		return p, true
	}
	if err == nil {
		if err = dec.Decode(new(struct{})); errors.Is(err, io.EOF) {
			return p, true
		}
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
	} else {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
	}
	return auth.Principal{}, false
}

func respond(w http.ResponseWriter, status int, v any, err error) {
	if err == nil {
		writeJSON(w, status, v)
		return
	}
	code, msg := http.StatusInternalServerError, "internal server error"
	switch {
	case errors.Is(err, ErrUnauthorized):
		code, msg = http.StatusUnauthorized, "authentication required"
	case errors.Is(err, ErrValidation):
		code, msg = http.StatusBadRequest, err.Error()
	case errors.Is(err, ErrForbidden):
		code, msg = http.StatusForbidden, "forbidden"
	case errors.Is(err, ErrNotFound):
		code, msg = http.StatusNotFound, "approval request not found"
	case errors.Is(err, ErrExpired):
		code, msg = http.StatusConflict, "approval request expired"
	case errors.Is(err, ErrConflict):
		code, msg = http.StatusConflict, "approval request is no longer pending"
	}
	writeError(w, code, msg)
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
