package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// chatTimeout bounds one streaming chat turn (including tool rounds) so a
// provider that accepts the connection and then stalls cannot hold the handler
// forever.
const chatTimeout = 10 * time.Minute

// testTimeout bounds the provider connectivity check.
const testTimeout = 30 * time.Second

// APIOptions wires the assistant HTTP API.
type APIOptions struct {
	// ConfigStore persists provider configuration (required).
	ConfigStore ConfigStore
	// DataSource backs the read-only tools (required).
	DataSource DataSource
	// Env reads environment variables (defaults to os.Getenv).
	Env func(string) string
	// Vault resolves a vault variable name to an API key (optional).
	Vault SecretResolver
	// ValidateRef validates a vault reference before it is saved (optional).
	ValidateRef func(string) error
	// Factory builds providers (defaults to the real HTTP providers).
	Factory ProviderFactory
	// ContextProvider supplies the live inventory summary for the prompt.
	ContextProvider func(ctx context.Context) (ContextSummary, error)
}

// API serves the assistant endpoints.
type API struct {
	config  *ConfigService
	engine  *Engine
	factory ProviderFactory
	data    DataSource
}

// NewAPI validates dependencies and builds the assistant API.
func NewAPI(opts APIOptions) (*API, error) {
	if opts.ConfigStore == nil {
		return nil, fmt.Errorf("assistant API requires a configuration store")
	}
	if opts.DataSource == nil {
		return nil, fmt.Errorf("assistant API requires a data source")
	}
	config := NewConfigService(ConfigServiceOptions{
		Store:       opts.ConfigStore,
		Env:         opts.Env,
		Vault:       opts.Vault,
		ValidateRef: opts.ValidateRef,
	})
	factory := opts.Factory
	if factory == nil {
		factory = DefaultProviderFactory{}
	}
	engine := &Engine{
		Config:          config,
		Tools:           nil, // set below
		Factory:         factory,
		ContextProvider: opts.ContextProvider,
		MaxToolRounds:   4,
	}
	tools, err := NewReadOnlyRegistry(opts.DataSource)
	if err != nil {
		return nil, err
	}
	engine.Tools = tools
	return &API{config: config, engine: engine, factory: factory, data: opts.DataSource}, nil
}

// Register mounts the assistant routes on mux.
func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("/api/assistant/config", a.handleConfig)
	mux.HandleFunc("/api/assistant/tools", a.handleTools)
	mux.HandleFunc("/api/assistant/chat", a.handleChat)
	mux.HandleFunc("/api/assistant/test", a.handleTest)
}

// Engine exposes the orchestration engine (tests and embedding).
func (a *API) Engine() *Engine { return a.engine }

// Config exposes the configuration service.
func (a *API) Config() *ConfigService { return a.config }

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, format string, args ...any) {
	writeJSON(w, status, map[string]any{"success": false, "error": fmt.Sprintf(format, args...)})
}

func (a *API) handleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		view, err := a.config.View(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, "%v", err)
			return
		}
		writeJSON(w, http.StatusOK, view)
	case http.MethodPut:
		var cfg ProviderConfig
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&cfg); err != nil {
			writeError(w, http.StatusBadRequest, "invalid assistant configuration: %v", err)
			return
		}
		view, err := a.config.Save(r.Context(), cfg)
		if err != nil {
			writeError(w, http.StatusBadRequest, "%v", err)
			return
		}
		writeJSON(w, http.StatusOK, view)
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (a *API) handleTools(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"tools":    a.engine.Tools.Specs(),
		"count":    len(a.engine.Tools.Specs()),
		"readOnly": true,
	})
}

func (a *API) handleChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req ChatRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid chat request: %v", err)
		return
	}
	if err := ValidateChatRequest(req); err != nil {
		writeError(w, http.StatusBadRequest, "%v", err)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming is not supported by this server")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	emit := func(ev Event) error {
		payload, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", payload); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	}

	ctx, cancel := context.WithTimeout(r.Context(), chatTimeout)
	defer cancel()

	if err := a.engine.Run(ctx, req, emit); err != nil {
		_ = emit(Event{Type: "error", Error: err.Error()})
	}
	_ = emit(Event{Type: "done"})
}

func (a *API) handleTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), testTimeout)
	defer cancel()

	resolved, err := a.config.Resolve(ctx)
	if err != nil {
		writeError(w, http.StatusBadRequest, "%v", err)
		return
	}
	provider, err := a.factory.New(resolved)
	if err != nil {
		writeError(w, http.StatusBadRequest, "%v", err)
		return
	}
	var reply strings.Builder
	err = provider.Stream(ctx, ProviderChatRequest{
		Model:     resolved.Model,
		System:    "You are a connectivity check. Answer with one word.",
		Messages:  []Message{{Role: RoleUser, Content: "Reply with the single word: pong"}},
		MaxTokens: 16,
	}, func(ev StreamEvent) error {
		if ev.Type == "text" {
			reply.WriteString(ev.Text)
		}
		return nil
	})
	if err != nil {
		writeError(w, http.StatusBadGateway, "assistant provider check failed: %v", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success":  true,
		"provider": resolved.Provider,
		"model":    resolved.Model,
		"reply":    strings.TrimSpace(reply.String()),
	})
}
