package assistant

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestParseToolArguments(t *testing.T) {
	tests := []struct {
		name string
		raw  json.RawMessage
		want map[string]any
	}{
		{name: "nil raw", raw: nil, want: map[string]any{}},
		{name: "empty raw", raw: json.RawMessage{}, want: map[string]any{}},
		{name: "invalid json keeps the raw text", raw: json.RawMessage("{bad"), want: map[string]any{"_raw": "{bad"}},
		{name: "object json is parsed", raw: json.RawMessage(`{"a":1,"b":"two"}`), want: map[string]any{"a": float64(1), "b": "two"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseToolArguments(tt.raw)
			if got == nil {
				t.Fatal("parseToolArguments returned a nil map")
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("parseToolArguments(%q) = %#v, want %#v", tt.raw, got, tt.want)
			}
		})
	}
}

func TestToAnthropicMessages(t *testing.T) {
	t.Run("empty assistant turn is dropped", func(t *testing.T) {
		if got := toAnthropicMessages([]Message{{Role: RoleAssistant}}); len(got) != 0 {
			t.Fatalf("toAnthropicMessages = %#v, want no turns", got)
		}
	})

	t.Run("consecutive user turns merge", func(t *testing.T) {
		got := toAnthropicMessages([]Message{
			{Role: RoleUser, Content: "first"},
			{Role: RoleUser, Content: "second"},
		})
		want := []anthropicMessage{{Role: "user", Content: []anthropicBlock{
			{"type": "text", "text": "first"},
			{"type": "text", "text": "second"},
		}}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("toAnthropicMessages = %#v, want %#v", got, want)
		}
	})

	t.Run("assistant text and tool use", func(t *testing.T) {
		got := toAnthropicMessages([]Message{{
			Role:      RoleAssistant,
			Content:   "thinking",
			ToolCalls: []ToolCall{{ID: "toolu_1", Name: "list_hosts", Arguments: json.RawMessage(`{"query":"web"}`)}},
		}})
		want := []anthropicMessage{{Role: "assistant", Content: []anthropicBlock{
			{"type": "text", "text": "thinking"},
			{"type": "tool_use", "id": "toolu_1", "name": "list_hosts", "input": map[string]any{"query": "web"}},
		}}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("toAnthropicMessages = %#v, want %#v", got, want)
		}
	})

	t.Run("tool message becomes a user tool_result turn", func(t *testing.T) {
		got := toAnthropicMessages([]Message{{Role: RoleTool, ToolCallID: "toolu_1", Content: "two hosts"}})
		want := []anthropicMessage{{Role: "user", Content: []anthropicBlock{
			{"type": "tool_result", "tool_use_id": "toolu_1", "content": "two hosts"},
		}}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("toAnthropicMessages = %#v, want %#v", got, want)
		}
	})
}

func TestToAnthropicToolsDefaultsMissingSchema(t *testing.T) {
	got := toAnthropicTools([]ToolSpec{{Name: "ping", Description: "Ping"}})
	want := []anthropicBlock{{
		"name":         "ping",
		"description":  "Ping",
		"input_schema": json.RawMessage(`{"type":"object","properties":{}}`),
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("toAnthropicTools = %#v, want %#v", got, want)
	}
}
