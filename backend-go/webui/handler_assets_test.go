package webui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestSPAHandler_AssetContentTypes checks that real files keep their own
// content type instead of the html fallback.
func TestSPAHandler_AssetContentTypes(t *testing.T) {
	h := SPAHandlerFS(testAssets())

	for _, tc := range []struct {
		path string
		want string
	}{
		{"/assets/index-abc.js", "text/javascript"},
		{"/assets/index-abc.css", "text/css"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))

			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200 for a real asset, got %d", rec.Code)
			}
			if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, tc.want) {
				t.Fatalf("expected %q content type, got %q", tc.want, ct)
			}
		})
	}
}

// TestSPAHandler_HeadRequestHasNoBody documents that the file server answers
// HEAD for a real asset with headers only.
func TestSPAHandler_HeadRequestHasNoBody(t *testing.T) {
	h := SPAHandlerFS(testAssets())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "/ghostty-vt.wasm", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for HEAD on a real asset, got %d", rec.Code)
	}
	if body := rec.Body.String(); body != "" {
		t.Fatalf("HEAD must not write a body, got %q", body)
	}
	if got := rec.Header().Get("Content-Length"); got != "4" {
		t.Fatalf("expected the asset length in headers, got %q", got)
	}
}
