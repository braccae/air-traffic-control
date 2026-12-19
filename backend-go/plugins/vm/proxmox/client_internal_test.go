package proxmox

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestAuthHeader(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
		want string
	}{
		{"no secret", Config{TokenID: "atc"}, ""},
		{"no token id", Config{TokenSecret: "s"}, ""},
		{"token id without realm", Config{User: "svc@pve", TokenID: "ci", TokenSecret: "s"}, "PVEAPIToken=svc@pve!ci=s"},
		{"default user when empty", Config{TokenID: "ci", TokenSecret: "s"}, "PVEAPIToken=root@pam!ci=s"},
		{"full token id kept", Config{TokenID: "svc@pve!ci", TokenSecret: "s"}, "PVEAPIToken=svc@pve!ci=s"},
		{"whitespace is trimmed", Config{User: " svc@pve ", TokenID: " ci ", TokenSecret: "s"}, "PVEAPIToken=svc@pve!ci=s"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NewClient(tc.cfg).authHeader(); got != tc.want {
				t.Errorf("authHeader() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAPIErrorEmptyBodyUsesStatusText(t *testing.T) {
	err := (&apiError{Status: http.StatusInternalServerError, Method: http.MethodGet, Path: "/nodes"}).Error()
	if !strings.Contains(err, "500") || !strings.Contains(err, http.StatusText(http.StatusInternalServerError)) {
		t.Errorf("expected the status text for an empty body, got %q", err)
	}
}

func TestStrAny(t *testing.T) {
	cases := []struct {
		in   any
		want string
	}{
		{nil, ""},
		{"already a string", "already a string"},
		{float64(42), "42"},
		{float64(1.5), "1.5"},
		{true, "true"},
		{map[string]any{"a": 1}, `{"a":1}`},
	}
	for _, tc := range cases {
		if got := strAny(tc.in); got != tc.want {
			t.Errorf("strAny(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestGetDataSkipsNilAndNull(t *testing.T) {
	c := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api2/json/null":
			_, _ = w.Write([]byte(`{"data":null}`))
		case "/api2/json/missing":
			_, _ = w.Write([]byte(`{}`))
		default:
			writeEnvelope(w, map[string]any{"version": "8.2"})
		}
	}), Config{})
	ctx := context.Background()

	if err := c.getData(ctx, "/null", nil); err != nil {
		t.Errorf("nil out should just perform the request: %v", err)
	}

	var out map[string]any
	if err := c.getData(ctx, "/null", &out); err != nil {
		t.Errorf("null data should be a no-op: %v", err)
	}
	if out != nil {
		t.Errorf("null data must not populate out, got %+v", out)
	}

	if err := c.getData(ctx, "/missing", &out); err != nil {
		t.Errorf("missing data should be a no-op: %v", err)
	}

	if err := c.getData(ctx, "/version", &out); err != nil {
		t.Fatalf("version should decode: %v", err)
	}
	if out["version"] != "8.2" {
		t.Errorf("unexpected decoded payload: %+v", out)
	}

	// Decoding into an incompatible target surfaces the JSON error.
	var n int
	if err := c.getData(ctx, "/version", &n); err == nil {
		t.Error("expected a decode error for a map payload into an int")
	}
}

func TestLoginRejectsUnbuildableRequest(t *testing.T) {
	c := NewClient(Config{Host: "http://bad host\x7f", Password: "pw"})
	if err := c.login(context.Background()); err == nil {
		t.Error("expected an error for an invalid host URL")
	}
}

func TestCreateGuestToleratesNonStringUPID(t *testing.T) {
	c := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeEnvelope(w, map[string]any{"unexpected": true})
	}), Config{})

	upid, err := c.CreateGuest(context.Background(), "qemu", "pve", nil)
	if err != nil {
		t.Fatalf("CreateGuest: %v", err)
	}
	if upid != "" {
		t.Errorf("expected an empty upid for a non-string payload, got %q", upid)
	}

	delUpid, err := c.DeleteGuest(context.Background(), "qemu", "pve", 100)
	if err != nil {
		t.Fatalf("DeleteGuest: %v", err)
	}
	if delUpid != "" {
		t.Errorf("expected an empty upid for a non-string payload, got %q", delUpid)
	}
}
