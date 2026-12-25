package cloudflaremesh

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// cloudflareAPIBaseURL is the Cloudflare v4 API root. It is a variable so the
// offline unit tests can point the client at an httptest server; production
// always talks to the real API.
var cloudflareAPIBaseURL = "https://api.cloudflare.com/client/v4"

const (
	apiTimeout     = 20 * time.Second
	apiMaxBodySize = 4 << 20
)

// apiError is one entry of the Cloudflare envelope's errors/messages arrays.
type apiError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// apiEnvelope is the standard Cloudflare v4 response envelope.
type apiEnvelope struct {
	Success    bool            `json:"success"`
	Errors     []apiError      `json:"errors"`
	Messages   []apiError      `json:"messages"`
	Result     json.RawMessage `json:"result"`
	ResultInfo *apiResultInfo  `json:"result_info,omitempty"`
}

type apiResultInfo struct {
	Count      int `json:"count"`
	Page       int `json:"page"`
	PerPage    int `json:"per_page"`
	TotalCount int `json:"total_count"`
}

// MeshNode is one Cloudflare Mesh node (formerly WARP Connector) as returned
// by /accounts/{id}/warp_connector.
type MeshNode struct {
	ID              string         `json:"id"`
	Name            string         `json:"name"`
	Status          string         `json:"status"`
	TunType         string         `json:"tun_type"`
	AccountTag      string         `json:"account_tag"`
	CreatedAt       string         `json:"created_at"`
	DeletedAt       *string        `json:"deleted_at"`
	ConnsActiveAt   *string        `json:"conns_active_at"`
	ConnsInactiveAt *string        `json:"conns_inactive_at"`
	Connections     []MeshNodeConn `json:"connections"`
}

// MeshNodeConn is one edge connection of a Mesh node.
type MeshNodeConn struct {
	ID            string `json:"id"`
	ClientID      string `json:"client_id"`
	ClientVersion string `json:"client_version"`
	ColoName      string `json:"colo_name"`
	OpenedAt      string `json:"opened_at"`
	OriginIP      string `json:"origin_ip"`
}

// MeshConnector is one replica of a Mesh node from the connections endpoint,
// including its HA role.
type MeshConnector struct {
	ID       string         `json:"id"`
	Arch     string         `json:"arch"`
	Version  string         `json:"version"`
	HAStatus string         `json:"ha_status"`
	RunAt    string         `json:"run_at"`
	Features []string       `json:"features"`
	Conns    []MeshNodeConn `json:"conns"`
}

// MeshNodeConfiguration is the HA / NAT configuration of a Mesh node.
type MeshNodeConfiguration struct {
	TunnelID             string  `json:"tunnel_id"`
	HAMode               string  `json:"ha_mode"`
	NATMode              bool    `json:"nat_mode"`
	ConfigurationVersion int     `json:"configuration_version"`
	CreatedAt            string  `json:"created_at"`
	UpdatedAt            *string `json:"updated_at"`
}

// MeshRoute is one CIDR route advertised by a Mesh node or Tunnel.
type MeshRoute struct {
	ID               string  `json:"id"`
	Network          string  `json:"network"`
	TunnelID         string  `json:"tunnel_id"`
	TunnelName       string  `json:"tunnel_name"`
	Comment          string  `json:"comment"`
	VirtualNetworkID string  `json:"virtual_network_id"`
	CreatedAt        string  `json:"created_at"`
	DeletedAt        *string `json:"deleted_at"`
}

// MeshHostnameRoute is one hostname route advertised by a Mesh node or Tunnel.
type MeshHostnameRoute struct {
	ID         string `json:"id"`
	Hostname   string `json:"hostname"`
	TunnelID   string `json:"tunnel_id"`
	TunnelName string `json:"tunnel_name"`
	Comment    string `json:"comment"`
	MatchType  string `json:"match_type"`
	CreatedAt  string `json:"created_at"`
}

// apiClient is a minimal Cloudflare v4 client. It never logs or returns the
// bearer token: errors carry the method, path, API message and HTTP status only,
// and any token echoed by the API is redacted before the error is built.
type apiClient struct {
	token     string
	accountID string
	baseURL   string
	http      *http.Client
}

