package webui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestSPAHandler_InvalidFSPathFallsBackToIndex covers the fs.ValidPath guard:
// a URL that survives path.Clean but is not a valid fs path (invalid UTF-8
// here) must never reach the file server.
func TestSPAHandler_InvalidFSPathFallsBackToIndex(t *testing.T) {
	h := SPAHandlerFS(testAssets())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/%FF", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("expected the index fallback, got %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("expected an html fallback content type, got %q", ct)
	}
	if !strings.Contains(rec.Body.String(), `id=root`) {
		t.Fatalf("expected the index.html body, got %q", rec.Body.String())
	}
}
