package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Engine drives one chat turn: it resolves configuration, assembles the prompt,
// streams model output, executes read-only tool calls through the registry and
// feeds their results back until the model answers.
type Engine struct {
	Config          *ConfigService
	Tools           *Registry
	Factory         ProviderFactory
	ContextProvider func(ctx context.Context) (ContextSummary, error)
	MaxToolRounds   int
}

// NewEngine builds an engine with the real provider factory.
func NewEngine(config *ConfigService, tools *Registry) *Engine {
	return &Engine{
		Config:        config,
		Tools:         tools,
		Factory:       DefaultProviderFactory{},
		MaxToolRounds: 4,
	}
}

// Run streams one turn to emit. Events are: "delta" (assistant text),
// "tool_call" and "tool_result" (one per executed read-only tool) and "error".
// The handler emits the final "done".
func (e *Engine) Run(ctx context.Context, req ChatRequest, emit func(Event) error) error {
	if err := ValidateChatRequest(req); err != nil {
		return err
	}
	if e.Config == nil {
		return fmt.Errorf("assistant is not configured")
	}
	resolved, err := e.Config.Resolve(ctx)
	if err != nil {
		return err
	}
	factory := e.Factory
	if factory == nil {
		factory = DefaultProviderFactory{}
	}
	provider, err := factory.New(resolved)
	if err != nil {
		return err
	}

	summary := ContextSummary{ProviderName: resolved.Provider}
	if e.ContextProvider != nil {
		if live, err := e.ContextProvider(ctx); err == nil {
			summary = live
			summary.ProviderName = resolved.Provider
		}
	}
	tools := toolChoicePolicy(e.Tools)
	system := BuildSystemPrompt(summary, tools, resolved.SystemPrompt)

	messages := make([]Message, 0, len(req.Messages)+2)
	messages = append(messages, req.Messages...)

	maxRounds := e.MaxToolRounds
	if maxRounds <= 0 {
		maxRounds = 4
	}

	for round := 0; round < maxRounds; round++ {
		var text strings.Builder
		var calls []ToolCall
		err := provider.Stream(ctx, ProviderChatRequest{
			Model:       resolved.Model,
			System:      system,
			Messages:    messages,
			Tools:       tools,
			MaxTokens:   resolved.MaxTokens,
			Temperature: resolved.Temperature,
		}, func(ev StreamEvent) error {
			switch ev.Type {
			case "text":
				text.WriteString(ev.Text)
				if err := emit(Event{Type: "delta", Text: ev.Text}); err != nil {
					return err
				}
			case "tool_call":
				if ev.ToolCall != nil {
					calls = append(calls, *ev.ToolCall)
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		if len(calls) == 0 {
			return nil
		}

		assistantMsg := Message{Role: RoleAssistant, Content: text.String()}
		for i := range calls {
			if calls[i].ID == "" {
				calls[i].ID = fmt.Sprintf("call_%d_%d", round, i)
			}
		}
		assistantMsg.ToolCalls = calls
		messages = append(messages, assistantMsg)

		for _, call := range calls {
			if err := emit(Event{
				Type:       "tool_call",
				ToolCallID: call.ID,
				ToolName:   call.Name,
				Arguments:  call.Arguments,
			}); err != nil {
				return err
			}
			result, toolErr := e.Tools.Execute(ctx, call.Name, call.Arguments)
			ok := toolErr == nil
			event := Event{
				Type:       "tool_result",
				ToolCallID: call.ID,
				ToolName:   call.Name,
				OK:         &ok,
			}
			var payload any
			if toolErr != nil {
				payload = map[string]any{"error": toolErr.Error()}
				event.Error = toolErr.Error()
			} else {
				payload = result
			}
			event.Result = payload
			if err := emit(event); err != nil {
				return err
			}
			encoded, err := json.Marshal(truncateToolResult(payload))
			if err != nil {
				encoded = []byte(`{"error":"tool result could not be encoded"}`)
			}
			messages = append(messages, Message{
				Role:       RoleTool,
				Content:    string(encoded),
				ToolCallID: call.ID,
				ToolName:   call.Name,
			})
		}
	}
	return fmt.Errorf("assistant used %d tool rounds without a final answer; ask a narrower question", maxRounds)
}

// truncateToolResult bounds what is fed back to the model so one huge cached
// blob cannot blow the context window. The full result was already streamed to
// the UI.
func truncateToolResult(result any) any {
	raw, err := json.Marshal(result)
	if err != nil {
		return map[string]any{"error": "tool result could not be encoded"}
	}
	if len(raw) <= MaxToolResultSize {
		return result
	}
	return map[string]any{
		"truncated": true,
		"note":      fmt.Sprintf("tool result was %d bytes; only the first %d are shown", len(raw), MaxToolResultSize),
		"preview":   string(raw[:MaxToolResultSize]),
	}
}
