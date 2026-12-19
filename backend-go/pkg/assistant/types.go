package assistant

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// Provider identifiers. These are the only providers the daemon will ever
// construct; an unknown value is a configuration error, not a fallback.
const (
	ProviderOpenAI    = "openai"
	ProviderAnthropic = "anthropic"
	ProviderOllama    = "ollama"
)

// ProviderInfo describes one selectable provider and its defaults for the
// settings UI. It never carries credentials.
type ProviderInfo struct {
	ID           string `json:"id"`
	Label        string `json:"label"`
	DefaultModel string `json:"defaultModel"`
	DefaultURL   string `json:"defaultUrl"`
	RequiresKey  bool   `json:"requiresKey"`
}

// Providers returns the static provider catalog, in display order.
func Providers() []ProviderInfo {
	return []ProviderInfo{
		{ID: ProviderOpenAI, Label: "OpenAI-compatible", DefaultModel: "gpt-4o-mini", DefaultURL: "https://api.openai.com/v1", RequiresKey: true},
		{ID: ProviderAnthropic, Label: "Anthropic", DefaultModel: "claude-sonnet-4-5", DefaultURL: "https://api.anthropic.com", RequiresKey: true},
		{ID: ProviderOllama, Label: "Ollama (local)", DefaultModel: "llama3.1", DefaultURL: "http://127.0.0.1:11434", RequiresKey: false},
	}
}

// ProviderInfoByID looks a provider up in the catalog.
func ProviderInfoByID(id string) (ProviderInfo, bool) {
	for _, p := range Providers() {
		if p.ID == id {
			return p, true
		}
	}
	return ProviderInfo{}, false
}

// ProviderConfig is the persisted assistant configuration. It deliberately has
// no API-key field: keys live in the environment or in Ansible Vault, and this
// struct only ever stores the NAME of the vault variable that holds one.
type ProviderConfig struct {
	Provider            string  `json:"provider"`
	Model               string  `json:"model"`
	BaseURL             string  `json:"baseUrl"`
	APIKeyVaultSecretID string  `json:"apiKeyVaultSecretId"`
	MaxTokens           int     `json:"maxTokens"`
	Temperature         float64 `json:"temperature"`
	SystemPrompt        string  `json:"systemPrompt"`
}

// DefaultProviderConfig returns the out-of-the-box configuration (local Ollama,
// no key required).
func DefaultProviderConfig() ProviderConfig {
	return ProviderConfig{
		Provider:    ProviderOllama,
		Model:       "llama3.1",
		MaxTokens:   2048,
		Temperature: 0.2,
	}
}

// NormalizeProviderConfig validates cfg and fills in provider defaults. It
// returns an error for an unknown provider, a non-http(s) base URL, or values
// outside their supported ranges.
func NormalizeProviderConfig(cfg ProviderConfig) (ProviderConfig, error) {
	cfg.Provider = strings.ToLower(strings.TrimSpace(cfg.Provider))
	if cfg.Provider == "" {
		cfg.Provider = ProviderOllama
	}
	info, ok := ProviderInfoByID(cfg.Provider)
	if !ok {
		return ProviderConfig{}, fmt.Errorf("unknown assistant provider %q (want openai, anthropic or ollama)", cfg.Provider)
	}

	cfg.Model = strings.TrimSpace(cfg.Model)
	if cfg.Model == "" {
		cfg.Model = info.DefaultModel
	}

	cfg.BaseURL = strings.TrimSpace(cfg.BaseURL)
	if cfg.BaseURL == "" {
		cfg.BaseURL = info.DefaultURL
	}
	u, err := url.Parse(cfg.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ProviderConfig{}, fmt.Errorf("assistant base URL %q must be an absolute http(s) URL", cfg.BaseURL)
	}

	cfg.APIKeyVaultSecretID = strings.TrimSpace(cfg.APIKeyVaultSecretID)

	if cfg.MaxTokens == 0 {
		cfg.MaxTokens = 2048
	}
	if cfg.MaxTokens < 64 || cfg.MaxTokens > 32768 {
		return ProviderConfig{}, fmt.Errorf("assistant maxTokens %d out of range (64-32768)", cfg.MaxTokens)
	}
	if cfg.Temperature < 0 || cfg.Temperature > 2 {
		return ProviderConfig{}, fmt.Errorf("assistant temperature %.2f out of range (0-2)", cfg.Temperature)
	}
	cfg.SystemPrompt = strings.TrimSpace(cfg.SystemPrompt)
	if len(cfg.SystemPrompt) > 4000 {
		return ProviderConfig{}, fmt.Errorf("assistant system prompt is too long (%d bytes, max 4000)", len(cfg.SystemPrompt))
	}
	return cfg, nil
}

