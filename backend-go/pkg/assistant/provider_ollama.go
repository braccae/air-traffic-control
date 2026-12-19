package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// ollamaProvider speaks Ollama's native /api/chat NDJSON protocol, which is the
// shape a local homelab model server exposes.
type ollamaProvider struct {
	baseURL string
	apiKey  string // optional: only set when the local server is behind auth
	client  *http.Client
}

func (p *ollamaProvider) Name() string { return ProviderOllama }

type ollamaMessage struct {
	Role      string           `json:"role"`
	Content   string           `json:"content"`
	ToolCalls []ollamaToolCall `json:"tool_calls,omitempty"`
	ToolName  string           `json:"tool_name,omitempty"`
}

type ollamaToolCall struct {
	Function struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

type ollamaTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"function"`
}

func toOllamaMessages(system string, messages []Message) []ollamaMessage {
	out := make([]ollamaMessage, 0, len(messages)+1)
	if strings.TrimSpace(system) != "" {
		out = append(out, ollamaMessage{Role: "system", Content: system})
	}
	for _, m := range messages {
		switch m.Role {
		case RoleTool:
			out = append(out, ollamaMessage{Role: "tool", Content: m.Content, ToolName: m.ToolName})
		case RoleAssistant:
			msg := ollamaMessage{Role: "assistant", Content: m.Content}
			for _, tc := range m.ToolCalls {
				var call ollamaToolCall
				call.Function.Name = tc.Name
				call.Function.Arguments = tc.Arguments
				if len(call.Function.Arguments) == 0 {
					call.Function.Arguments = json.RawMessage(`{}`)
				}
				msg.ToolCalls = append(msg.ToolCalls, call)
			}
			out = append(out, msg)
		default:
			out = append(out, ollamaMessage{Role: "user", Content: m.Content})
		}
	}
	return out
}

func toOllamaTools(tools []ToolSpec) []ollamaTool {
	out := make([]ollamaTool, 0, len(tools))
	for _, t := range tools {
		var ot ollamaTool
		ot.Type = "function"
		ot.Function.Name = t.Name
		ot.Function.Description = t.Description
		params := t.Parameters
		if len(params) == 0 {
			params = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		ot.Function.Parameters = params
		out = append(out, ot)
	}
	return out
}

type ollamaChunk struct {
	Message struct {
		Role      string           `json:"role"`
		Content   string           `json:"content"`
		ToolCalls []ollamaToolCall `json:"tool_calls"`
	} `json:"message"`
	Done  bool   `json:"done"`
	Error string `json:"error"`
}

func (p *ollamaProvider) Stream(ctx context.Context, req ProviderChatRequest, emit func(StreamEvent) error) error {
	options := map[string]any{}
	if req.Temperature > 0 {
		options["temperature"] = req.Temperature
	}
	if req.MaxTokens > 0 {
		options["num_predict"] = req.MaxTokens
	}
	payload := map[string]any{
		"model":    req.Model,
		"messages": toOllamaMessages(req.System, req.Messages),
		"stream":   true,
	}
	if len(options) > 0 {
		payload["options"] = options
	}
	if len(req.Tools) > 0 {
		payload["tools"] = toOllamaTools(req.Tools)
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("ollama: encode request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/api/chat", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("ollama: build request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/x-ndjson")
	if p.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+p.apiKey)
	}

	resp, err := p.client.Do(httpReq)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return fmt.Errorf("ollama provider unreachable at %s: %w", p.baseURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return providerHTTPError("ollama", resp.StatusCode, raw)
	}

	var pending []ToolCall
	dec := json.NewDecoder(resp.Body)
	for {
		var chunk ollamaChunk
		err := dec.Decode(&chunk)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("ollama: decode stream chunk: %w", err)
		}
		if chunk.Error != "" {
			return fmt.Errorf("ollama provider error: %s", chunk.Error)
		}
		if err := emitText(emit, chunk.Message.Content); err != nil {
			return err
		}
		for i, tc := range chunk.Message.ToolCalls {
			args := tc.Function.Arguments
			if len(args) == 0 {
				args = json.RawMessage(`{}`)
			}
			pending = append(pending, ToolCall{
				ID:        fmt.Sprintf("call_%d_%d", len(pending), i),
				Name:      tc.Function.Name,
				Arguments: args,
			})
		}
		if chunk.Done {
			break
		}
	}

	for _, call := range pending {
		if err := emitToolCall(emit, call); err != nil {
			return err
		}
	}
	if emit != nil {
		return emit(StreamEvent{Type: "done"})
	}
	return nil
}
