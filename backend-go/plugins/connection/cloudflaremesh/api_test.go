package cloudflaremesh

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func withAPIBase(t *testing.T, base string) {
	t.Helper()
	prev := cloudflareAPIBaseURL
	cloudflareAPIBaseURL = base
	t.Cleanup(func() { cloudflareAPIBaseURL = prev })
}

func envelopeJSON(result any) string {
	raw, _ := json.Marshal(map[string]any{
		"success":  true,
		"errors":   []any{},
		"messages": []any{},
		"result":   result,
	})
	return string(raw)
}

type capturedCall struct {
	method string
	path   string
	query  string
	auth   string
	body   map[string]any
}

func TestAPIClientListMeshNodes(t *testing.T) {
	const token = "super-secret-token"
	var got capturedCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		got = capturedCall{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, auth: r.Header.Get("Authorization")}
		_ = json.Unmarshal(raw, &got.body)
		io.WriteString(w, envelopeJSON([]map[string]any{{
			"id": "node-1", "name": "web", "status": "healthy", "tun_type": "warp_connector",
			"connections": []map[string]any{{"id": "conn-1", "colo_name": "DFW"}},
		}}))
	}))
	defer srv.Close()
	withAPIBase(t, srv.URL)

	c := newAPIClient(token, "acct-123")
	nodes, err := c.listMeshNodes(context.Background())
	if err != nil {
		t.Fatalf("listMeshNodes: %v", err)
	}
	if len(nodes) != 1 || nodes[0].ID != "node-1" || nodes[0].Name != "web" || len(nodes[0].Connections) != 1 {
		t.Fatalf("nodes = %+v", nodes)
	}
	if got.method != http.MethodGet {
		t.Fatalf("method = %s", got.method)
	}
	if got.path != "/accounts/acct-123/warp_connector" {
		t.Fatalf("path = %s", got.path)
	}
	if !strings.Contains(got.query, "per_page=1000") {
		t.Fatalf("query = %s", got.query)
	}
	if got.auth != "Bearer "+token {
		t.Fatalf("auth header = %q", got.auth)
	}
}

