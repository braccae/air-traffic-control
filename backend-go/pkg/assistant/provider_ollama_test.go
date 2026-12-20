package assistant_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/assistant"
)

// errOllamaEmit is returned by emit callbacks to prove Stream propagates it.
var errOllamaEmit = errors.New("ollama emit stop")

func newOllamaProvider(t *testing.T, baseURL, apiKey string, client *http.Client) assistant.Provider {
	t.Helper()
	p, err := assistant.NewProvider(assistant.ProviderOllama, baseURL, apiKey, client)
	if err != nil {
		t.Fatalf("new provider: %v", err)
	}
	return p
}

// ollamaNDJSONServer serves the given raw NDJSON chunks verbatim, then closes.
func ollamaNDJSONServer(t *testing.T, chunks ...string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		for _, chunk := range chunks {
			fmt.Fprint(w, chunk)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestOllamaProviderName(t *testing.T) {
	p := newOllamaProvider(t, "http://127.0.0.1:1", "", nil)
	if got := p.Name(); got != assistant.ProviderOllama {
		t.Fatalf("Name() = %q, want %q", got, assistant.ProviderOllama)
	}
}

func TestOllamaStreamRequestBody(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		bodies = append(bodies, body)
		w.Header().Set("Content-Type", "application/x-ndjson")
		fmt.Fprint(w, `{"done":true}`+"\n")
	}))
	t.Cleanup(srv.Close)
	p := newOllamaProvider(t, srv.URL, "", srv.Client())

	requests := []assistant.ProviderChatRequest{
		{
			Model:  "llama-test",
			System: "be brief",
			Messages: []assistant.Message{
				{Role: assistant.RoleUser, Content: "hi"},
				{Role: assistant.RoleTool, Content: "42", ToolName: "list_hosts"},
				{Role: assistant.RoleAssistant, Content: "checking", ToolCalls: []assistant.ToolCall{
					{Name: "list_hosts", Arguments: json.RawMessage(`{"query":"web"}`)},
					{Name: "probe"},
				}},
				{Role: assistant.RoleUser, Content: "again"},
			},
			Tools:       []assistant.ToolSpec{{Name: "list_hosts", Description: "List hosts"}},
			Temperature: 0.2,
			MaxTokens:   64,
		},
		{Model: "llama-test"}, // zero-value knobs must not emit an options object
	}
	for i, req := range requests {
		if err := p.Stream(context.Background(), req, nil); err != nil {
			t.Fatalf("request %d: stream: %v", i, err)
		}
	}
	if len(bodies) != len(requests) {
		t.Fatalf("server received %d requests, want %d", len(bodies), len(requests))
	}

	first := bodies[0]
	messages, ok := first["messages"].([]any)
	if !ok || len(messages) != 5 {
		t.Fatalf("messages = %#v, want system + four entries", first["messages"])
	}
	if sys := messages[0].(map[string]any); sys["role"] != "system" || sys["content"] != "be brief" {
		t.Errorf("system message = %#v", sys)
	}
	if tool := messages[2].(map[string]any); tool["role"] != "tool" || tool["tool_name"] != "list_hosts" || tool["content"] != "42" {
		t.Errorf("tool message = %#v", tool)
	}
	asst := messages[3].(map[string]any)
	if asst["role"] != "assistant" || asst["content"] != "checking" {
		t.Errorf("assistant message = %#v", asst)
	}
	calls, ok := asst["tool_calls"].([]any)
	if !ok || len(calls) != 2 {
		t.Fatalf("assistant tool_calls = %#v, want two", asst["tool_calls"])
	}
	fn0 := calls[0].(map[string]any)["function"].(map[string]any)
	if fn0["name"] != "list_hosts" {
		t.Errorf("first call name = %v", fn0["name"])
	}
	if args, _ := fn0["arguments"].(map[string]any); args["query"] != "web" {
		t.Errorf("first call arguments = %#v", fn0["arguments"])
	}
	fn1 := calls[1].(map[string]any)["function"].(map[string]any)
	if args, ok := fn1["arguments"].(map[string]any); !ok || len(args) != 0 {
		t.Errorf("second call arguments = %#v, want an empty object", fn1["arguments"])
	}
	if user := messages[4].(map[string]any); user["role"] != "user" || user["content"] != "again" {
		t.Errorf("user message = %#v", user)
	}

	tools, ok := first["tools"].([]any)
	if !ok || len(tools) != 1 {
		t.Fatalf("tools = %#v, want one entry", first["tools"])
	}
	params, _ := tools[0].(map[string]any)["function"].(map[string]any)["parameters"].(map[string]any)
	if params["type"] != "object" {
		t.Errorf("parameters.type = %v, want object", params["type"])
	}
	if props, ok := params["properties"].(map[string]any); !ok || len(props) != 0 {
		t.Errorf("parameters.properties = %#v, want an empty object", params["properties"])
	}

	opts, ok := first["options"].(map[string]any)
	if !ok {
		t.Fatalf("options missing from request body")
	}
	if opts["temperature"] != 0.2 || opts["num_predict"] != float64(64) {
		t.Errorf("options = %#v, want temperature 0.2 and num_predict 64", opts)
	}
	if _, ok := bodies[1]["options"]; ok {
		t.Errorf("zero-value request carried an options object: %#v", bodies[1]["options"])
	}
}

