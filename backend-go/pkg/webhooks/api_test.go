package webhooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// failingStore fails every operation, for the API error arms.
type failingStore struct{ err error }

func (f failingStore) List(context.Context) ([]Subscription, error) { return nil, f.err }
func (f failingStore) Create(context.Context, Subscription) error   { return f.err }
func (f failingStore) Delete(context.Context, string) (bool, error) { return false, f.err }
func (f failingStore) Get(context.Context, string) (Subscription, bool, error) {
	return Subscription{}, false, f.err
}

// nilListStore returns a nil list, to exercise the empty-list response.
type nilListStore struct{ *MemoryStore }

func (nilListStore) List(context.Context) ([]Subscription, error) { return nil, nil }

func newTestMux(t *testing.T, store Store, now func() time.Time) *http.ServeMux {
	t.Helper()
	mux := http.NewServeMux()
	api := NewAPI(APIOptions{Store: store, Now: now})
	if api == nil {
		t.Fatal("NewAPI returned nil for a non-nil store")
	}
	api.Register(mux)
	return mux
}

func doRequest(t *testing.T, mux *http.ServeMux, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestAPISubscriptionLifecycle(t *testing.T) {
	store := NewMemoryStore()
	now := time.Unix(1700000000, 0)
	mux := newTestMux(t, store, func() time.Time { return now })

	rec := doRequest(t, mux, http.MethodGet, "/api/webhooks", "")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("empty list = %d %q", rec.Code, rec.Body.String())
	}

	rec = doRequest(t, mux, http.MethodPost, "/api/webhooks",
		`{"name":" ops ","url":" https://example.com/hook ","events":[" alert.fired ","alert.resolved"]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body.String())
	}
	var created Subscription
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created: %v", err)
	}
	if created.ID == "" || len(created.ID) != 32 || created.Secret == "" ||
		!strings.HasPrefix(created.Secret, SecretPrefix) || !created.Enabled ||
		created.Name != "ops" || created.URL != "https://example.com/hook" ||
		!created.CreatedAt.Equal(now) {
		t.Fatalf("created = %+v", created)
	}
	if len(created.Events) != 2 || created.Events[0] != EventAlertFired || created.Events[1] != EventAlertResolved {
		t.Fatalf("created.Events = %v", created.Events)
	}
	secret := created.Secret

	rec = doRequest(t, mux, http.MethodGet, "/api/webhooks", "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), secret) {
		t.Fatalf("list leaked the secret: %s", rec.Body.String())
	}
	var listed []Subscription
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(listed) != 1 || listed[0].Secret != "" || listed[0].ID != created.ID {
		t.Fatalf("listed = %+v", listed)
	}

	rec = doRequest(t, mux, http.MethodPost, "/api/webhooks", `{"name":"second","url":"http://example.com/2"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("second create = %d %s", rec.Code, rec.Body.String())
	}
	var second Subscription
	_ = json.Unmarshal(rec.Body.Bytes(), &second)
	if second.ID == created.ID {
		t.Fatal("subscription ids must be unique")
	}
	if second.Events != nil {
		t.Fatalf("omitted events = %v, want nil", second.Events)
	}

	rec = doRequest(t, mux, http.MethodDelete, "/api/webhooks/"+created.ID, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body.String())
	}
	if rec = doRequest(t, mux, http.MethodDelete, "/api/webhooks/"+created.ID, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("second delete = %d", rec.Code)
	}
	if rec = doRequest(t, mux, http.MethodDelete, "/api/webhooks/unknown", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown delete = %d", rec.Code)
	}
}

