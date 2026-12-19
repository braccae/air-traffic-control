package assistant

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// openAIProvider speaks the OpenAI Chat Completions wire format, which is also
// what vLLM, llama.cpp's server, LM Studio and most hosted gateways expose.
type openAIProvider struct {
	baseURL string
	apiKey  string
	client  *http.Client
}

func (p *openAIProvider) Name() string { return ProviderOpenAI }

type openAIMessage struct {
	Role       string           `json:"role"`
	Content    any              `json:"content,omitempty"`
	ToolCalls  []openAIToolCall `json:"tool_calls,omitempty"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
}

type openAIToolCall struct {
	ID       string             `json:"id"`
	Type     string             `json:"type"`
	Function openAIFunctionCall `json:"function"`
}

type openAIFunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type openAITool struct {
	Type     string         `json:"type"`
	Function openAIToolFunc `json:"function"`
}

type openAIToolFunc struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

func toOpenAIMessages(system string, messages []Message) []openAIMessage {
	out := make([]openAIMessage, 0, len(messages)+1)
	if strings.TrimSpace(system) != "" {
		out = append(out, openAIMessage{Role: "system", Content: system})
	}
	for _, m := range messages {
		switch m.Role {
		case RoleTool:
			out = append(out, openAIMessage{Role: "tool", Content: m.Content, ToolCallID: m.ToolCallID})
		case RoleAssistant:
			msg := openAIMessage{Role: "assistant"}
			if m.Content != "" {
				msg.Content = m.Content
			}
			for _, tc := range m.ToolCalls {
				args := string(tc.Arguments)
				if args == "" {
					args = "{}"
				}
				msg.ToolCalls = append(msg.ToolCalls, openAIToolCall{
					ID:       tc.ID,
					Type:     "function",
					Function: openAIFunctionCall{Name: tc.Name, Arguments: args},
				})
			}
			out = append(out, msg)
		default:
			out = append(out, openAIMessage{Role: "user", Content: m.Content})
		}
	}
	return out
}

func toOpenAITools(tools []ToolSpec) []openAITool {
	out := make([]openAITool, 0, len(tools))
	for _, t := range tools {
		params := t.Parameters
		if len(params) == 0 {
			params = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		out = append(out, openAITool{Type: "function", Function: openAIToolFunc{
			Name: t.Name, Description: t.Description, Parameters: params,
		}})
	}
	return out
}

type openAIChunk struct {
	Choices []struct {
		Delta struct {
			Content   string `json:"content"`
			ToolCalls []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

func (p *openAIProvider) Stream(ctx context.Context, req ProviderChatRequest, emit func(StreamEvent) error) error {
	payload := map[string]any{
		"model":    req.Model,
		"messages": toOpenAIMessages(req.System, req.Messages),
		"stream":   true,
	}
	if len(req.Tools) > 0 {
		payload["tools"] = toOpenAITools(req.Tools)
	}
	if req.MaxTokens > 0 {
		payload["max_tokens"] = req.MaxTokens
	}
	if req.Temperature > 0 {
		payload["temperature"] = req.Temperature
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("openai: encode request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("openai: build request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	if p.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+p.apiKey)
	}

	resp, err := p.client.Do(httpReq)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return fmt.Errorf("openai provider unreachable at %s: %w", p.baseURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return providerHTTPError("openai", resp.StatusCode, raw)
	}

	type acc struct {
		id   string
		name string
		args strings.Builder
	}
	calls := map[int]*acc{}
	order := []int{}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}
		var chunk openAIChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return fmt.Errorf("openai: decode stream chunk: %w", err)
		}
		if chunk.Error != nil {
			return fmt.Errorf("openai provider error: %s", chunk.Error.Message)
		}
		for _, choice := range chunk.Choices {
			if err := emitText(emit, choice.Delta.Content); err != nil {
				return err
			}
			for _, tc := range choice.Delta.ToolCalls {
				entry, ok := calls[tc.Index]
				if !ok {
					entry = &acc{}
					calls[tc.Index] = entry
					order = append(order, tc.Index)
				}
				if tc.ID != "" {
					entry.id = tc.ID
				}
				entry.name += tc.Function.Name
				entry.args.WriteString(tc.Function.Arguments)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("openai: read stream: %w", err)
	}

	for i, idx := range order {
		entry := calls[idx]
		id := entry.id
		if id == "" {
			id = fmt.Sprintf("call_%d", i)
		}
		args := entry.args.String()
		if strings.TrimSpace(args) == "" {
			args = "{}"
		}
		if err := emitToolCall(emit, ToolCall{ID: id, Name: entry.name, Arguments: json.RawMessage(args)}); err != nil {
			return err
		}
	}
	if emit != nil {
		return emit(StreamEvent{Type: "done"})
	}
	return nil
}