func TestAPIClientMutations(t *testing.T) {
	var mu sync.Mutex
	var calls []capturedCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		call := capturedCall{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery}
		_ = json.Unmarshal(raw, &call.body)
		mu.Lock()
		calls = append(calls, call)
		mu.Unlock()

		switch {
		case strings.HasSuffix(r.URL.Path, "/token"):
			io.WriteString(w, envelopeJSON("connector-token"))
		case strings.HasSuffix(r.URL.Path, "/connections"):
			io.WriteString(w, envelopeJSON([]map[string]any{{"id": "conn-1", "ha_status": "active"}}))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/routes"):
			io.WriteString(w, envelopeJSON([]map[string]any{{"id": "route-1", "network": "10.0.0.0/24", "tunnel_id": "node-1"}}))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/hostname"):
			io.WriteString(w, envelopeJSON([]map[string]any{{"id": "hr-1", "hostname": "wiki.internal.local", "tunnel_id": "node-1"}}))
		default:
			io.WriteString(w, envelopeJSON(map[string]any{"id": "node-1"}))
		}
	}))
	defer srv.Close()
	withAPIBase(t, srv.URL)

	ctx := context.Background()
	c := newAPIClient("token", "acct-123")
	nat := true

	type apiCall struct {
		name         string
		run          func() error
		method, path string
		body         string
	}
	table := []apiCall{
		{"get node", func() error { _, err := c.getMeshNode(ctx, "node-1"); return err }, "GET", "/accounts/acct-123/warp_connector/node-1", ""},
		{"create node", func() error { _, err := c.createMeshNode(ctx, "web", true); return err }, "POST", "/accounts/acct-123/warp_connector", `{"ha":true,"name":"web"}`},
		{"update node", func() error { _, err := c.updateMeshNode(ctx, "node-1", "web2"); return err }, "PATCH", "/accounts/acct-123/warp_connector/node-1", `{"name":"web2"}`},
		{"delete node", func() error { _, err := c.deleteMeshNode(ctx, "node-1"); return err }, "DELETE", "/accounts/acct-123/warp_connector/node-1", ""},
		{"token", func() error {
			tok, err := c.meshNodeToken(ctx, "node-1")
			if err == nil && tok != "connector-token" {
				t.Fatalf("token = %q", tok)
			}
			return err
		}, "GET", "/accounts/acct-123/warp_connector/node-1/token", ""},
		{"connections", func() error {
			conns, err := c.listMeshNodeConnections(ctx, "node-1")
			if err == nil && (len(conns) != 1 || conns[0].HAStatus != "active") {
				t.Fatalf("connections = %+v", conns)
			}
			return err
		}, "GET", "/accounts/acct-123/warp_connector/node-1/connections", ""},
		{"get configuration", func() error { _, err := c.getMeshNodeConfiguration(ctx, "node-1"); return err }, "GET", "/accounts/acct-123/warp_connector/node-1/configurations", ""},
		{"update configuration", func() error {
			_, err := c.updateMeshNodeConfiguration(ctx, "node-1", "local", &nat)
			return err
		}, "PUT", "/accounts/acct-123/warp_connector/node-1/configurations", `{"ha_mode":"local","nat_mode":true}`},
		{"failover", func() error { return c.failoverMeshNode(ctx, "node-1", "client-1") }, "PUT", "/accounts/acct-123/warp_connector/node-1/failover", `{"client_id":"client-1"}`},
		{"list routes", func() error { _, err := c.listRoutes(ctx); return err }, "GET", "/accounts/acct-123/teamnet/routes", ""},
		{"create route", func() error {
			_, err := c.createRoute(ctx, "10.0.0.0/24", "node-1", "staging", "vnet-1")
			return err
		}, "POST", "/accounts/acct-123/teamnet/routes", `{"comment":"staging","network":"10.0.0.0/24","tunnel_id":"node-1","virtual_network_id":"vnet-1"}`},
		{"update route", func() error {
			_, err := c.updateRoute(ctx, "route-1", "10.0.1.0/24", "updated", "vnet-2")
			return err
		}, "PATCH", "/accounts/acct-123/teamnet/routes/route-1", `{"comment":"updated","network":"10.0.1.0/24","virtual_network_id":"vnet-2"}`},
		{"delete route", func() error { return c.deleteRoute(ctx, "route-1") }, "DELETE", "/accounts/acct-123/teamnet/routes/route-1", ""},
		{"list hostname routes", func() error { _, err := c.listHostnameRoutes(ctx); return err }, "GET", "/accounts/acct-123/zerotrust/routes/hostname", ""},
		{"create hostname route", func() error {
			_, err := c.createHostnameRoute(ctx, "wiki.internal.local", "node-1", "wiki", "exact")
			return err
		}, "POST", "/accounts/acct-123/zerotrust/routes/hostname", `{"comment":"wiki","hostname":"wiki.internal.local","match_type":"exact","tunnel_id":"node-1"}`},
		{"delete hostname route", func() error { return c.deleteHostnameRoute(ctx, "route-1") }, "DELETE", "/accounts/acct-123/zerotrust/routes/hostname/route-1", ""},
	}

	for _, tc := range table {
		mu.Lock()
		calls = nil
		mu.Unlock()
		if err := tc.run(); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		mu.Lock()
		got := append([]capturedCall(nil), calls...)
		mu.Unlock()
		if len(got) != 1 {
			t.Fatalf("%s: captured %d calls", tc.name, len(got))
		}
		if got[0].method != tc.method || got[0].path != tc.path {
			t.Fatalf("%s: got %s %s, want %s %s", tc.name, got[0].method, got[0].path, tc.method, tc.path)
		}
		if tc.body != "" {
			var want map[string]any
			if err := json.Unmarshal([]byte(tc.body), &want); err != nil {
				t.Fatalf("%s: bad expected body: %v", tc.name, err)
			}
			got, _ := json.Marshal(got[0].body)
			wantRaw, _ := json.Marshal(want)
			if string(got) != string(wantRaw) {
				t.Fatalf("%s: body = %s, want %s", tc.name, got, wantRaw)
			}
		}
	}
}

