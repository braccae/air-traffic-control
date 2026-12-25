package assistant

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDefaultHTTPClientDoesNotFollowRedirects(t *testing.T) {
	var mu sync.Mutex
	var targetHits int
	var targetAuth, targetAPIKey []string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		targetHits++
		targetAuth = append(targetAuth, r.Header.Get("Authorization"))
		targetAPIKey = append(targetAPIKey, r.Header.Get("x-api-key"))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/leaked", http.StatusFound)
	}))
	defer redirector.Close()

	client := defaultHTTPClient()
	if client.Timeout != 0 {
		t.Fatalf("Timeout = %v, want 0 for long-lived streams", client.Timeout)
	}
	if client.CheckRedirect == nil {
		t.Fatal("CheckRedirect is nil")
	}
	if err := client.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("CheckRedirect() = %v, want http.ErrUseLastResponse", err)
	}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, redirector.URL+"/chat/completions", strings.NewReader("{}"))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer secret-key")
	req.Header.Set("x-api-key", "secret-key")

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusFound)
	}
	if got := resp.Header.Get("Location"); got != target.URL+"/leaked" {
		t.Fatalf("Location = %q, want %q", got, target.URL+"/leaked")
	}

	mu.Lock()
	defer mu.Unlock()
	if targetHits != 0 {
		t.Fatalf("redirect target was contacted %d time(s), want 0", targetHits)
	}
	if len(targetAuth) != 0 || len(targetAPIKey) != 0 {
		t.Fatalf("redirect target received credentials: Authorization=%q x-api-key=%q", targetAuth, targetAPIKey)
	}
}

func TestNewProviderDefaultClientDoesNotFollowRedirects(t *testing.T) {
	var mu sync.Mutex
	var targetHits int
	var targetAuth, targetAPIKey []string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		targetHits++
		targetAuth = append(targetAuth, r.Header.Get("Authorization"))
		targetAPIKey = append(targetAPIKey, r.Header.Get("x-api-key"))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/leaked", http.StatusFound)
	}))
	defer redirector.Close()

	p, err := NewProvider(ProviderOpenAI, redirector.URL, "secret-key", nil)
	if err != nil {
		t.Fatalf("new provider: %v", err)
	}
	err = p.Stream(context.Background(), ProviderChatRequest{Model: "m"}, func(StreamEvent) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("error = %v, want HTTP 302 redirect error", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if targetHits != 0 {
		t.Fatalf("redirect target was contacted %d time(s), want 0", targetHits)
	}
	if len(targetAuth) != 0 || len(targetAPIKey) != 0 {
		t.Fatalf("redirect target received credentials: Authorization=%q x-api-key=%q", targetAuth, targetAPIKey)
	}
}

func TestNewProviderKeepsCustomClientUnchanged(t *testing.T) {
	custom := &http.Client{Timeout: 3 * time.Second}
	p, err := NewProvider(ProviderOpenAI, "http://example.invalid", "key", custom)
	if err != nil {
		t.Fatalf("new provider: %v", err)
	}
	got := p.(*openAIProvider).client
	if got != custom {
		t.Fatalf("provider client = %p, want the injected custom client %p", got, custom)
	}
	if got.CheckRedirect != nil {
		t.Fatal("custom client CheckRedirect was overwritten")
	}

	factory := DefaultProviderFactory{Client: custom}
	p, err = factory.New(ResolvedProviderConfig{Provider: ProviderAnthropic, BaseURL: "http://example.invalid", APIKey: "key"})
	if err != nil {
		t.Fatalf("factory new: %v", err)
	}
	if got := p.(*anthropicProvider).client; got != custom {
		t.Fatalf("factory provider client = %p, want the injected custom client %p", got, custom)
	}
}
