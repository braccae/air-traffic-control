package assistant

import (
	"fmt"
	"strings"
	"testing"
)

func TestBuildSystemPromptResidual(t *testing.T) {
	t.Run("no tools", func(t *testing.T) {
		prompt := BuildSystemPrompt(ContextSummary{}, nil, "")
		if !strings.Contains(prompt, "- (none registered)") {
			t.Errorf("prompt missing the empty catalog marker:\n%s", prompt)
		}
	})

	t.Run("empty tool description", func(t *testing.T) {
		prompt := BuildSystemPrompt(ContextSummary{}, []ToolSpec{{Name: "list_hosts", Description: "   "}}, "")
		if !strings.Contains(prompt, "- list_hosts: Read-only ATC data.") {
			t.Errorf("prompt missing the default description:\n%s", prompt)
		}
	})

	t.Run("more than forty host names", func(t *testing.T) {
		names := make([]string, 41)
		for i := range names {
			names[i] = fmt.Sprintf("host-%02d", i)
		}
		last := names[40]
		prompt := BuildSystemPrompt(ContextSummary{HostCount: len(names), HostNames: names}, nil, "")
		if !strings.Contains(prompt, "…") {
			t.Errorf("prompt did not truncate the host list:\n%s", prompt)
		}
		if strings.Contains(prompt, last) {
			t.Errorf("prompt kept the 41st host name %q", last)
		}
	})

	t.Run("nil registry", func(t *testing.T) {
		if got := toolChoicePolicy(nil); got != nil {
			t.Errorf("toolChoicePolicy(nil) = %#v, want nil", got)
		}
	})
}

func TestDefaultProviderFactoryBuildsProvider(t *testing.T) {
	factory := DefaultProviderFactory{}
	provider, err := factory.New(ResolvedProviderConfig{
		ProviderConfig: ProviderConfig{
			Provider: ProviderOpenAI,
			Model:    "gpt-test",
			BaseURL:  "http://example.invalid/v1/",
		},
		APIKey: "test-key",
	})
	if err != nil {
		t.Fatalf("factory.New: %v", err)
	}
	openai, ok := provider.(*openAIProvider)
	if !ok {
		t.Fatalf("provider = %T, want *openAIProvider", provider)
	}
	if openai.baseURL != "http://example.invalid/v1" {
		t.Errorf("baseURL = %q, want the trailing slash trimmed", openai.baseURL)
	}
	if openai.apiKey != "test-key" || openai.client == nil {
		t.Errorf("provider not wired: key=%q client=%v", openai.apiKey, openai.client)
	}
}

func TestProviderHTTPErrorResidual(t *testing.T) {
	t.Run("long body is bounded", func(t *testing.T) {
		err := providerHTTPError("openai", 500, []byte(strings.Repeat("x", 700)))
		msg := strings.TrimPrefix(err.Error(), "openai provider returned HTTP 500: ")
		if msg == err.Error() {
			t.Fatalf("error = %q, want the provider/status prefix", err)
		}
		if !strings.HasSuffix(msg, "…") || strings.Count(msg, "x") != 600 {
			t.Errorf("body = %d chars ending %q, want 600 chars plus an ellipsis", len(msg), msg[len(msg)-1:])
		}
	})

	t.Run("blank body", func(t *testing.T) {
		if got := providerHTTPError("ollama", 503, []byte(" \n\t ")).Error(); got != "ollama provider returned HTTP 503" {
			t.Errorf("error = %q, want only provider and status", got)
		}
	})
}

func TestEmitToolCallResidual(t *testing.T) {
	if err := emitToolCall(nil, ToolCall{Name: "list_hosts"}); err != nil {
		t.Errorf("emitToolCall(nil) = %v, want nil", err)
	}

	var got *StreamEvent
	emit := func(ev StreamEvent) error {
		got = &ev
		return nil
	}
	if err := emitToolCall(emit, ToolCall{Name: "list_hosts"}); err != nil {
		t.Fatalf("emitToolCall: %v", err)
	}
	if got == nil || got.ToolCall == nil {
		t.Fatalf("no tool call event captured: %+v", got)
	}
	if string(got.ToolCall.Arguments) != `{}` {
		t.Errorf("arguments = %q, want the empty-object default", got.ToolCall.Arguments)
	}
}
