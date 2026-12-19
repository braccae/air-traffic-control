package assistant_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/assistant"
)

// collect drains a provider stream into text + tool calls.
func collect(t *testing.T, p assistant.Provider, req assistant.ProviderChatRequest) (string, []assistant.ToolCall) {
	t.Helper()
	var text strings.Builder
	var calls []assistant.ToolCall
	err := p.Stream(context.Background(), req, func(ev assistant.StreamEvent) error {
		switch ev.Type {
		case "text":
			text.WriteString(ev.Text)
		case "tool_call":
			if ev.ToolCall != nil {
				calls = append(calls, *ev.ToolCall)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	return text.String(), calls
}

func testTools() []assistant.ToolSpec {
	return []assistant.ToolSpec{{
		Name:        "list_hosts",
		Description: "List hosts",
		Parameters:  json.RawMessage(`{"type":"object","properties":{}}`),
	}}
}

func TestOpenAIProviderStreamsTextAndToolCalls(t *testing.T) {
	var gotBody map[string]any
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			t.Errorf("path = %q", r.URL.Path)
		}
		gotAuth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hel\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"lo\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"function\":{\"name\":\"list_hosts\",\"arguments\":\"{\\\"query\\\":\"}}]}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"\\\"web\\\"}\"}}]}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	p, err := assistant.NewProvider(assistant.ProviderOpenAI, srv.URL+"/", "test-key", srv.Client())
	if err != nil {
		t.Fatalf("new provider: %v", err)
	}
	text, calls := collect(t, p, assistant.ProviderChatRequest{
		Model:    "gpt-test",
		System:   "be brief",
		Messages: []assistant.Message{{Role: "user", Content: "hi"}},
		Tools:    testTools(),
	})
	if text != "Hello" {
		t.Errorf("text = %q, want Hello", text)
	}
	if len(calls) != 1 || calls[0].Name != "list_hosts" || string(calls[0].Arguments) != `{"query":"web"}` {
		t.Fatalf("calls = %+v", calls)
	}
	if gotAuth != "Bearer test-key" {
		t.Errorf("Authorization = %q", gotAuth)
	}
	if gotBody["model"] != "gpt-test" || gotBody["stream"] != true {
		t.Errorf("body = %+v", gotBody)
	}
	if _, ok := gotBody["tools"]; !ok {
		t.Errorf("tools missing from request body")
	}
}

func TestAnthropicProviderStreamsTextAndToolUse(t *testing.T) {
	var gotKey, gotVersion string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			t.Errorf("path = %q", r.URL.Path)
		}
		gotKey = r.Header.Get("x-api-key")
		gotVersion = r.Header.Get("anthropic-version")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hi\"}}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"list_hosts\",\"input\":{}}}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"query\\\":\\\"web\\\"}\"}}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"content_block_stop\",\"index\":1}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"message_stop\"}\n\n")
	}))
	defer srv.Close()

	p, err := assistant.NewProvider(assistant.ProviderAnthropic, srv.URL, "test-key", srv.Client())
	if err != nil {
		t.Fatalf("new provider: %v", err)
	}
	text, calls := collect(t, p, assistant.ProviderChatRequest{
		Model:     "claude-test",
		System:    "be brief",
		Messages:  []assistant.Message{{Role: "user", Content: "hi"}},
		Tools:     testTools(),
		MaxTokens: 128,
	})
	if text != "Hi" {
		t.Errorf("text = %q, want Hi", text)
	}
	if len(calls) != 1 || calls[0].Name != "list_hosts" || string(calls[0].Arguments) != `{"query":"web"}` {
		t.Fatalf("calls = %+v", calls)
	}
	if gotKey != "test-key" || gotVersion != "2023-06-01" {
		t.Errorf("headers key=%q version=%q", gotKey, gotVersion)
	}
	if gotBody["system"] != "be brief" {
		t.Errorf("system = %v", gotBody["system"])
	}
}

func TestOllamaProviderStreamsNDJSON(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/chat" {
			t.Errorf("path = %q", r.URL.Path)
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "application/x-ndjson")
		fmt.Fprint(w, `{"message":{"role":"assistant","content":"Hi "},"done":false}`+"\n")
		fmt.Fprint(w, `{"message":{"role":"assistant","content":"there","tool_calls":[{"function":{"name":"list_hosts","arguments":{"query":"web"}}}]},"done":false}`+"\n")
		fmt.Fprint(w, `{"message":{"role":"assistant","content":""},"done":true}`+"\n")
	}))
	defer srv.Close()

	p, err := assistant.NewProvider(assistant.ProviderOllama, srv.URL, "", srv.Client())
	if err != nil {
		t.Fatalf("new provider: %v", err)
	}
	text, calls := collect(t, p, assistant.ProviderChatRequest{
		Model:    "llama-test",
		Messages: []assistant.Message{{Role: "user", Content: "hi"}},
		Tools:    testTools(),
	})
	if text != "Hi there" {
		t.Errorf("text = %q, want 'Hi there'", text)
	}
	if len(calls) != 1 || calls[0].Name != "list_hosts" || string(calls[0].Arguments) != `{"query":"web"}` {
		t.Fatalf("calls = %+v", calls)
	}
	if gotBody["model"] != "llama-test" || gotBody["stream"] != true {
		t.Errorf("body = %+v", gotBody)
	}
}

func TestProviderHTTPErrorIsActionable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":{"message":"bad key"}}`)
	}))
	defer srv.Close()

	p, err := assistant.NewProvider(assistant.ProviderOpenAI, srv.URL, "wrong", srv.Client())
	if err != nil {
		t.Fatalf("new provider: %v", err)
	}
	err = p.Stream(context.Background(), assistant.ProviderChatRequest{Model: "m"}, func(assistant.StreamEvent) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "bad key") {
		t.Fatalf("error = %v", err)
	}
	if strings.Contains(err.Error(), "wrong") {
		t.Fatalf("error leaked the API key: %v", err)
	}
}

func TestProviderUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close()

	p, err := assistant.NewProvider(assistant.ProviderOllama, url, "", nil)
	if err != nil {
		t.Fatalf("new provider: %v", err)
	}
	err = p.Stream(context.Background(), assistant.ProviderChatRequest{Model: "m"}, func(assistant.StreamEvent) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "unreachable") {
		t.Fatalf("error = %v", err)
	}
}

func TestNewProviderRejectsUnknown(t *testing.T) {
	if _, err := assistant.NewProvider("gemini", "http://x", "", nil); err == nil {
		t.Fatal("expected unknown provider error")
	}
}
