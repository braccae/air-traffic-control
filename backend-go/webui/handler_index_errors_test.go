package webui

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

// TestSPAHandler_UnreadableIndexReportsBuildProblem covers a read error that
// is not a missing file: index.html exists but cannot be read as a file.
func TestSPAHandler_UnreadableIndexReportsBuildProblem(t *testing.T) {
	assets := fstest.MapFS{
		"index.html": &fstest.MapFile{Mode: fs.ModeDir},
	}
	h := SPAHandlerFS(assets)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/some/route", nil))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when index.html cannot be read, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "build-all") {
		t.Fatalf("error should tell the operator how to fix it, got %q", rec.Body.String())
	}
}
