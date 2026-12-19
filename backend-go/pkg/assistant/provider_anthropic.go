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

// anthropicProvider speaks the Anthropic Messages API.
type anthropicProvider struct {
	baseURL string
	apiKey  string
	client  *http.Client
}

func (p *anthropicProvider) Name() string { return ProviderAnthropic }

const anthropicVersion = "2023-06-01"

type anthropicBlock map[string]any

type anthropicMessage struct {
	Role    string           `json:"role"`
	Content []anthropicBlock `json:"content"`
}

func parseToolArguments(raw json.RawMessage) map[string]any {
	out := map[string]any{}
	if len(raw) == 0 {
		return out
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return map[string]any{"_raw": string(raw)}
	}
	return out
}

// toAnthropicMessages converts neutral history into Anthropic's alternating
// content-block format. Consecutive same-role messages are merged because the
// API rejects two user (or two assistant) turns in a row; tool results are user
// turns carrying tool_result blocks.
func toAnthropicMessages(messages []Message) []anthropicMessage {
	out := make([]anthropicMessage, 0, len(messages))
	appendBlocks := func(role string, blocks ...anthropicBlock) {
		if len(blocks) == 0 {
			return
		}
		if n := len(out); n > 0 && out[n-1].Role == role {
			out[n-1].Content = append(out[n-1].Content, blocks...)
			return
		}
		out = append(out, anthropicMessage{Role: role, Content: blocks})
	}
	for _, m := range messages {
		switch m.Role {
		case RoleAssistant:
			var blocks []anthropicBlock
			if strings.TrimSpace(m.Content) != "" {
				blocks = append(blocks, anthropicBlock{"type": "text", "text": m.Content})
			}
			for _, tc := range m.ToolCalls {
				blocks = append(blocks, anthropicBlock{
					"type":  "tool_use",
					"id":    tc.ID,
					"name":  tc.Name,
					"input": parseToolArguments(tc.Arguments),
				})
			}
			appendBlocks("assistant", blocks...)
		case RoleTool:
			appendBlocks("user", anthropicBlock{
				"type":        "tool_result",
				"tool_use_id": m.ToolCallID,
				"content":     m.Content,
			})
		default:
			appendBlocks("user", anthropicBlock{"type": "text", "text": m.Content})
		}
	}
	return out
}

func toAnthropicTools(tools []ToolSpec) []anthropicBlock {
	out := make([]anthropicBlock, 0, len(tools))
	for _, t := range tools {
		params := t.Parameters
		if len(params) == 0 {
			params = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		out = append(out, anthropicBlock{
			"name":         t.Name,
			"description":  t.Description,
			"input_schema": json.RawMessage(params),
		})
	}
	return out
}

type anthropicStreamEvent struct {
	Type         string `json:"type"`
	Index        int    `json:"index"`
	ContentBlock struct {
		Type  string          `json:"type"`
		ID    string          `json:"id"`
		Name  string          `json:"name"`
		Text  string          `json:"text"`
		Input json.RawMessage `json:"input"`
	} `json:"content_block"`
	Delta struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Error *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

func (p *anthropicProvider) Stream(ctx context.Context, req ProviderChatRequest, emit func(StreamEvent) error) error {
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 1024
	}
	payload := map[string]any{
		"model":      req.Model,
		"max_tokens": maxTokens,
		"messages":   toAnthropicMessages(req.Messages),
		"stream":     true,
	}
	if strings.TrimSpace(req.System) != "" {
		payload["system"] = req.System
	}
	if len(req.Tools) > 0 {
		payload["tools"] = toAnthropicTools(req.Tools)
	}
	if req.Temperature > 0 {
		payload["temperature"] = req.Temperature
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("anthropic: encode request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/v1/messages", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("anthropic: build request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	httpReq.Header.Set("anthropic-version", anthropicVersion)
	if p.apiKey != "" {
		httpReq.Header.Set("x-api-key", p.apiKey)
	}

	resp, err := p.client.Do(httpReq)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return fmt.Errorf("anthropic provider unreachable at %s: %w", p.baseURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return providerHTTPError("anthropic", resp.StatusCode, raw)
	}

	type acc struct {
		id   string
		name string
		args strings.Builder
	}
	blocks := map[int]*acc{}
	order := []int{}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" {
			continue
		}
		var ev anthropicStreamEvent
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			return fmt.Errorf("anthropic: decode stream event: %w", err)
		}
		switch ev.Type {
		case "error":
			if ev.Error != nil {
				return fmt.Errorf("anthropic provider error: %s", ev.Error.Message)
			}
			return fmt.Errorf("anthropic provider error")
		case "content_block_start":
			if ev.ContentBlock.Type == "tool_use" {
				blocks[ev.Index] = &acc{id: ev.ContentBlock.ID, name: ev.ContentBlock.Name}
				order = append(order, ev.Index)
			} else if ev.ContentBlock.Text != "" {
				if err := emitText(emit, ev.ContentBlock.Text); err != nil {
					return err
				}
			}
		case "content_block_delta":
			switch ev.Delta.Type {
			case "text_delta":
				if err := emitText(emit, ev.Delta.Text); err != nil {
					return err
				}
			case "input_json_delta":
				if entry, ok := blocks[ev.Index]; ok {
					entry.args.WriteString(ev.Delta.PartialJSON)
				}
			}
		case "message_stop":
			// handled after the loop
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("anthropic: read stream: %w", err)
	}

	for i, idx := range order {
		entry := blocks[idx]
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