func TestAPICreateErrors(t *testing.T) {
	longName := strings.Repeat("a", 300)
	cases := []struct {
		name string
		body string
		want string
	}{
		{"empty body", "", "invalid request body"},
		{"malformed", "{", "invalid request body"},
		{"unknown field", `{"name":"x","url":"https://x","bogus":1}`, "invalid request body"},
		{"empty name", `{"name":"","url":"https://x"}`, "name must be"},
		{"long name", fmt.Sprintf(`{"name":%q,"url":"https://x"}`, longName), "name must be"},
		{"ftp scheme", `{"name":"x","url":"ftp://x"}`, "http or https"},
		{"userinfo", `{"name":"x","url":"http://user:pass@x"}`, "credentials"},
		{"no host", `{"name":"x","url":"http://"}`, "host"},
		{"unparseable", `{"name":"x","url":"://bad"}`, "not valid"},
		{"long url", `{"name":"x","url":"https://example.com/` + strings.Repeat("a", 2100) + `"}`, "at most"},
		{"unknown event", `{"name":"x","url":"https://x","events":["nope"]}`, "unknown event"},
		{"duplicate event", `{"name":"x","url":"https://x","events":["alert.fired","alert.fired"]}`, "duplicate event"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := NewMemoryStore()
			mux := newTestMux(t, store, nil)
			rec := doRequest(t, mux, http.MethodPost, "/api/webhooks", tc.body)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("POST = %d %s, want 400 containing %q", rec.Code, rec.Body.String(), tc.want)
			}
			if list, _ := store.List(context.Background()); len(list) != 0 {
				t.Fatalf("invalid request stored %d subscription(s)", len(list))
			}
		})
	}
}

func TestAPICreateOversizedBody(t *testing.T) {
	mux := newTestMux(t, NewMemoryStore(), nil)
	rec := doRequest(t, mux, http.MethodPost, "/api/webhooks", strings.Repeat("a", 5000))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized POST = %d %s", rec.Code, rec.Body.String())
	}
}

func TestAPIWrongMethods(t *testing.T) {
	mux := newTestMux(t, NewMemoryStore(), nil)
	for _, tc := range []struct{ method, path string }{
		{http.MethodPut, "/api/webhooks"},
		{http.MethodPatch, "/api/webhooks"},
		{http.MethodGet, "/api/webhooks/abc"},
		{http.MethodPost, "/api/webhooks/abc"},
	} {
		rec := doRequest(t, mux, tc.method, tc.path, "")
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s = %d, want 405", tc.method, tc.path, rec.Code)
		}
	}
}

func TestAPIDeletePathErrors(t *testing.T) {
	mux := newTestMux(t, NewMemoryStore(), nil)
	for _, path := range []string{"/api/webhooks/", "/api/webhooks/a/b"} {
		if rec := doRequest(t, mux, http.MethodDelete, path, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("DELETE %s = %d, want 404", path, rec.Code)
		}
	}
}

func TestAPIStoreErrors(t *testing.T) {
	mux := newTestMux(t, failingStore{err: errors.New("boom")}, nil)
	if rec := doRequest(t, mux, http.MethodGet, "/api/webhooks", ""); rec.Code != http.StatusInternalServerError {
		t.Fatalf("list error = %d", rec.Code)
	}
	if rec := doRequest(t, mux, http.MethodPost, "/api/webhooks", `{"name":"x","url":"https://x"}`); rec.Code != http.StatusInternalServerError {
		t.Fatalf("create error = %d", rec.Code)
	}
	if rec := doRequest(t, mux, http.MethodDelete, "/api/webhooks/x", ""); rec.Code != http.StatusInternalServerError {
		t.Fatalf("delete error = %d", rec.Code)
	}
}

func TestAPINilStoreAndNilBody(t *testing.T) {
	if NewAPI(APIOptions{}) != nil {
		t.Fatal("NewAPI without a store must be nil")
	}
	mux := http.NewServeMux()
	var api *API
	api.Register(mux)
	if rec := doRequest(t, mux, http.MethodGet, "/api/webhooks", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("nil API registered a route: %d", rec.Code)
	}

	store := NewMemoryStore()
	real := NewAPI(APIOptions{Store: store})
	rec := httptest.NewRecorder()
	real.handleSubscriptions(rec, &http.Request{Method: http.MethodPost})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("nil body = %d, want 400", rec.Code)
	}
}

func TestAPINilListAndDefaultClock(t *testing.T) {
	mux := newTestMux(t, nilListStore{NewMemoryStore()}, nil)
	rec := doRequest(t, mux, http.MethodGet, "/api/webhooks", "")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("nil list = %d %q", rec.Code, rec.Body.String())
	}

	mux = newTestMux(t, NewMemoryStore(), nil)
	before := time.Now().Add(-time.Second)
	rec = doRequest(t, mux, http.MethodPost, "/api/webhooks", `{"name":"x","url":"https://x"}`)
	var created Subscription
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created: %v", err)
	}
	if created.CreatedAt.Before(before) || created.CreatedAt.After(time.Now().Add(time.Second)) {
		t.Fatalf("CreatedAt = %v, want about now", created.CreatedAt)
	}
}
