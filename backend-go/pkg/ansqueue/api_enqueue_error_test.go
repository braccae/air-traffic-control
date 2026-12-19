package ansqueue

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestHandleTaskEnqueueErrorWithoutMessage covers the handler's defensive
// fallback when the store returns an error whose text is empty: the 500 body
// must still carry a usable error string instead of an empty one.
func TestHandleTaskEnqueueErrorWithoutMessage(t *testing.T) {
	api := &API{store: &Store{initErr: errors.New("")}}
	mux := http.NewServeMux()
	api.Register(mux)

	req := httptest.NewRequest(http.MethodPost, "/api/queue/task", strings.NewReader(validTaskBody))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
	if body := rec.Body.String(); !strings.Contains(body, "Failed to enqueue task") {
		t.Fatalf("body = %s, want the fallback enqueue error", body)
	}
}
