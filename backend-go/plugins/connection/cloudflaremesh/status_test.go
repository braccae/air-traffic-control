package cloudflaremesh

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeMeshAPI serves the Mesh endpoints used by collectMeshAPIStatus.
type fakeMeshAPI struct {
	nodes          any
	nodesStatus    int
	connections    any
	connStatus     int
	routes         any
	routesStatus   int
	hostnameRoutes any
	hostnameStatus int
}

func (f fakeMeshAPI) server(t *testing.T) *httptest.Server {
	t.Helper()
	write := func(w http.ResponseWriter, status int, payload any) {
		if status != 0 {
			w.WriteHeader(status)
			if msg, ok := payload.(string); ok {
				io.WriteString(w, msg)
				return
			}
		}
		io.WriteString(w, envelopeJSON(payload))
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/connections"):
			write(w, f.connStatus, f.connections)
		case strings.HasSuffix(r.URL.Path, "/teamnet/routes"):
			write(w, f.routesStatus, f.routes)
		case strings.HasSuffix(r.URL.Path, "/zerotrust/routes/hostname"):
			write(w, f.hostnameStatus, f.hostnameRoutes)
		case strings.HasSuffix(r.URL.Path, "/warp_connector"):
			write(w, f.nodesStatus, f.nodes)
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestCollectMeshAPIStatus(t *testing.T) {
	srv := fakeMeshAPI{
		nodes: []map[string]any{
			{"id": "node-1", "name": "web", "status": "healthy", "connections": []map[string]any{{"id": "c1"}}},
			{"id": "node-2", "name": "db", "status": "down"},
			{"id": "node-3", "name": "gone", "status": "down", "deleted_at": "2026-01-01T00:00:00Z"},
		},
		connections: []map[string]any{{"id": "replica-1", "ha_status": "active"}},
		routes: []map[string]any{
			{"id": "route-1", "network": "10.0.0.0/24", "tunnel_id": "node-1", "comment": "staging", "virtual_network_id": "vnet-1"},
			{"id": "route-2", "network": "10.9.0.0/24", "tunnel_id": "node-2"},
		},
		hostnameRoutes: []map[string]any{
			{"id": "hr-1", "hostname": "wiki.internal.local", "tunnel_id": "node-1", "match_type": "exact"},
			{"id": "hr-2", "hostname": "other.internal.local", "tunnel_id": "node-2"},
		},
	}.server(t)
	defer srv.Close()
	withAPIBase(t, srv.URL)

	status, err := collectMeshAPIStatus(context.Background(), newAPIClient("token", "acct"), "WEB", "acme")
	if err != nil {
		t.Fatalf("collectMeshAPIStatus: %v", err)
	}
	if !status.Configured || !status.Matched || status.Node == nil || status.Node.ID != "node-1" {
		t.Fatalf("node match = %+v", status.Node)
	}
	if status.Identity != "warp_connector@acme.cloudflareaccess.com" {
		t.Fatalf("identity = %q", status.Identity)
	}
	if len(status.Connections) != 1 || status.Connections[0].HAStatus != "active" {
		t.Fatalf("connections = %+v", status.Connections)
	}
	if len(status.Peers) != 1 || status.Peers[0].ID != "node-2" {
		t.Fatalf("peers = %+v", status.Peers)
	}
	if status.Peers[0].Online {
		t.Fatalf("down peer reported online: %+v", status.Peers[0])
	}
	if len(status.Routes) != 2 {
		t.Fatalf("routes = %+v", status.Routes)
	}
	if status.Routes[0].Kind != "cidr" || status.Routes[0].Network != "10.0.0.0/24" {
		t.Fatalf("cidr route = %+v", status.Routes[0])
	}
	if status.Routes[1].Kind != "hostname" || status.Routes[1].Hostname != "wiki.internal.local" {
		t.Fatalf("hostname route = %+v", status.Routes[1])
	}
	if status.ConnectionsError != "" || status.RoutesError != "" {
		t.Fatalf("unexpected errors: %+v", status)
	}
}

func TestCollectMeshAPIStatusNodeNotMatched(t *testing.T) {
	srv := fakeMeshAPI{
		nodes: []map[string]any{{"id": "node-1", "name": "web", "status": "healthy"}},
	}.server(t)
	defer srv.Close()
	withAPIBase(t, srv.URL)

	status, err := collectMeshAPIStatus(context.Background(), newAPIClient("token", "acct"), "unknown", "")
	if err != nil {
		t.Fatalf("collectMeshAPIStatus: %v", err)
	}
	if status.Matched || status.Node != nil {
		t.Fatalf("unexpected match: %+v", status.Node)
	}
	if len(status.Peers) != 1 {
		t.Fatalf("peers = %+v", status.Peers)
	}
	if len(status.Routes) != 0 {
		t.Fatalf("routes = %+v", status.Routes)
	}
	if status.Identity != "" {
		t.Fatalf("identity = %q, want empty without a team name", status.Identity)
	}
}

func TestCollectMeshAPIStatusPartialFailures(t *testing.T) {
	srv := fakeMeshAPI{
		nodes:          []map[string]any{{"id": "node-1", "name": "web", "status": "healthy"}},
		connStatus:     http.StatusForbidden,
		connections:    `{"success":false,"errors":[{"code":9109,"message":"no connections permission"}]}`,
		routesStatus:   http.StatusForbidden,
		routes:         `{"success":false,"errors":[{"code":9109,"message":"no routes permission"}]}`,
		hostnameRoutes: []map[string]any{},
	}.server(t)
	defer srv.Close()
	withAPIBase(t, srv.URL)

	status, err := collectMeshAPIStatus(context.Background(), newAPIClient("token", "acct"), "web", "")
	if err != nil {
		t.Fatalf("collectMeshAPIStatus must not fail for a partial permission gap: %v", err)
	}
	if status.Node == nil || status.Node.ID != "node-1" {
		t.Fatalf("node = %+v", status.Node)
	}
	if !strings.Contains(status.ConnectionsError, "no connections permission") {
		t.Fatalf("connectionsError = %q", status.ConnectionsError)
	}
	if !strings.Contains(status.RoutesError, "no routes permission") {
		t.Fatalf("routesError = %q", status.RoutesError)
	}
}

func TestCollectMeshAPIStatusNodeListFailureIsFatal(t *testing.T) {
	srv := fakeMeshAPI{
		nodesStatus: http.StatusUnauthorized,
		nodes:       `{"success":false,"errors":[{"code":10000,"message":"bad token"}]}`,
	}.server(t)
	defer srv.Close()
	withAPIBase(t, srv.URL)

	_, err := collectMeshAPIStatus(context.Background(), newAPIClient("very-secret-api-token", "acct"), "web", "")
	if err == nil || !strings.Contains(err.Error(), "bad token") {
		t.Fatalf("err = %v", err)
	}
}

func TestMeshIdentity(t *testing.T) {
	if got := meshIdentity("  acme "); got != "warp_connector@acme.cloudflareaccess.com" {
		t.Fatalf("meshIdentity = %q", got)
	}
	if got := meshIdentity(""); got != "" {
		t.Fatalf("meshIdentity(empty) = %q", got)
	}
}
