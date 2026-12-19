package cloudflaremesh

import (
	"context"
	"fmt"
	"strings"
)

// MeshPeer is a non-secret summary of another Mesh participant.
type MeshPeer struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Status      string `json:"status"`
	Online      bool   `json:"online"`
	Connections int    `json:"connections"`
}

// MeshRouteView normalises CIDR and hostname routes into one provider-agnostic
// shape for the UI and cache layers.
type MeshRouteView struct {
	ID               string `json:"id"`
	Kind             string `json:"kind"` // "cidr" or "hostname"
	Network          string `json:"network,omitempty"`
	Hostname         string `json:"hostname,omitempty"`
	MatchType        string `json:"matchType,omitempty"`
	TunnelID         string `json:"tunnelId"`
	TunnelName       string `json:"tunnelName,omitempty"`
	VirtualNetworkID string `json:"virtualNetworkId,omitempty"`
	Comment          string `json:"comment,omitempty"`
	CreatedAt        string `json:"createdAt,omitempty"`
}

// meshAPIStatus is the Cloudflare API half of a host's Mesh read payload.
type meshAPIStatus struct {
	Configured bool   `json:"configured"`
	NodeName   string `json:"nodeName,omitempty"`
	TeamName   string `json:"teamName,omitempty"`
	// Identity is the service identity Mesh nodes authenticate as, e.g.
	// warp_connector@<team>.cloudflareaccess.com.
	Identity string `json:"identity,omitempty"`
	// Node is the Mesh node matched to this host (by name).
	Node *MeshNode `json:"node,omitempty"`
	// Matched reports whether a node matched, so an empty Node is unambiguous.
	Matched bool `json:"matched"`
	// Connections are the node's replicas with their HA roles.
	Connections []MeshConnector `json:"connections,omitempty"`
	// ConnectionsError records a real failure of the connections endpoint
	// without discarding the node identity already fetched.
	ConnectionsError string `json:"connectionsError,omitempty"`
	// Peers are the other Mesh nodes in the account.
	Peers []MeshPeer `json:"peers"`
	// Routes are the CIDR and hostname routes advertised by the matched node.
	Routes []MeshRouteView `json:"routes"`
	// RoutesError records a real failure of the routes endpoints.
	RoutesError string `json:"routesError,omitempty"`
	// Error records a failure of the node list itself (identity unavailable).
	Error string `json:"error,omitempty"`
}

// meshIdentity renders the service identity Mesh nodes use for device
// profiles, or "" when the team name is not configured.
func meshIdentity(teamName string) string {
	teamName = strings.TrimSpace(teamName)
	if teamName == "" {
		return ""
	}
	return "warp_connector@" + teamName + ".cloudflareaccess.com"
}

// collectMeshAPIStatus gathers node identity, replica connections, peers and
// routes. Only the node list is fatal: a connections or routes permission gap
// is recorded in its own error field while the rest of the snapshot survives.
func collectMeshAPIStatus(ctx context.Context, client *apiClient, nodeName, teamName string) (meshAPIStatus, error) {
	status := meshAPIStatus{
		Configured: true,
		NodeName:   strings.TrimSpace(nodeName),
		TeamName:   strings.TrimSpace(teamName),
		Identity:   meshIdentity(teamName),
		Peers:      []MeshPeer{},
		Routes:     []MeshRouteView{},
	}

	nodes, err := client.listMeshNodes(ctx)
	if err != nil {
		return status, err
	}

	// Deleted nodes still appear in the list; they are never a match.
	live := make([]MeshNode, 0, len(nodes))
	for _, node := range nodes {
		if node.DeletedAt != nil && strings.TrimSpace(*node.DeletedAt) != "" {
			continue
		}
		live = append(live, node)
	}

	matched := findMeshNode(live, status.NodeName)
	if matched != nil {
		copy := *matched
		status.Node = &copy
		status.Matched = true
	}

	for _, node := range live {
		if matched != nil && node.ID == matched.ID {
			continue
		}
		status.Peers = append(status.Peers, MeshPeer{
			ID:          node.ID,
			Name:        node.Name,
			Status:      node.Status,
			Online:      nodeIsOnline(node),
			Connections: len(node.Connections),
		})
	}

	if matched == nil {
		return status, nil
	}

	if conns, err := client.listMeshNodeConnections(ctx, matched.ID); err != nil {
		status.ConnectionsError = err.Error()
	} else {
		status.Connections = conns
	}

	routes, routesErr := collectRoutes(ctx, client, matched.ID)
	status.Routes = routes
	if routesErr != nil {
		status.RoutesError = routesErr.Error()
	}
	return status, nil
}

// collectRoutes merges CIDR and hostname routes advertised by the node.
func collectRoutes(ctx context.Context, client *apiClient, nodeID string) ([]MeshRouteView, error) {
	views := []MeshRouteView{}
	var errs []string

	if routes, err := client.listRoutes(ctx); err != nil {
		errs = append(errs, err.Error())
	} else {
		for _, route := range routes {
			if route.TunnelID != nodeID {
				continue
			}
			views = append(views, MeshRouteView{
				ID:               route.ID,
				Kind:             "cidr",
				Network:          route.Network,
				TunnelID:         route.TunnelID,
				TunnelName:       route.TunnelName,
				VirtualNetworkID: route.VirtualNetworkID,
				Comment:          route.Comment,
				CreatedAt:        route.CreatedAt,
			})
		}
	}

	if routes, err := client.listHostnameRoutes(ctx); err != nil {
		errs = append(errs, err.Error())
	} else {
		for _, route := range routes {
			if route.TunnelID != nodeID {
				continue
			}
			views = append(views, MeshRouteView{
				ID:         route.ID,
				Kind:       "hostname",
				Hostname:   route.Hostname,
				MatchType:  route.MatchType,
				TunnelID:   route.TunnelID,
				TunnelName: route.TunnelName,
				Comment:    route.Comment,
				CreatedAt:  route.CreatedAt,
			})
		}
	}

	if len(errs) > 0 {
		return views, fmt.Errorf("routes: %s", strings.Join(errs, "; "))
	}
	return views, nil
}
