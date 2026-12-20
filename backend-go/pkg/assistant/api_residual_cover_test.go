package assistant

// Internal coverage for the residual API arms.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// residualDataSource satisfies DataSource without reading anything.
type residualDataSource struct{}

func (*residualDataSource) ListHosts(context.Context) ([]HostSummary, error) { return nil, nil }
func (*residualDataSource) GetHost(context.Context, string) (any, error)     { return nil, nil }
func (*residualDataSource) HostContainers(context.Context, string) (any, error) {
	return nil, nil
}
func (*residualDataSource) HostTelemetry(context.Context, string) (any, error) { return nil, nil }
func (*residualDataSource) HostSection(context.Context, string, string) (any, error) {
	return nil, nil
}
func (*residualDataSource) ListTasks(context.Context, int) ([]TaskSummary, error) { return nil, nil }
func (*residualDataSource) ReadPlugin(context.Context, string, string, string) (any, error) {
	return nil, nil
}

// residualDoJSON drives one JSON request through mux.
func residualDoJSON(mux *http.ServeMux, method, target, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// residualAPI builds an API with an in-memory store and a writable data source.
func residualAPI(t *testing.T, store ConfigStore, factory ProviderFactory) *API {
	t.Helper()
	api, err := NewAPI(APIOptions{ConfigStore: store, DataSource: &residualDataSource{}, Factory: factory})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	return api
}

// residualMux mounts the assistant routes for one API.
func residualMux(t *testing.T, store ConfigStore, factory ProviderFactory) *http.ServeMux {
	t.Helper()
	mux := http.NewServeMux()
	residualAPI(t, store, factory).Register(mux)
	return mux
}

func TestNewAPIRejectsMissingDependencies(t *testing.T) {
	if _, err := NewAPI(APIOptions{}); err == nil || !strings.Contains(err.Error(), "configuration store") {
		t.Errorf("NewAPI() error = %v, want a configuration store error", err)
	}
	if _, err := NewAPI(APIOptions{ConfigStore: NewMemoryConfigStore()}); err == nil || !strings.Contains(err.Error(), "data source") {
		t.Errorf("NewAPI(store only) error = %v, want a data source error", err)
	}
}

func TestNewAPIDefaultsFactoryAndAccessors(t *testing.T) {
	api, err := NewAPI(APIOptions{ConfigStore: NewMemoryConfigStore(), DataSource: &residualDataSource{}})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	if _, ok := api.factory.(DefaultProviderFactory); !ok {
		t.Errorf("api factory = %T, want DefaultProviderFactory", api.factory)
	}
	engine := api.Engine()
	if engine == nil || engine.Factory == nil {
		t.Fatalf("Engine() = %+v, want a wired engine", engine)
	}
	if _, ok := engine.Factory.(DefaultProviderFactory); !ok {
		t.Errorf("engine factory = %T, want DefaultProviderFactory", engine.Factory)
	}
	if engine.MaxToolRounds != 4 {
		t.Errorf("MaxToolRounds = %d, want 4", engine.MaxToolRounds)
	}
	if api.Config() == nil || api.Config() != engine.Config {
		t.Errorf("Config() = %p, want the engine's config %p", api.Config(), engine.Config)
	}
}

// TestNewAPIAcceptsTypedNilDataSource probes the api.go:73-74 ceiling: a
// non-nil interface holding a nil pointer passes api.go:51 and is the same
// non-nil interface inside NewReadOnlyRegistry, so its `ds == nil` cannot fire.
func TestNewAPIAcceptsTypedNilDataSource(t *testing.T) {
	var ds *residualDataSource
	api, err := NewAPI(APIOptions{ConfigStore: NewMemoryConfigStore(), DataSource: ds})
	if err != nil {
		t.Fatalf("NewAPI with a typed nil data source: %v", err)
	}
	if api.data == nil {
		t.Fatal("api data source interface is nil; the typed nil should be non-nil in the interface")
	}
	if api.Engine().Tools == nil {
		t.Fatal("tool registry was not built for the typed nil data source")
	}
}

func TestAssistantConfigViewStoreError(t *testing.T) {
	boom := errors.New("store offline")
	mux := residualMux(t, failingConfigStore{loadErr: boom}, residualFactory{})

	rec := residualDoJSON(mux, http.MethodGet, "/api/assistant/config", "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET config = %d, want 500 (%s)", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if payload["success"] != false || !strings.Contains(payload["error"].(string), "store offline") {
		t.Errorf("error body = %+v, want the store error", payload)
	}
}

// plainResponseWriter hides the ResponseRecorder's Flush method, so the chat
// handler sees a writer that cannot stream.
type plainResponseWriter struct{ http.ResponseWriter }

func TestAssistantChatRequiresFlusher(t *testing.T) {
	mux := residualMux(t, NewMemoryConfigStore(), residualFactory{provider: &residualProvider{}})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/assistant/chat",
		strings.NewReader(`{"messages":[{"role":"user","content":"hi"}]}`))
	mux.ServeHTTP(&plainResponseWriter{ResponseWriter: rec}, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("POST chat = %d, want 500 (%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "streaming is not supported") {
		t.Errorf("body = %s, want the streaming error", rec.Body.String())
	}
}

func TestAssistantChatToolResultMarshalError(t *testing.T) {
	provider := &residualProvider{turns: []residualTurn{
		{calls: []ToolCall{{ID: "call_1", Name: "channel_tool", Arguments: json.RawMessage(`{}`)}}},
	}}
	api := residualAPI(t, NewMemoryConfigStore(), residualFactory{provider: provider})
	if err := api.Engine().Tools.Register(Tool{
		Spec: ToolSpec{Name: "channel_tool"},
		Handler: func(context.Context, json.RawMessage) (any, error) {
			return make(chan int), nil // json.Marshal cannot encode a channel
		},
	}); err != nil {
		t.Fatalf("register channel tool: %v", err)
	}
	mux := http.NewServeMux()
	api.Register(mux)

	rec := residualDoJSON(mux, http.MethodPost, "/api/assistant/chat",
		`{"messages":[{"role":"user","content":"use the channel tool"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST chat = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, `"type":"tool_result"`) {
		t.Errorf("unmarshalable tool result was streamed: %s", body)
	}
	if !strings.Contains(body, `"type":"error"`) || !strings.Contains(body, `"type":"done"`) {
		t.Errorf("stream = %s, want an error event followed by done", body)
	}
}

// errorResponseWriter is a flusher-capable writer whose Write always fails.
type errorResponseWriter struct {
	header http.Header
	writes int
}

func (w *errorResponseWriter) Header() http.Header { return w.header }
func (w *errorResponseWriter) WriteHeader(int)     {}
func (w *errorResponseWriter) Flush()              {}
func (w *errorResponseWriter) Write(p []byte) (int, error) {
	w.writes++
	return 0, errors.New("write refused")
}

func TestAssistantChatWriteError(t *testing.T) {
	provider := &residualProvider{turns: []residualTurn{{text: "hello"}}}
	mux := residualMux(t, NewMemoryConfigStore(), residualFactory{provider: provider})

	writer := &errorResponseWriter{header: make(http.Header)}
	req := httptest.NewRequest(http.MethodPost, "/api/assistant/chat",
		strings.NewReader(`{"messages":[{"role":"user","content":"hi"}]}`))
	mux.ServeHTTP(writer, req)
	if writer.writes == 0 {
		t.Fatal("handler never attempted a write; the emit write-error arm was not reached")
	}
}

func TestAssistantTestEndpointResidual(t *testing.T) {
	t.Run("method not allowed", func(t *testing.T) {
		mux := residualMux(t, NewMemoryConfigStore(), residualFactory{})
		if rec := residualDoJSON(mux, http.MethodGet, "/api/assistant/test", ""); rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("GET test = %d, want 405", rec.Code)
		}
	})

	t.Run("config store error", func(t *testing.T) {
		mux := residualMux(t, failingConfigStore{loadErr: errors.New("store offline")}, residualFactory{})
		rec := residualDoJSON(mux, http.MethodPost, "/api/assistant/test", "")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "store offline") {
			t.Errorf("POST test = %d (%s), want 400 with the store error", rec.Code, rec.Body.String())
		}
	})

	t.Run("factory error", func(t *testing.T) {
		mux := residualMux(t, NewMemoryConfigStore(), residualFactory{err: errors.New("factory exploded")})
		rec := residualDoJSON(mux, http.MethodPost, "/api/assistant/test", "")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "factory exploded") {
			t.Errorf("POST test = %d (%s), want 400 with the factory error", rec.Code, rec.Body.String())
		}
	})
}
