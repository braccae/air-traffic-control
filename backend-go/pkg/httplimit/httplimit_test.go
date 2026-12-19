package httplimit

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type handlerResult struct {
	called bool
	body   []byte
	err    error
}

// recordingHandler drains the request body the way a real JSON handler would
// and records what it saw.
func recordingHandler(rec *handlerResult) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.called = true
		rec.body, rec.err = io.ReadAll(r.Body)
		if rec.err != nil {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
}

func TestBodyLimit(t *testing.T) {
	bigPayload := strings.Repeat("y", 4096)

	tests := []struct {
		name           string
		max            int64
		request        func() *http.Request
		wantStatus     int
		wantCalled     bool
		wantBody       string
		wantMaxBytes   bool
		wantReadAtMost int64
	}{
		{
			name: "under limit POST delivers full body",
			max:  DefaultMaxBodyBytes,
			request: func() *http.Request {
				return httptest.NewRequest(http.MethodPost, "/api/nodes", strings.NewReader(`{"name":"node-1"}`))
			},
			wantStatus: http.StatusOK,
			wantCalled: true,
			wantBody:   `{"name":"node-1"}`,
		},
		{
			name: "body exactly at limit is allowed",
			max:  4,
			request: func() *http.Request {
				return httptest.NewRequest(http.MethodPost, "/api/nodes", strings.NewReader("abcd"))
			},
			wantStatus: http.StatusOK,
			wantCalled: true,
			wantBody:   "abcd",
		},
		{
			name: "content length over limit is rejected without calling handler",
			max:  8,
			request: func() *http.Request {
				return httptest.NewRequest(http.MethodPost, "/api/nodes", strings.NewReader("0123456789"))
			},
			wantStatus: http.StatusRequestEntityTooLarge,
			wantCalled: false,
		},
		{
			name: "unknown length over limit fails with MaxBytesError and bounded read",
			max:  16,
			request: func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "/api/nodes", strings.NewReader(strings.Repeat("x", 64)))
				req.ContentLength = -1
				return req
			},
			wantStatus:     http.StatusRequestEntityTooLarge,
			wantCalled:     true,
			wantMaxBytes:   true,
			wantReadAtMost: 16,
		},
		{
			name: "GET without body calls handler",
			max:  DefaultMaxBodyBytes,
			request: func() *http.Request {
				return httptest.NewRequest(http.MethodGet, "/api/health", nil)
			},
			wantStatus: http.StatusOK,
			wantCalled: true,
		},
		{
			name: "empty POST body calls handler",
			max:  DefaultMaxBodyBytes,
			request: func() *http.Request {
				return httptest.NewRequest(http.MethodPost, "/api/nodes", strings.NewReader(""))
			},
			wantStatus: http.StatusOK,
			wantCalled: true,
		},
		{
			name: "zero max disables limiting",
			max:  0,
			request: func() *http.Request {
				return httptest.NewRequest(http.MethodPost, "/api/nodes", strings.NewReader(bigPayload))
			},
			wantStatus: http.StatusOK,
			wantCalled: true,
			wantBody:   bigPayload,
		},
		{
			name: "negative max disables limiting",
			max:  -1,
			request: func() *http.Request {
				return httptest.NewRequest(http.MethodPost, "/api/nodes", strings.NewReader(bigPayload))
			},
			wantStatus: http.StatusOK,
			wantCalled: true,
			wantBody:   bigPayload,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := &handlerResult{}
			rr := httptest.NewRecorder()
			BodyLimit(recordingHandler(rec), tt.max).ServeHTTP(rr, tt.request())

			if rr.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d", rr.Code, tt.wantStatus)
			}
			if rec.called != tt.wantCalled {
				t.Fatalf("handler called = %v, want %v", rec.called, tt.wantCalled)
			}
			if !tt.wantCalled {
				return
			}
			if tt.wantBody != "" && string(rec.body) != tt.wantBody {
				t.Fatalf("handler read %q, want %q", rec.body, tt.wantBody)
			}
			var maxErr *http.MaxBytesError
			if gotMax := errors.As(rec.err, &maxErr); gotMax != tt.wantMaxBytes {
				t.Fatalf("MaxBytesError = %v (err %v), want %v", gotMax, rec.err, tt.wantMaxBytes)
			}
			if tt.wantReadAtMost > 0 && int64(len(rec.body)) > tt.wantReadAtMost {
				t.Fatalf("handler read %d bytes, want at most %d", len(rec.body), tt.wantReadAtMost)
			}
		})
	}
}

// TestBodyLimitDoubleWrapping ensures handlers that apply their own
// http.MaxBytesReader keep working under the server-wide limit.
func TestBodyLimitDoubleWrapping(t *testing.T) {
	tests := []struct {
		name           string
		outerMax       int64
		innerMax       int64
		wantReadAtMost int64
	}{
		{
			name:           "inner limit stays effective under outer limit",
			outerMax:       DefaultMaxBodyBytes,
			innerMax:       16,
			wantReadAtMost: 16,
		},
		{
			name:           "outer limit stays effective under larger inner limit",
			outerMax:       16,
			innerMax:       DefaultMaxBodyBytes,
			wantReadAtMost: 16,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var (
				called bool
				read   []byte
				err    error
			)
			inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				r.Body = http.MaxBytesReader(w, r.Body, tt.innerMax)
				read, err = io.ReadAll(r.Body)
			})

			req := httptest.NewRequest(http.MethodPost, "/api/nodes", strings.NewReader(strings.Repeat("z", 64)))
			// Unknown length so both limits are exercised on the read path
			// instead of the outer one rejecting up front on Content-Length.
			req.ContentLength = -1
			BodyLimit(inner, tt.outerMax).ServeHTTP(httptest.NewRecorder(), req)

			if !called {
				t.Fatal("handler was not called")
			}
			var maxErr *http.MaxBytesError
			if !errors.As(err, &maxErr) {
				t.Fatalf("read error = %v, want *http.MaxBytesError", err)
			}
			if int64(len(read)) > tt.wantReadAtMost {
				t.Fatalf("handler read %d bytes, want at most %d", len(read), tt.wantReadAtMost)
			}
		})
	}
}

// TestBodyLimitPassesThroughMissingBody verifies that requests without a body
// are handed to the next handler untouched.
func TestBodyLimitPassesThroughMissingBody(t *testing.T) {
	tests := []struct {
		name string
		body io.ReadCloser
	}{
		{name: "nil body", body: nil},
		{name: "http.NoBody", body: http.NoBody},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/nodes", nil)
			req.Body = tt.body

			var got io.ReadCloser
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = r.Body
			})
			BodyLimit(handler, 1).ServeHTTP(httptest.NewRecorder(), req)

			if got != tt.body {
				t.Fatalf("handler received body %v, want the original %v", got, tt.body)
			}
		})
	}
}
