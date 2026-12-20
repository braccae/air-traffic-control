package assistant_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/assistant"
)

// errEmitStop is returned by emit callbacks to prove Stream propagates it.
var errEmitStop = errors.New("emit stop")

// anthropicSSEServer serves the given raw SSE chunks verbatim, then closes.
func anthropicSSEServer(t *testing.T, chunks ...string) *httptest.Server {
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

func newAnthropicProvider(t *testing.T, baseURL, apiKey string, client *http.Client) assistant.Provider {
	t.Helper()
	p, err := assistant.NewProvider(assistant.ProviderAnthropic, baseURL, apiKey, client)
	if err != nil {
		t.Fatalf("new provider: %v", err)
	}
	return p
}

func TestAnthropicProviderName(t *testing.T) {
	p := newAnthropicProvider(t, "http://anthropic.test", "", nil)
	if got := p.Name(); got != assistant.ProviderAnthropic {
		t.Fatalf("Name() = %q, want %q", got, assistant.ProviderAnthropic)
	}
}

func TestAnthropicStreamRequestBody(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		bodies = append(bodies, body)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"message_stop\"}\n\n")
	}))
	t.Cleanup(srv.Close)
	p := newAnthropicProvider(t, srv.URL, "", srv.Client())

	requests := []assistant.ProviderChatRequest{
		{Model: "m"}, // MaxTokens 0 -> 1024 default
		{Model: "m", MaxTokens: 64, Temperature: 0.5},             // temperature is forwarded
		{Model: "m", Tools: []assistant.ToolSpec{{Name: "noop"}}}, // nil Parameters -> default schema
	}
	for i, req := range requests {
		if err := p.Stream(context.Background(), req, nil); err != nil {
			t.Fatalf("request %d: stream: %v", i, err)
		}
	}
	if len(bodies) != len(requests) {
		t.Fatalf("server received %d requests, want %d", len(bodies), len(requests))
	}
	if got := bodies[0]["max_tokens"]; got != float64(1024) {
		t.Errorf("default max_tokens = %v, want 1024", got)
	}
	if got, ok := bodies[0]["temperature"]; ok {
		t.Errorf("temperature = %v in body, want it omitted when zero", got)
	}
	if got := bodies[1]["temperature"]; got != 0.5 {
		t.Errorf("temperature = %v, want 0.5", got)
	}
	tools, ok := bodies[2]["tools"].([]any)
	if !ok || len(tools) != 1 {
		t.Fatalf("tools = %#v, want one entry", bodies[2]["tools"])
	}
	tool, _ := tools[0].(map[string]any)
	schema, _ := tool["input_schema"].(map[string]any)
	if schema["type"] != "object" {
		t.Errorf("input_schema.type = %v, want object", schema["type"])
	}
	if props, ok := schema["properties"].(map[string]any); !ok || len(props) != 0 {
		t.Errorf("input_schema.properties = %#v, want an empty object", schema["properties"])
	}
}

func TestAnthropicStreamEncodeError(t *testing.T) {
	p := newAnthropicProvider(t, "http://anthropic.test", "", nil)
	err := p.Stream(context.Background(), assistant.ProviderChatRequest{
		Model: "m",
		Tools: []assistant.ToolSpec{{Name: "broken", Parameters: json.RawMessage("{invalid")}},
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "anthropic: encode request") {
		t.Fatalf("error = %v, want an encode request error", err)
	}
}

func TestAnthropicStreamBuildRequestError(t *testing.T) {
	p := newAnthropicProvider(t, "://bad", "", nil)
	err := p.Stream(context.Background(), assistant.ProviderChatRequest{Model: "m"}, nil)
	if err == nil || !strings.Contains(err.Error(), "anthropic: build request") {
		t.Fatalf("error = %v, want a build request error", err)
	}
}

func TestAnthropicStreamContextErrors(t *testing.T) {
	srv := anthropicSSEServer(t, "data: {\"type\":\"message_stop\"}\n\n")
	p := newAnthropicProvider(t, srv.URL, "", srv.Client())

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := p.Stream(ctx, assistant.ProviderChatRequest{Model: "m"}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled context error = %v, want context.Canceled", err)
	}

	expired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Minute))
	defer cancelExpired()
	if err := p.Stream(expired, assistant.ProviderChatRequest{Model: "m"}, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired deadline error = %v, want context.DeadlineExceeded", err)
	}
}

func TestAnthropicProviderUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close()

	p := newAnthropicProvider(t, url, "", nil)
	err := p.Stream(context.Background(), assistant.ProviderChatRequest{Model: "m"}, nil)
	if err == nil || !strings.Contains(err.Error(), "anthropic provider unreachable at "+url) {
		t.Fatalf("error = %v, want unreachable at %s", err, url)
	}
}

func TestAnthropicProviderHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"error":"upstream exploded"}`)
	}))
	t.Cleanup(srv.Close)

	p := newAnthropicProvider(t, srv.URL, "sekret-key", srv.Client())
	err := p.Stream(context.Background(), assistant.ProviderChatRequest{Model: "m"}, nil)
	if err == nil || !strings.Contains(err.Error(), "500") || !strings.Contains(err.Error(), "upstream exploded") {
		t.Fatalf("error = %v, want HTTP 500 with the response body", err)
	}
	if strings.Contains(err.Error(), "sekret-key") {
		t.Fatalf("error leaked the API key: %v", err)
	}
}

func TestAnthropicStreamSkipsEmptyDataLines(t *testing.T) {
	srv := anthropicSSEServer(t,
		"event: ping\n\n",
		"data:\n\n",
		"data:    \n\n",
		"data: {\"type\":\"message_stop\"}\n\n",
	)
	p := newAnthropicProvider(t, srv.URL, "", srv.Client())
	if err := p.Stream(context.Background(), assistant.ProviderChatRequest{Model: "m"}, nil); err != nil {
		t.Fatalf("stream: %v", err)
	}
}

func TestAnthropicStreamDecodeError(t *testing.T) {
	srv := anthropicSSEServer(t, "data: {not json}\n\n")
	p := newAnthropicProvider(t, srv.URL, "", srv.Client())
	err := p.Stream(context.Background(), assistant.ProviderChatRequest{Model: "m"}, nil)
	if err == nil || !strings.Contains(err.Error(), "anthropic: decode stream event") {
		t.Fatalf("error = %v, want a decode stream event error", err)
	}
}

func TestAnthropicStreamErrorEvents(t *testing.T) {
	t.Run("provider error message", func(t *testing.T) {
		srv := anthropicSSEServer(t, "data: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"boom\"}}\n\n")
		p := newAnthropicProvider(t, srv.URL, "", srv.Client())
		err := p.Stream(context.Background(), assistant.ProviderChatRequest{Model: "m"}, nil)
		if err == nil || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("error = %v, want the provider message", err)
		}
	})
	t.Run("error without payload", func(t *testing.T) {
		srv := anthropicSSEServer(t, "data: {\"type\":\"error\"}\n\n")
		p := newAnthropicProvider(t, srv.URL, "", srv.Client())
		err := p.Stream(context.Background(), assistant.ProviderChatRequest{Model: "m"}, nil)
		if err == nil || !strings.Contains(err.Error(), "anthropic provider error") {
			t.Fatalf("error = %v, want the generic provider error", err)
		}
	})
}

func TestAnthropicStreamPropagatesTextEmitErrors(t *testing.T) {
	chunks := map[string]string{
		"content_block_start": "data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"hello\"}}\n\n",
		"text_delta":          "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello\"}}\n\n",
	}
	for name, chunk := range chunks {
		t.Run(name, func(t *testing.T) {
			srv := anthropicSSEServer(t, chunk)
			p := newAnthropicProvider(t, srv.URL, "", srv.Client())
			err := p.Stream(context.Background(), assistant.ProviderChatRequest{Model: "m"}, func(assistant.StreamEvent) error {
				return errEmitStop
			})
			if !errors.Is(err, errEmitStop) {
				t.Fatalf("error = %v, want the emit error", err)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type readErrorBody struct {
	data []byte
	err  error
}

func (b *readErrorBody) Read(p []byte) (int, error) {
	if len(b.data) > 0 {
		n := copy(p, b.data)
		b.data = b.data[n:]
		return n, nil
	}
	return 0, b.err
}

func (b *readErrorBody) Close() error { return nil }

func TestAnthropicStreamReadError(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       &readErrorBody{data: []byte("data: {\"type\":\"message_stop\"}\n"), err: io.ErrUnexpectedEOF},
		}, nil
	})}
	p := newAnthropicProvider(t, "http://anthropic.test", "", client)
	err := p.Stream(context.Background(), assistant.ProviderChatRequest{Model: "m"}, nil)
	if err == nil || !strings.Contains(err.Error(), "anthropic: read stream") {
		t.Fatalf("error = %v, want a read stream error", err)
	}
}

func TestAnthropicStreamToolCallEdges(t *testing.T) {
	t.Run("empty id and missing input", func(t *testing.T) {
		srv := anthropicSSEServer(t,
			"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"\",\"name\":\"probe\"}}\n\n",
			"data: {\"type\":\"message_stop\"}\n\n",
		)
		p := newAnthropicProvider(t, srv.URL, "", srv.Client())
		_, calls := collect(t, p, assistant.ProviderChatRequest{Model: "m"})
		if len(calls) != 1 {
			t.Fatalf("calls = %+v, want one", calls)
		}
		if calls[0].ID != "call_0" {
			t.Errorf("call id = %q, want call_0 for a tool_use block without an id", calls[0].ID)
		}
		if string(calls[0].Arguments) != "{}" {
			t.Errorf("arguments = %q, want {} when no input_json_delta arrived", calls[0].Arguments)
		}
	})

	t.Run("emit error on tool_call", func(t *testing.T) {
		srv := anthropicSSEServer(t,
			"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"probe\"}}\n\n",
			"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{}\"}}\n\n",
			"data: {\"type\":\"message_stop\"}\n\n",
		)
		p := newAnthropicProvider(t, srv.URL, "", srv.Client())
		err := p.Stream(context.Background(), assistant.ProviderChatRequest{Model: "m"}, func(ev assistant.StreamEvent) error {
			if ev.Type == "tool_call" {
				return errEmitStop
			}
			return nil
		})
		if !errors.Is(err, errEmitStop) {
			t.Fatalf("error = %v, want the emit error", err)
		}
	})
}