func newAPIClient(token, accountID string) *apiClient {
	return &apiClient{
		token:     strings.TrimSpace(token),
		accountID: strings.TrimSpace(accountID),
		baseURL:   strings.TrimRight(cloudflareAPIBaseURL, "/"),
		http: &http.Client{
			Timeout: apiTimeout,
			// Never follow redirects: a 3xx could forward the bearer token or
			// redirect the request to an attacker-controlled/internal host.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// redact removes the API token from any string that may leave the process.
func (c *apiClient) redact(s string) string {
	if c == nil || strings.TrimSpace(c.token) == "" {
		return s
	}
	return strings.ReplaceAll(s, c.token, "••••••••")
}

func (c *apiClient) do(ctx context.Context, method, path string, body any) (json.RawMessage, error) {
	if c == nil {
		return nil, fmt.Errorf("cloudflare api client is nil")
	}
	if c.token == "" {
		return nil, fmt.Errorf("cloudflare api token is not configured")
	}
	if c.accountID == "" {
		return nil, fmt.Errorf("cloudflare account id is not configured")
	}

	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encode cloudflare api body: %w", err)
		}
		reader = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return nil, fmt.Errorf("build cloudflare api request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		// net/http errors carry the URL, never the headers, so the token is safe.
		return nil, fmt.Errorf("cloudflare api %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, apiMaxBodySize))
	if err != nil {
		return nil, fmt.Errorf("read cloudflare api response: %w", err)
	}

	var env apiEnvelope
	_ = json.Unmarshal(raw, &env)

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, c.apiError(method, path, resp.StatusCode, env, raw)
	}
	if len(raw) == 0 {
		return nil, nil
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, c.redactError(fmt.Errorf("decode cloudflare api %s %s response: %w", method, path, err))
	}
	if !env.Success {
		return nil, c.apiError(method, path, resp.StatusCode, env, raw)
	}
	return env.Result, nil
}

// apiError renders the API's own error messages with the HTTP status. The token
// is never part of the message; redact() is still applied defensively.
func (c *apiClient) apiError(method, path string, status int, env apiEnvelope, raw []byte) error {
	msgs := make([]string, 0, len(env.Errors))
	for _, e := range env.Errors {
		if strings.TrimSpace(e.Message) == "" {
			continue
		}
		if e.Code != 0 {
			msgs = append(msgs, fmt.Sprintf("%s (code %d)", e.Message, e.Code))
		} else {
			msgs = append(msgs, e.Message)
		}
	}
	message := strings.Join(msgs, "; ")
	if message == "" {
		message = strings.TrimSpace(string(raw))
	}
	if message == "" {
		message = http.StatusText(status)
	}
	return c.redactError(fmt.Errorf("cloudflare api %s %s: %s (HTTP %d)", method, path, message, status))
}

func (c *apiClient) redactError(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s", c.redact(err.Error()))
}

func (c *apiClient) accountPath(suffix string) string {
	return "/accounts/" + url.PathEscape(c.accountID) + suffix
}

// listMeshNodes lists every Mesh node in the account (including deleted ones
// unless the caller filters).
func (c *apiClient) listMeshNodes(ctx context.Context) ([]MeshNode, error) {
	raw, err := c.do(ctx, http.MethodGet, c.accountPath("/warp_connector?per_page=1000"), nil)
	if err != nil {
		return nil, err
	}
	var nodes []MeshNode
	if err := json.Unmarshal(raw, &nodes); err != nil {
		return nil, c.redactError(fmt.Errorf("decode cloudflare mesh nodes: %w", err))
	}
	return nodes, nil
}

func (c *apiClient) getMeshNode(ctx context.Context, nodeID string) (MeshNode, error) {
	raw, err := c.do(ctx, http.MethodGet, c.accountPath("/warp_connector/"+url.PathEscape(nodeID)), nil)
	if err != nil {
		return MeshNode{}, err
	}
	var node MeshNode
	if err := json.Unmarshal(raw, &node); err != nil {
		return MeshNode{}, c.redactError(fmt.Errorf("decode cloudflare mesh node: %w", err))
	}
	return node, nil
}

func (c *apiClient) createMeshNode(ctx context.Context, name string, ha bool) (MeshNode, error) {
	raw, err := c.do(ctx, http.MethodPost, c.accountPath("/warp_connector"), map[string]any{
		"name": name,
		"ha":   ha,
	})
	if err != nil {
		return MeshNode{}, err
	}
	var node MeshNode
	if err := json.Unmarshal(raw, &node); err != nil {
		return MeshNode{}, c.redactError(fmt.Errorf("decode created cloudflare mesh node: %w", err))
	}
	return node, nil
}

func (c *apiClient) updateMeshNode(ctx context.Context, nodeID, name string) (MeshNode, error) {
	raw, err := c.do(ctx, http.MethodPatch, c.accountPath("/warp_connector/"+url.PathEscape(nodeID)), map[string]any{
		"name": name,
	})
	if err != nil {
		return MeshNode{}, err
	}
	var node MeshNode
	if err := json.Unmarshal(raw, &node); err != nil {
		return MeshNode{}, c.redactError(fmt.Errorf("decode updated cloudflare mesh node: %w", err))
	}
	return node, nil
}

func (c *apiClient) deleteMeshNode(ctx context.Context, nodeID string) (MeshNode, error) {
	raw, err := c.do(ctx, http.MethodDelete, c.accountPath("/warp_connector/"+url.PathEscape(nodeID)), nil)
	if err != nil {
		return MeshNode{}, err
	}
	var node MeshNode
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &node); err != nil {
			return MeshNode{}, c.redactError(fmt.Errorf("decode deleted cloudflare mesh node: %w", err))
		}
	}
	return node, nil
}

// meshNodeToken returns the connector token. It is a secret: callers must never
// log it or place it in a response payload.
func (c *apiClient) meshNodeToken(ctx context.Context, nodeID string) (string, error) {
	raw, err := c.do(ctx, http.MethodGet, c.accountPath("/warp_connector/"+url.PathEscape(nodeID)+"/token"), nil)
	if err != nil {
		return "", err
	}
	var token string
	if err := json.Unmarshal(raw, &token); err != nil {
		return "", c.redactError(fmt.Errorf("decode cloudflare mesh node token: %w", err))
	}
	if strings.TrimSpace(token) == "" {
		return "", fmt.Errorf("cloudflare mesh node %s returned an empty connector token", nodeID)
	}
	return token, nil
}

func (c *apiClient) listMeshNodeConnections(ctx context.Context, nodeID string) ([]MeshConnector, error) {
	raw, err := c.do(ctx, http.MethodGet, c.accountPath("/warp_connector/"+url.PathEscape(nodeID)+"/connections"), nil)
	if err != nil {
		return nil, err
	}
	var conns []MeshConnector
	if err := json.Unmarshal(raw, &conns); err != nil {
		return nil, c.redactError(fmt.Errorf("decode cloudflare mesh connections: %w", err))
	}
	return conns, nil
}

func (c *apiClient) getMeshNodeConfiguration(ctx context.Context, nodeID string) (MeshNodeConfiguration, error) {
	raw, err := c.do(ctx, http.MethodGet, c.accountPath("/warp_connector/"+url.PathEscape(nodeID)+"/configurations"), nil)
	if err != nil {
		return MeshNodeConfiguration{}, err
	}
	var cfg MeshNodeConfiguration
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return MeshNodeConfiguration{}, c.redactError(fmt.Errorf("decode cloudflare mesh configuration: %w", err))
	}
	return cfg, nil
}

