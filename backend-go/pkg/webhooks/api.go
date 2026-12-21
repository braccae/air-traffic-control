package webhooks

import (
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"time"
)

// maxBodyBytes bounds one subscription request body; the server-wide cap is
// looser, so this API enforces its own smaller limit.
const maxBodyBytes int64 = 4 << 10

// APIOptions configures the admin API.
type APIOptions struct {
	Store Store
	Now   func() time.Time
}

// API serves the subscription admin endpoints. Authentication and the
// admin-only policy are enforced by the auth middleware; handlers validate
// and persist.
type API struct {
	store Store
	now   func() time.Time
}

// NewAPI builds the admin API. A nil store returns nil and Register is a no-op.
func NewAPI(opts APIOptions) *API {
	if opts.Store == nil {
		return nil
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &API{store: opts.Store, now: opts.Now}
}

// Register mounts the subscription routes on mux.
func (a *API) Register(mux *http.ServeMux) {
	if a == nil {
		return
	}
	mux.HandleFunc("/api/webhooks", a.handleSubscriptions)
	mux.HandleFunc("/api/webhooks/", a.handleSubscription)
}

// handleSubscriptions serves GET (list) and POST (create) /api/webhooks.
func (a *API) handleSubscriptions(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		subs, err := a.store.List(r.Context())
		if err != nil {
			fail(w, http.StatusInternalServerError, "could not list webhook subscriptions", err)
			return
		}
		if subs == nil {
			subs = []Subscription{}
		}
		for i := range subs {
			subs[i].Secret = ""
		}
		writeJSON(w, http.StatusOK, subs)
	case http.MethodPost:
		a.create(w, r)
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// create implements POST /api/webhooks. The response carries the signing
// secret, the only time it is ever shown.
func (a *API) create(w http.ResponseWriter, r *http.Request) {
	if r.Body == nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	var body struct {
		Name   string   `json:"name"`
		URL    string   `json:"url"`
		Events []string `json:"events"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if err := ValidateSubscription(body.Name, body.URL, body.Events); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	secret, err := GenerateSecret()
	if err != nil {
		fail(w, http.StatusInternalServerError, "could not create the subscription", err)
		return
	}
	id, err := randomHex(16)
	if err != nil {
		fail(w, http.StatusInternalServerError, "could not create the subscription", err)
		return
	}
	sub := Subscription{
		ID: id, Name: strings.TrimSpace(body.Name), URL: strings.TrimSpace(body.URL),
		Events: normalizeEvents(body.Events), Enabled: true, Secret: secret, CreatedAt: a.now(),
	}
	if err := a.store.Create(r.Context(), sub); err != nil {
		fail(w, http.StatusInternalServerError, "could not create the subscription", err)
		return
	}
	writeJSON(w, http.StatusCreated, sub)
}

// handleSubscription serves DELETE /api/webhooks/<id>.
func (a *API) handleSubscription(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/api/webhooks/")
	if id == "" || strings.Contains(id, "/") {
		writeError(w, http.StatusNotFound, "webhook subscription not found")
		return
	}
	deleted, err := a.store.Delete(r.Context(), id)
	if err != nil {
		fail(w, http.StatusInternalServerError, "could not delete the subscription", err)
		return
	}
	if !deleted {
		writeError(w, http.StatusNotFound, "webhook subscription not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// normalizeEvents trims the event filter for storage; nil stays nil (all).
func normalizeEvents(events []string) []string {
	if len(events) == 0 {
		return nil
	}
	out := make([]string, 0, len(events))
	for _, event := range events {
		out = append(out, strings.TrimSpace(event))
	}
	return out
}

// fail logs err (when non-nil) and returns the JSON error envelope.
func fail(w http.ResponseWriter, status int, msg string, err error) {
	if err != nil {
		log.Printf("webhooks: %s: %v", msg, err)
	}
	writeError(w, status, msg)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError returns the JSON error envelope the rest of the API uses.
func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"success": false, "error": msg})
}
