package webui

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestSPAHandler_ServesEmbeddedBuild exercises the production constructor: it
// wires SPAHandlerFS to the embedded dist tree instead of a fake filesystem.
func TestSPAHandler_ServesEmbeddedBuild(t *testing.T) {
	h := SPAHandler()
	if h == nil {
		t.Fatal("SPAHandler must return a handler")
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if _, err := fs.Stat(FS(), "index.html"); err != nil {
		// A checkout that has never run a frontend build embeds only
		// dist/.gitkeep, so the handler must explain how to produce the build.
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("without an embedded index.html expected 503, got %d", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "build-all") {
			t.Fatalf("503 should name the build recipe, got %q", rec.Body.String())
		}
		return
	}

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for the embedded index, got %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("expected html content type, got %q", ct)
	}
}
