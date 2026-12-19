package proxmox_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestClient_ResourcesAPIError(t *testing.T) {
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("cluster resources unavailable"))
	}))

	_, err := c.Resources(context.Background(), "vm")
	if err == nil || !strings.Contains(err.Error(), "503") || !strings.Contains(err.Error(), "cluster resources unavailable") {
		t.Fatalf("expected the API error to propagate, got %v", err)
	}
}
