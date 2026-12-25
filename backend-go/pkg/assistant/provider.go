package assistant

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"
)

// Provider is one model backend. Implementations stream provider-neutral
// events; they never see tool handlers and cannot execute anything.
type Provider interface {
	Name() string
	Stream(ctx context.Context, req ProviderChatRequest, emit func(StreamEvent) error) error
}

// ProviderFactory builds a Provider from resolved configuration. Tests inject
// fakes through this seam.
type ProviderFactory interface {
	New(cfg ResolvedProviderConfig) (Provider, error)
}

// DefaultProviderFactory constructs the real HTTP providers.
type DefaultProviderFactory struct {
	Client *http.Client
}

// New implements ProviderFactory.
func (f DefaultProviderFactory) New(cfg ResolvedProviderConfig) (Provider, error) {
	return NewProvider(cfg.Provider, cfg.BaseURL, cfg.APIKey, f.Client)
}

// NewProvider builds the provider for id. It is the only constructor: an
// unknown provider is an error.
func NewProvider(id, baseURL, apiKey string, client *http.Client) (Provider, error) {
	if client == nil {
		client = defaultHTTPClient()
	}
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	switch strings.ToLower(strings.TrimSpace(id)) {
	case ProviderOpenAI:
		return &openAIProvider{baseURL: baseURL, apiKey: apiKey, client: client}, nil
	case ProviderAnthropic:
		return &anthropicProvider{baseURL: baseURL, apiKey: apiKey, client: client}, nil
	case ProviderOllama:
		return &ollamaProvider{baseURL: baseURL, apiKey: apiKey, client: client}, nil
	default:
		return nil, fmt.Errorf("unknown assistant provider %q", id)
	}
}

// defaultHTTPClient has no overall timeout (streams are long-lived) but a
// bounded dial so an unreachable provider fails fast with a clear error.
// Redirects are never followed because provider requests carry API keys in
// headers that would otherwise be forwarded to the redirect target.
func defaultHTTPClient() *http.Client {
	transport := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
		IdleConnTimeout:     90 * time.Second,
	}
	return &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// providerHTTPError turns a non-2xx provider response into an actionable error
// without ever echoing request headers (which carry the key).
func providerHTTPError(provider string, status int, body []byte) error {
	msg := strings.TrimSpace(string(body))
	if len(msg) > 600 {
		msg = msg[:600] + "…"
	}
	if msg == "" {
		return fmt.Errorf("%s provider returned HTTP %d", provider, status)
	}
	return fmt.Errorf("%s provider returned HTTP %d: %s", provider, status, msg)
}

// emitText forwards a text delta and tolerates a nil emit callback.
func emitText(emit func(StreamEvent) error, text string) error {
	if text == "" || emit == nil {
		return nil
	}
	return emit(StreamEvent{Type: "text", Text: text})
}

// emitToolCall forwards a completed tool call.
func emitToolCall(emit func(StreamEvent) error, call ToolCall) error {
	if emit == nil {
		return nil
	}
	if len(call.Arguments) == 0 {
		call.Arguments = []byte(`{}`)
	}
	return emit(StreamEvent{Type: "tool_call", ToolCall: &call})
}