func (c *apiClient) updateMeshNodeConfiguration(ctx context.Context, nodeID, haMode string, natMode *bool) (MeshNodeConfiguration, error) {
	body := map[string]any{"ha_mode": haMode}
	if natMode != nil {
		body["nat_mode"] = *natMode
	}
	raw, err := c.do(ctx, http.MethodPut, c.accountPath("/warp_connector/"+url.PathEscape(nodeID)+"/configurations"), body)
	if err != nil {
		return MeshNodeConfiguration{}, err
	}
	var cfg MeshNodeConfiguration
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return MeshNodeConfiguration{}, c.redactError(fmt.Errorf("decode cloudflare mesh configuration: %w", err))
	}
	return cfg, nil
}

func (c *apiClient) failoverMeshNode(ctx context.Context, nodeID, clientID string) error {
	_, err := c.do(ctx, http.MethodPut, c.accountPath("/warp_connector/"+url.PathEscape(nodeID)+"/failover"), map[string]any{
		"client_id": clientID,
	})
	return err
}

func (c *apiClient) listRoutes(ctx context.Context) ([]MeshRoute, error) {
	raw, err := c.do(ctx, http.MethodGet, c.accountPath("/teamnet/routes?per_page=1000"), nil)
	if err != nil {
		return nil, err
	}
	var routes []MeshRoute
	if err := json.Unmarshal(raw, &routes); err != nil {
		return nil, c.redactError(fmt.Errorf("decode cloudflare mesh routes: %w", err))
	}
	return routes, nil
}