// ProviderView is the credential-safe configuration the settings UI receives.
// It reports whether a key is configured and where it comes from, never the
// key itself.
type ProviderView struct {
	ProviderConfig
	Providers        []ProviderInfo `json:"providers"`
	APIKeyConfigured bool           `json:"apiKeyConfigured"`
	APIKeySource     string         `json:"apiKeySource"` // "env" | "vault" | "none"
	APIKeyHint       string         `json:"apiKeyHint"`   // env var name or vault variable name
	APIKeyMasked     string         `json:"apiKeyMasked"` // "•••••••• (vault: x)" when set
}

// ResolvedProviderConfig is the runtime configuration including the plaintext
// key. APIKey must never be logged or serialized; the struct has no JSON tag
// for it on purpose.
type ResolvedProviderConfig struct {
	ProviderConfig
	APIKey       string
	APIKeySource string
}

// Message roles understood by the engine. Client-supplied history is limited to
// user and assistant; tool messages are only ever created server-side.
const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

// ToolCall is a model-requested tool invocation.
type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// Message is one conversation entry in the provider-neutral format.
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content,omitempty"`
	ToolCalls  []ToolCall `json:"toolCalls,omitempty"`
	ToolCallID string     `json:"toolCallId,omitempty"`
	ToolName   string     `json:"toolName,omitempty"`
}

// ToolSpec is the JSON-schema description advertised to the model.
type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// ProviderChatRequest is what a Provider implementation receives.
type ProviderChatRequest struct {
	Model       string
	System      string
	Messages    []Message
	Tools       []ToolSpec
	MaxTokens   int
	Temperature float64
}

// StreamEvent is the provider-neutral streaming unit emitted by providers.
type StreamEvent struct {
	Type     string    `json:"type"` // "text" | "tool_call" | "done"
	Text     string    `json:"text,omitempty"`
	ToolCall *ToolCall `json:"toolCall,omitempty"`
}

// Event is the SSE event the chat API streams to the browser.
type Event struct {
	Type       string          `json:"type"` // "delta" | "tool_call" | "tool_result" | "error" | "done"
	Text       string          `json:"text,omitempty"`
	ToolCallID string          `json:"toolCallId,omitempty"`
	ToolName   string          `json:"toolName,omitempty"`
	Arguments  json.RawMessage `json:"arguments,omitempty"`
	OK         *bool           `json:"ok,omitempty"`
	Result     any             `json:"result,omitempty"`
	Error      string          `json:"error,omitempty"`
}

// ChatRequest is the browser's chat payload: the visible conversation so far.
type ChatRequest struct {
	Messages []Message `json:"messages"`
}

// MaxChatMessages and message size caps keep one request from exhausting the
// daemon or the model's context.
const (
	MaxChatMessages   = 100
	MaxMessageBytes   = 64 * 1024
	MaxToolResultSize = 128 * 1024
)

// ValidateChatRequest rejects malformed history before any provider is called.
func ValidateChatRequest(req ChatRequest) error {
	if len(req.Messages) == 0 {
		return fmt.Errorf("chat request has no messages")
	}
	if len(req.Messages) > MaxChatMessages {
		return fmt.Errorf("chat request has %d messages (max %d)", len(req.Messages), MaxChatMessages)
	}
	for i, m := range req.Messages {
		if m.Role != RoleUser && m.Role != RoleAssistant {
			return fmt.Errorf("message %d has role %q; only user and assistant history is accepted", i, m.Role)
		}
		if len(m.Content) > MaxMessageBytes {
			return fmt.Errorf("message %d is %d bytes (max %d)", i, len(m.Content), MaxMessageBytes)
		}
		if strings.TrimSpace(m.Content) == "" {
			return fmt.Errorf("message %d is empty", i)
		}
	}
	return nil
}

// ContextSummary is the small, live inventory snapshot injected into the
// system prompt so the model knows what it is looking at.
type ContextSummary struct {
	HostCount    int      `json:"hostCount"`
	HostNames    []string `json:"hostNames,omitempty"`
	ProviderName string   `json:"providerName,omitempty"`
}
