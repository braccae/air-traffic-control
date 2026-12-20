package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

// errOpenAIEmitStop is returned by emit callbacks to prove Stream propagates it.
var errOpenAIEmitStop = errors.New("openai emit stop")

// openAISSEServer serves the given raw SSE chunks verbatim, then closes.
func openAISSEServer(t *testing.T, chunks ...string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, chunk := range chunks {
			fmt.Fprint(w, chunk)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func openAIProviderFor(t *testing.T, srv *httptest.Server) *openAIProvider {
	t.Helper()
	return &openAIProvider{baseURL: srv.URL, client: srv.Client()}
}

func TestOpenAIProviderName(t *testing.T) {
	if got := (&openAIProvider{}).Name(); got != ProviderOpenAI {
		t.Fatalf("Name() = %q, want %q", got, ProviderOpenAI)
	}
}

func TestToOpenAIMessages(t *testing.T) {
	t.Run("tool result keeps its call id", func(t *testing.T) {
		got := toOpenAIMessages("", []Message{{Role: RoleTool, Content: "two hosts", ToolCallID: "call_1"}})
		want := []openAIMessage{{Role: "tool", Content: "two hosts", ToolCallID: "call_1"}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("toOpenAIMessages = %#v, want %#v", got, want)
		}
	})

	t.Run("assistant content and tool calls", func(t *testing.T) {
		got := toOpenAIMessages("", []Message{{
			Role:    RoleAssistant,
			Content: "hi",
			ToolCalls: []ToolCall{
				{ID: "c1", Name: "list_hosts", Arguments: json.RawMessage(`{"query":"web"}`)},
				{ID: "c2", Name: "probe"},
			},
		}})
		want := []openAIMessage{{
			Role:    "assistant",
			Content: "hi",
			ToolCalls: []openAIToolCall{
				{ID: "c1", Type: "function", Function: openAIFunctionCall{Name: "list_hosts", Arguments: `{"query":"web"}`}},
				{ID: "c2", Type: "function", Function: openAIFunctionCall{Name: "probe", Arguments: "{}"}},
			},
		}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("toOpenAIMessages = %#v, want %#v", got, want)
		}
	})

	t.Run("assistant without content or tool calls", func(t *testing.T) {
		got := toOpenAIMessages("", []Message{{Role: RoleAssistant}})
		want := []openAIMessage{{Role: "assistant"}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("toOpenAIMessages = %#v, want %#v", got, want)
		}
	})
}

func TestToOpenAIToolsDefaultParameters(t *testing.T) {
	got := toOpenAITools([]ToolSpec{{Name: "ping", Description: "Ping"}})
	if len(got) != 1 {
		t.Fatalf("toOpenAITools = %#v, want one tool", got)
	}
	if got[0].Type != "function" || got[0].Function.Name != "ping" || got[0].Function.Description != "Ping" {
		t.Errorf("tool = %#v, want a function named ping", got[0])
	}
	if string(got[0].Function.Parameters) != `{"type":"object","properties":{}}` {
		t.Errorf("parameters = %s, want the empty object schema", got[0].Function.Parameters)
	}
}

func TestOpenAIStreamPayloadKnobs(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		bodies = append(bodies, body)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	p := openAIProviderFor(t, srv)

	requests := []ProviderChatRequest{
		{Model: "m", MaxTokens: 5},
		{Model: "m", Temperature: 0.5},
	}
	for i, req := range requests {
		if err := p.Stream(context.Background(), req, nil); err != nil {
			t.Fatalf("request %d: stream: %v", i, err)
		}
	}
	if len(bodies) != len(requests) {
		t.Fatalf("server received %d requests, want %d", len(bodies), len(requests))
	}
	if got := bodies[0]["max_tokens"]; got != float64(5) {
		t.Errorf("max_tokens = %v, want 5", got)
	}
	if _, ok := bodies[0]["temperature"]; ok {
		t.Errorf("temperature = %v, want it omitted when zero", bodies[0]["temperature"])
	}
	if _, ok := bodies[1]["max_tokens"]; ok {
		t.Errorf("max_tokens = %v, want it omitted when zero", bodies[1]["max_tokens"])
	}
	if got := bodies[1]["temperature"]; got != 0.5 {
		t.Errorf("temperature = %v, want 0.5", got)
	}
}

func TestOpenAIStreamEncodeError(t *testing.T) {
	p := &openAIProvider{}
	err := p.Stream(context.Background(), ProviderChatRequest{
		Model: "m",
		Tools: []ToolSpec{{Name: "broken", Parameters: json.RawMessage("{invalid")}},
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "openai: encode request") {
		t.Fatalf("error = %v, want an encode request error", err)
	}
}

func TestOpenAIStreamBuildRequestError(t *testing.T) {
	p := &openAIProvider{baseURL: "http://[::1"}
	err := p.Stream(context.Background(), ProviderChatRequest{Model: "m"}, nil)
	if err == nil || !strings.Contains(err.Error(), "openai: build request") {
		t.Fatalf("error = %v, want a build request error", err)
	}
}

func TestOpenAIStreamContextCanceled(t *testing.T) {
	srv := openAISSEServer(t, "data: [DONE]\n\n")
	p := openAIProviderFor(t, srv)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := p.Stream(ctx, ProviderChatRequest{Model: "m"}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if strings.Contains(err.Error(), "unreachable") {
		t.Fatalf("error = %v, want the raw context error without the unreachable wrap", err)
	}
}

func TestOpenAIProviderUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close()

	p := &openAIProvider{baseURL: url, client: srv.Client()}
	err := p.Stream(context.Background(), ProviderChatRequest{Model: "m"}, nil)
	if err == nil || !strings.Contains(err.Error(), "openai provider unreachable at "+url) {
		t.Fatalf("error = %v, want unreachable at %s", err, url)
	}
}

func TestOpenAIStreamSSELineHandling(t *testing.T) {
	srv := openAISSEServer(t,
		": keep-alive comment\n\n",
		"event: ping\n\n",
		"hello\n\n",
		"data: [DONE]\n\n",
	)
	p := openAIProviderFor(t, srv)
	if err := p.Stream(context.Background(), ProviderChatRequest{Model: "m"}, nil); err != nil {
		t.Fatalf("stream: %v", err)
	}
}

func TestOpenAIStreamDecodeError(t *testing.T) {
	srv := openAISSEServer(t, "data: {not-json}\n\n")
	p := openAIProviderFor(t, srv)
	err := p.Stream(context.Background(), ProviderChatRequest{Model: "m"}, nil)
	if err == nil || !strings.Contains(err.Error(), "openai: decode stream chunk") {
		t.Fatalf("error = %v, want a decode stream chunk error", err)
	}
}

func TestOpenAIStreamProviderError(t *testing.T) {
	srv := openAISSEServer(t, `data: {"error":{"message":"boom","type":"x"}}`+"\n\n")
	p := openAIProviderFor(t, srv)
	err := p.Stream(context.Background(), ProviderChatRequest{Model: "m"}, nil)
	if err == nil || !strings.Contains(err.Error(), "openai provider error: boom") {
		t.Fatalf("error = %v, want the provider error message", err)
	}
}

func TestOpenAIStreamPropagatesTextEmitError(t *testing.T) {
	srv := openAISSEServer(t, `data: {"choices":[{"delta":{"content":"hi"}}]}`+"\n\n")
	p := openAIProviderFor(t, srv)
	err := p.Stream(context.Background(), ProviderChatRequest{Model: "m"}, func(StreamEvent) error {
		return errOpenAIEmitStop
	})
	if !errors.Is(err, errOpenAIEmitStop) {
		t.Fatalf("error = %v, want the emit error", err)
	}
}

type openAIRoundTripFunc func(*http.Request) (*http.Response, error)

func (f openAIRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type openAIReadErrorBody struct {
	data []byte
	err  error
}

func (b *openAIReadErrorBody) Read(p []byte) (int, error) {
	if len(b.data) > 0 {
		n := copy(p, b.data)
		b.data = b.data[n:]
		return n, nil
	}
	return 0, b.err
}

func (b *openAIReadErrorBody) Close() error { return nil }

func TestOpenAIStreamReadError(t *testing.T) {
	client := &http.Client{Transport: openAIRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       &openAIReadErrorBody{data: []byte("data: {\"choices\":[]}\n"), err: io.ErrUnexpectedEOF},
		}, nil
	})}
	p := &openAIProvider{baseURL: "http://openai.test", client: client}
	err := p.Stream(context.Background(), ProviderChatRequest{Model: "m"}, nil)
	if err == nil || !strings.Contains(err.Error(), "openai: read stream") {
		t.Fatalf("error = %v, want a read stream error", err)
	}
}

func TestOpenAIStreamToolCallDefaults(t *testing.T) {
	srv := openAISSEServer(t,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"probe"}}]}}]}`+"\n\n",
		"data: [DONE]\n\n",
	)
	p := openAIProviderFor(t, srv)
	var calls []ToolCall
	err := p.Stream(context.Background(), ProviderChatRequest{Model: "m"}, func(ev StreamEvent) error {
		if ev.Type == "tool_call" && ev.ToolCall != nil {
			calls = append(calls, *ev.ToolCall)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if len(calls) != 1 {
		t.Fatalf("calls = %+v, want one", calls)
	}
	if calls[0].ID != "call_0" {
		t.Errorf("call id = %q, want call_0 for a tool call without an id", calls[0].ID)
	}
	if string(calls[0].Arguments) != "{}" {
		t.Errorf("arguments = %q, want {} when no arguments arrived", calls[0].Arguments)
	}
	if calls[0].Name != "probe" {
		t.Errorf("name = %q, want probe", calls[0].Name)
	}
}

func TestOpenAIStreamPropagatesToolCallEmitError(t *testing.T) {
	srv := openAISSEServer(t,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"probe","arguments":"{}"}}]}}]}`+"\n\n",
	)
	p := openAIProviderFor(t, srv)
	err := p.Stream(context.Background(), ProviderChatRequest{Model: "m"}, func(ev StreamEvent) error {
		if ev.Type == "tool_call" {
			return errOpenAIEmitStop
		}
		return nil
	})
	if !errors.Is(err, errOpenAIEmitStop) {
		t.Fatalf("error = %v, want the emit error", err)
	}
}

func TestOpenAIStreamNilEmitNoToolCalls(t *testing.T) {
	srv := openAISSEServer(t, "data: [DONE]\n\n")
	p := openAIProviderFor(t, srv)
	if err := p.Stream(context.Background(), ProviderChatRequest{Model: "m"}, nil); err != nil {
		t.Fatalf("stream with nil emit: %v", err)
	}
}