func (c *apiClient) createRoute(ctx context.Context, network, tunnelID, comment, virtualNetworkID string) (MeshRoute, error) {
	body := map[string]any{
		"network":   network,
		"tunnel_id": tunnelID,
	}
	if comment != "" {
		body["comment"] = comment
	}
	if virtualNetworkID != "" {
		body["virtual_network_id"] = virtualNetworkID
	}
	raw, err := c.do(ctx, http.MethodPost, c.accountPath("/teamnet/routes"), body)
	if err != nil {
		return MeshRoute{}, err
	}
	var route MeshRoute
	if err := json.Unmarshal(raw, &route); err != nil {
		return MeshRoute{}, c.redactError(fmt.Errorf("decode created cloudflare mesh route: %w", err))
	}
	return route, nil
}

func (c *apiClient) updateRoute(ctx context.Context, routeID, network, comment, virtualNetworkID string) (MeshRoute, error) {
	body := map[string]any{}
	if network != "" {
		body["network"] = network
	}
	if comment != "" {
		body["comment"] = comment
	}
	if virtualNetworkID != "" {
		body["virtual_network_id"] = virtualNetworkID
	}
	raw, err := c.do(ctx, http.MethodPatch, c.accountPath("/teamnet/routes/"+url.PathEscape(routeID)), body)
	if err != nil {
		return MeshRoute{}, err
	}
	var route MeshRoute
	if err := json.Unmarshal(raw, &route); err != nil {
		return MeshRoute{}, c.redactError(fmt.Errorf("decode updated cloudflare mesh route: %w", err))
	}
	return route, nil
}

func (c *apiClient) deleteRoute(ctx context.Context, routeID string) error {
	_, err := c.do(ctx, http.MethodDelete, c.accountPath("/teamnet/routes/"+url.PathEscape(routeID)), nil)
	return err
}

func (c *apiClient) listHostnameRoutes(ctx context.Context) ([]MeshHostnameRoute, error) {
	raw, err := c.do(ctx, http.MethodGet, c.accountPath("/zerotrust/routes/hostname?per_page=1000"), nil)
	if err != nil {
		return nil, err
	}
	var routes []MeshHostnameRoute
	if err := json.Unmarshal(raw, &routes); err != nil {
		return nil, c.redactError(fmt.Errorf("decode cloudflare hostname routes: %w", err))
	}
	return routes, nil
}

func (c *apiClient) createHostnameRoute(ctx context.Context, hostname, tunnelID, comment, matchType string) (MeshHostnameRoute, error) {
	body := map[string]any{
		"hostname":  hostname,
		"tunnel_id": tunnelID,
	}
	if comment != "" {
		body["comment"] = comment
	}
	if matchType != "" {
		body["match_type"] = matchType
	}
	raw, err := c.do(ctx, http.MethodPost, c.accountPath("/zerotrust/routes/hostname"), body)
	if err != nil {
		return MeshHostnameRoute{}, err
	}
	var route MeshHostnameRoute
	if err := json.Unmarshal(raw, &route); err != nil {
		return MeshHostnameRoute{}, c.redactError(fmt.Errorf("decode created cloudflare hostname route: %w", err))
	}
	return route, nil
}

func (c *apiClient) deleteHostnameRoute(ctx context.Context, routeID string) error {
	_, err := c.do(ctx, http.MethodDelete, c.accountPath("/zerotrust/routes/hostname/"+url.PathEscape(routeID)), nil)
	return err
}

// findMeshNode picks the node a host maps to. Names are matched
// case-insensitively; an exact match wins over a prefix match so "web" never
// silently selects "web-2" when "web" exists.
func findMeshNode(nodes []MeshNode, wanted string) *MeshNode {
	wanted = strings.TrimSpace(wanted)
	if wanted == "" {
		return nil
	}
	for i := range nodes {
		if strings.EqualFold(strings.TrimSpace(nodes[i].Name), wanted) {
			return &nodes[i]
		}
	}
	return nil
}

// nodeIsOnline reports whether the API says the node is serving traffic.
func nodeIsOnline(node MeshNode) bool {
	switch strings.ToLower(strings.TrimSpace(node.Status)) {
	case "healthy", "degraded":
		return true
	default:
		return false
	}
}