func TestAPIClientNeverLeaksToken(t *testing.T) {
	const token = "leaky-token-value"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, `{"success":false,"errors":[{"code":9109,"message":"Invalid token `+token+` supplied"}],"messages":[],"result":null}`)
	}))
	defer srv.Close()
	withAPIBase(t, srv.URL)

	_, err := newAPIClient(token, "acct-123").listMeshNodes(context.Background())
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("error leaked the token: %v", err)
	}
	if !strings.Contains(err.Error(), "••••••••") {
		t.Fatalf("error did not redact with the mask: %v", err)
	}
	if !strings.Contains(err.Error(), "Invalid token") || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("error lost the API message/status: %v", err)
	}
}

func TestAPIClientErrorBranches(t *testing.T) {
	t.Run("missing token", func(t *testing.T) {
		_, err := newAPIClient("", "acct").listMeshNodes(context.Background())
		if err == nil || !strings.Contains(err.Error(), "token is not configured") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("missing account", func(t *testing.T) {
		_, err := newAPIClient("token", "").listMeshNodes(context.Background())
		if err == nil || !strings.Contains(err.Error(), "account id is not configured") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("api failure envelope", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"success":false,"errors":[{"code":1003,"message":"Invalid route"}],"messages":[],"result":null}`)
		}))
		defer srv.Close()
		withAPIBase(t, srv.URL)

		_, err := newAPIClient("token", "acct").listMeshNodes(context.Background())
		if err == nil || !strings.Contains(err.Error(), "Invalid route") || !strings.Contains(err.Error(), "code 1003") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("non json failure body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			io.WriteString(w, "upstream exploded")
		}))
		defer srv.Close()
		withAPIBase(t, srv.URL)

		_, err := newAPIClient("token", "acct").listMeshNodes(context.Background())
		if err == nil || !strings.Contains(err.Error(), "upstream exploded") || !strings.Contains(err.Error(), "HTTP 502") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("success false with 200", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"success":false,"errors":[{"code":1,"message":"nope"}],"messages":[],"result":null}`)
		}))
		defer srv.Close()
		withAPIBase(t, srv.URL)

		_, err := newAPIClient("token", "acct").listMeshNodes(context.Background())
		if err == nil || !strings.Contains(err.Error(), "nope") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("undecodable result", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"success":true,"errors":[],"messages":[],"result":{"not":"a list"}}`)
		}))
		defer srv.Close()
		withAPIBase(t, srv.URL)

		_, err := newAPIClient("token", "acct").listMeshNodes(context.Background())
		if err == nil || !strings.Contains(err.Error(), "decode cloudflare mesh nodes") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("empty connector token", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, envelopeJSON(""))
		}))
		defer srv.Close()
		withAPIBase(t, srv.URL)

		_, err := newAPIClient("token", "acct").meshNodeToken(context.Background(), "node-1")
		if err == nil || !strings.Contains(err.Error(), "empty connector token") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("transport error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		base := srv.URL
		srv.Close()
		withAPIBase(t, base)

		_, err := newAPIClient("token", "acct").listMeshNodes(context.Background())
		if err == nil {
			t.Fatal("expected a transport error")
		}
	})
}

func TestFindMeshNode(t *testing.T) {
	nodes := []MeshNode{
		{ID: "1", Name: "web"},
		{ID: "2", Name: "Web-2"},
		{ID: "3", Name: "db"},
	}
	if got := findMeshNode(nodes, "web"); got == nil || got.ID != "1" {
		t.Fatalf("exact match = %+v", got)
	}
	if got := findMeshNode(nodes, "WEB-2"); got == nil || got.ID != "2" {
		t.Fatalf("case-insensitive match = %+v", got)
	}
	if got := findMeshNode(nodes, "  db  "); got == nil || got.ID != "3" {
		t.Fatalf("trimmed match = %+v", got)
	}
	if got := findMeshNode(nodes, "missing"); got != nil {
		t.Fatalf("unexpected match = %+v", got)
	}
	if got := findMeshNode(nodes, "   "); got != nil {
		t.Fatalf("empty wanted matched = %+v", got)
	}
}

func TestNodeIsOnline(t *testing.T) {
	for status, want := range map[string]bool{
		"healthy":  true,
		"degraded": true,
		"down":     false,
		"inactive": false,
		"":         false,
	} {
		if got := nodeIsOnline(MeshNode{Status: status}); got != want {
			t.Fatalf("nodeIsOnline(%q) = %v, want %v", status, got, want)
		}
	}
}
