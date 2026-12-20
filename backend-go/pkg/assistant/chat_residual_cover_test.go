package assistant

// Internal coverage for the residual engine arms.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

type residualTurn struct {
	text  string
	calls []ToolCall
}

// residualProvider replays turns and repeats the last one forever.
type residualProvider struct {
	turns []residualTurn
	calls int
	seen  []ProviderChatRequest
}

func (p *residualProvider) Name() string { return "residual" }

func (p *residualProvider) Stream(_ context.Context, req ProviderChatRequest, emit func(StreamEvent) error) error {
	p.seen = append(p.seen, req)
	idx := p.calls
	p.calls++
	var turn residualTurn
	if len(p.turns) > 0 {
		if idx < len(p.turns) {
			turn = p.turns[idx]
		} else {
			turn = p.turns[len(p.turns)-1]
		}
	}
	if turn.text != "" {
		if err := emit(StreamEvent{Type: "text", Text: turn.text}); err != nil {
			return err
		}
	}
	for i := range turn.calls {
		if err := emit(StreamEvent{Type: "tool_call", ToolCall: &turn.calls[i]}); err != nil {
			return err
		}
	}
	return nil
}

type residualFactory struct {
	provider Provider
	err      error
}

func (f residualFactory) New(ResolvedProviderConfig) (Provider, error) {
	return f.provider, f.err
}

func residualChat(text string) ChatRequest {
	return ChatRequest{Messages: []Message{{Role: RoleUser, Content: text}}}
}

func noopEmit(Event) error { return nil }

// residualEngine wires an engine over the memory store with a scripted provider.
func residualEngine(t *testing.T, turns ...residualTurn) (*Engine, *residualProvider) {
	t.Helper()
	provider := &residualProvider{turns: turns}
	tools, err := NewReadOnlyRegistry(&residualDataSource{})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	engine := NewEngine(NewConfigService(ConfigServiceOptions{
		Store: NewMemoryConfigStore(),
		Env:   func(string) string { return "" },
	}), tools)
	engine.Factory = residualFactory{provider: provider}
	return engine, provider
}

func TestNewEngineDefaults(t *testing.T) {
	config := NewConfigService(ConfigServiceOptions{Store: NewMemoryConfigStore()})
	tools := NewRegistry()
	engine := NewEngine(config, tools)
	if engine.Config != config || engine.Tools != tools {
		t.Errorf("engine did not keep its dependencies: %+v", engine)
	}
	if _, ok := engine.Factory.(DefaultProviderFactory); !ok {
		t.Errorf("Factory = %T, want DefaultProviderFactory", engine.Factory)
	}
	if engine.MaxToolRounds != 4 {
		t.Errorf("MaxToolRounds = %d, want 4", engine.MaxToolRounds)
	}
}

func TestEngineRunWithoutConfig(t *testing.T) {
	err := (&Engine{}).Run(context.Background(), residualChat("hi"), noopEmit)
	if err == nil || !strings.Contains(err.Error(), "assistant is not configured") {
		t.Errorf("Run error = %v, want assistant is not configured", err)
	}
}

func TestEngineRunConfigStoreError(t *testing.T) {
	engine := &Engine{Config: NewConfigService(ConfigServiceOptions{
		Store: failingConfigStore{loadErr: errors.New("store offline")},
		Env:   func(string) string { return "" },
	})}
	err := engine.Run(context.Background(), residualChat("hi"), noopEmit)
	if err == nil || !strings.Contains(err.Error(), "store offline") {
		t.Errorf("Run error = %v, want the store error", err)
	}
}

func TestEngineRunFallsBackToDefaultFactory(t *testing.T) {
	engine := &Engine{Config: NewConfigService(ConfigServiceOptions{
		Store: NewMemoryConfigStore(),
		Env:   func(string) string { return "" },
	})}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := engine.Run(ctx, residualChat("hi"), noopEmit)
	// The real Ollama provider is built and its request is canceled before any
	// connection is attempted; a nil Factory would otherwise panic at New.
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run error = %v, want context.Canceled from the default provider", err)
	}
}

func TestEngineRunDefaultsMaxToolRounds(t *testing.T) {
	engine, provider := residualEngine(t,
		residualTurn{calls: []ToolCall{{Name: "echo_tool", Arguments: json.RawMessage(`{}`)}}},
	)
	if err := engine.Tools.Register(Tool{
		Spec:    ToolSpec{Name: "echo_tool"},
		Handler: func(context.Context, json.RawMessage) (any, error) { return map[string]any{"ok": true}, nil },
	}); err != nil {
		t.Fatalf("register tool: %v", err)
	}
	engine.MaxToolRounds = 0

	err := engine.Run(context.Background(), residualChat("loop"), noopEmit)
	if err == nil || !strings.Contains(err.Error(), "used 4 tool rounds") {
		t.Fatalf("Run error = %v, want the four-round cap message", err)
	}
	if provider.calls != 4 {
		t.Errorf("provider calls = %d, want 4", provider.calls)
	}
}