func TestOllamaStreamEncodeError(t *testing.T) {
	p := newOllamaProvider(t, "http://127.0.0.1:1", "", nil)
	err := p.Stream(context.Background(), assistant.ProviderChatRequest{
		Model: "m",
		Tools: []assistant.ToolSpec{{Name: "broken", Parameters: json.RawMessage("{invalid")}},
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "ollama: encode request") {
		t.Fatalf("error = %v, want an encode request error", err)
	}
}

func TestOllamaStreamBuildRequestError(t *testing.T) {
	p := newOllamaProvider(t, "://bad", "", nil)
	err := p.Stream(context.Background(), assistant.ProviderChatRequest{Model: "m"}, nil)
	if err == nil || !strings.Contains(err.Error(), "ollama: build request") {
		t.Fatalf("error = %v, want a build request error", err)
	}
}

func TestOllamaStreamSendsAPIKey(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/x-ndjson")
		fmt.Fprint(w, `{"done":true}`+"\n")
	}))
	t.Cleanup(srv.Close)
	p := newOllamaProvider(t, srv.URL, "secret-key", srv.Client())
	if err := p.Stream(context.Background(), assistant.ProviderChatRequest{Model: "m"}, nil); err != nil {
		t.Fatalf("stream: %v", err)
	}
	if gotAuth != "Bearer secret-key" {
		t.Errorf("Authorization = %q, want the bearer token", gotAuth)
	}
}

func TestOllamaStreamContextCanceled(t *testing.T) {
	srv := ollamaNDJSONServer(t, `{"done":true}`+"\n")
	p := newOllamaProvider(t, srv.URL, "", srv.Client())

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := p.Stream(ctx, assistant.ProviderChatRequest{Model: "m"}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled context error = %v, want context.Canceled", err)
	}
}

func TestOllamaProviderHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"error":"upstream exploded"}`)
	}))
	t.Cleanup(srv.Close)

	p := newOllamaProvider(t, srv.URL, "sekret-key", srv.Client())
	err := p.Stream(context.Background(), assistant.ProviderChatRequest{Model: "m"}, nil)
	if err == nil || !strings.Contains(err.Error(), "ollama provider returned HTTP 500") || !strings.Contains(err.Error(), "upstream exploded") {
		t.Fatalf("error = %v, want HTTP 500 with the response body", err)
	}
	if strings.Contains(err.Error(), "sekret-key") {
		t.Fatalf("error leaked the API key: %v", err)
	}
}

func TestOllamaStreamStopsAtEOF(t *testing.T) {
	srv := ollamaNDJSONServer(t,
		`{"message":{"content":"Hi "}}`+"\n",
		`{"message":{"content":"there"}}`+"\n",
	)
	p := newOllamaProvider(t, srv.URL, "", srv.Client())
	text, calls := collect(t, p, assistant.ProviderChatRequest{Model: "m"})
	if text != "Hi there" {
		t.Errorf("text = %q, want 'Hi there'", text)
	}
	if len(calls) != 0 {
		t.Errorf("calls = %+v, want none", calls)
	}
}

func TestOllamaStreamDecodeError(t *testing.T) {
	srv := ollamaNDJSONServer(t, "not-json\n")
	p := newOllamaProvider(t, srv.URL, "", srv.Client())
	err := p.Stream(context.Background(), assistant.ProviderChatRequest{Model: "m"}, nil)
	if err == nil || !strings.Contains(err.Error(), "ollama: decode stream chunk") {
		t.Fatalf("error = %v, want a decode stream chunk error", err)
	}
}

func TestOllamaStreamChunkError(t *testing.T) {
	srv := ollamaNDJSONServer(t, `{"error":"model not found"}`+"\n")
	p := newOllamaProvider(t, srv.URL, "", srv.Client())
	err := p.Stream(context.Background(), assistant.ProviderChatRequest{Model: "m"}, nil)
	if err == nil || !strings.Contains(err.Error(), "ollama provider error: model not found") {
		t.Fatalf("error = %v, want the provider error message", err)
	}
}

func TestOllamaStreamPropagatesTextEmitError(t *testing.T) {
	srv := ollamaNDJSONServer(t, `{"message":{"content":"hello"}}`+"\n")
	p := newOllamaProvider(t, srv.URL, "", srv.Client())
	err := p.Stream(context.Background(), assistant.ProviderChatRequest{Model: "m"}, func(assistant.StreamEvent) error {
		return errOllamaEmit
	})
	if !errors.Is(err, errOllamaEmit) {
		t.Fatalf("error = %v, want the emit error", err)
	}
}

func TestOllamaStreamToolCallDefaults(t *testing.T) {
	srv := ollamaNDJSONServer(t,
		`{"message":{"tool_calls":[{"function":{"name":"list_hosts"}}]},"done":false}`+"\n",
		`{"done":true}`+"\n",
	)
	p := newOllamaProvider(t, srv.URL, "", srv.Client())
	_, calls := collect(t, p, assistant.ProviderChatRequest{Model: "m"})
	if len(calls) != 1 {
		t.Fatalf("calls = %+v, want one", calls)
	}
	if calls[0].ID != "call_0_0" {
		t.Errorf("call id = %q, want call_0_0", calls[0].ID)
	}
	if string(calls[0].Arguments) != "{}" {
		t.Errorf("arguments = %q, want {} for a tool call without arguments", calls[0].Arguments)
	}
	if calls[0].Name != "list_hosts" {
		t.Errorf("name = %q, want list_hosts", calls[0].Name)
	}
}

func TestOllamaStreamPropagatesToolCallEmitError(t *testing.T) {
	srv := ollamaNDJSONServer(t,
		`{"message":{"tool_calls":[{"function":{"name":"probe","arguments":{}}}]},"done":true}`+"\n",
	)
	p := newOllamaProvider(t, srv.URL, "", srv.Client())
	err := p.Stream(context.Background(), assistant.ProviderChatRequest{Model: "m"}, func(ev assistant.StreamEvent) error {
		if ev.Type == "tool_call" {
			return errOllamaEmit
		}
		return nil
	})
	if !errors.Is(err, errOllamaEmit) {
		t.Fatalf("error = %v, want the emit error", err)
	}
}

func TestOllamaStreamNilEmit(t *testing.T) {
	srv := ollamaNDJSONServer(t, `{"message":{"content":"hi"},"done":true}`+"\n")
	p := newOllamaProvider(t, srv.URL, "", srv.Client())
	if err := p.Stream(context.Background(), assistant.ProviderChatRequest{Model: "m"}, nil); err != nil {
		t.Fatalf("stream with nil emit: %v", err)
	}
}