func TestEngineRunPropagatesEmitErrors(t *testing.T) {
	boom := errors.New("emit refused")
	echoTurn := residualTurn{calls: []ToolCall{{Name: "echo_tool", Arguments: json.RawMessage(`{}`)}}}
	cases := []struct {
		failOn string
		turns  []residualTurn
		setup  func(*testing.T, *Engine)
	}{
		{"delta", []residualTurn{{text: "hello"}}, nil},
		{"tool_call", []residualTurn{echoTurn}, registerEchoTool},
		{"tool_result", []residualTurn{echoTurn}, registerEchoTool},
	}
	for _, tc := range cases {
		t.Run(tc.failOn, func(t *testing.T) {
			engine, _ := residualEngine(t, tc.turns...)
			if tc.setup != nil {
				tc.setup(t, engine)
			}
			err := engine.Run(context.Background(), residualChat("hi"), func(ev Event) error {
				if ev.Type == tc.failOn {
					return boom
				}
				return nil
			})
			if !errors.Is(err, boom) {
				t.Fatalf("Run error = %v, want the emit error", err)
			}
		})
	}
}

func registerEchoTool(t *testing.T, engine *Engine) {
	t.Helper()
	if err := engine.Tools.Register(Tool{
		Spec:    ToolSpec{Name: "echo_tool"},
		Handler: func(context.Context, json.RawMessage) (any, error) { return map[string]any{"ok": true}, nil },
	}); err != nil {
		t.Fatalf("register echo tool: %v", err)
	}
}

// flakyMarshaler encodes once and then fails, so the second marshal of the
// same tool result (the chat.go:140 guard) errors: truncateToolResult itself
// always returns a marshalable value.
type flakyMarshaler struct{ calls int }

func (m *flakyMarshaler) MarshalJSON() ([]byte, error) {
	m.calls++
	if m.calls > 1 {
		return nil, errors.New("marshal refused")
	}
	return []byte(`{"ok":true}`), nil
}

func TestEngineToolResultMarshalFallback(t *testing.T) {
	engine, provider := residualEngine(t,
		residualTurn{calls: []ToolCall{{ID: "call_1", Name: "flaky_tool", Arguments: json.RawMessage(`{}`)}}},
		residualTurn{text: "done"},
	)
	if err := engine.Tools.Register(Tool{
		Spec:    ToolSpec{Name: "flaky_tool"},
		Handler: func(context.Context, json.RawMessage) (any, error) { return &flakyMarshaler{}, nil },
	}); err != nil {
		t.Fatalf("register flaky tool: %v", err)
	}

	if err := engine.Run(context.Background(), residualChat("hi"), noopEmit); err != nil {
		t.Fatalf("Run error = %v, want the turn to continue after the marshal fallback", err)
	}
	if provider.calls != 2 {
		t.Fatalf("provider calls = %d, want 2", provider.calls)
	}
	messages := provider.seen[1].Messages
	last := messages[len(messages)-1]
	if last.Role != RoleTool || last.Content != `{"error":"tool result could not be encoded"}` {
		t.Errorf("tool message = %+v, want the encoded fallback", last)
	}
}

func TestTruncateToolResultResidual(t *testing.T) {
	t.Run("unmarshalable payload", func(t *testing.T) {
		got := truncateToolResult(make(chan int))
		m, ok := got.(map[string]any)
		if !ok || m["error"] != "tool result could not be encoded" {
			t.Fatalf("truncateToolResult(channel) = %#v, want the error map", got)
		}
	})

	t.Run("large payload", func(t *testing.T) {
		got := truncateToolResult(strings.Repeat("a", MaxToolResultSize+10))
		m, ok := got.(map[string]any)
		if !ok {
			t.Fatalf("truncateToolResult(large string) = %T, want a map", got)
		}
		if m["truncated"] != true {
			t.Errorf("truncated = %v, want true", m["truncated"])
		}
		preview, _ := m["preview"].(string)
		if len(preview) != MaxToolResultSize {
			t.Errorf("preview = %d bytes, want %d", len(preview), MaxToolResultSize)
		}
		note, _ := m["note"].(string)
		if !strings.Contains(note, "only the first") {
			t.Errorf("note = %q, want the truncation explanation", note)
		}
	})
}
