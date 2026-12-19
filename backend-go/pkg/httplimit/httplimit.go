// Package httplimit provides an HTTP middleware that bounds inbound request
// bodies so a single oversized POST cannot exhaust server memory.
package httplimit

import "net/http"

// DefaultMaxBodyBytes is the server-wide request body cap (1 MiB). Every
// request body served by Air Traffic Control is small JSON; there are no
// multipart or file uploads.
const DefaultMaxBodyBytes int64 = 1 << 20

// BodyLimit wraps next with a request body cap of max bytes.
//
// next must be non-nil; a nil handler is not a supported input and will panic
// on the first request. A max <= 0 disables limiting and calls next unchanged.
// Requests without a body (nil or http.NoBody) pass through unchanged. When
// the declared Content-Length already exceeds max the request is rejected with
// 413 Request Entity Too Large and next is never called. Otherwise the body is
// wrapped in http.MaxBytesReader so reads past max fail with
// *http.MaxBytesError; the middleware never consumes the body itself.
func BodyLimit(next http.Handler, max int64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if max <= 0 {
			next.ServeHTTP(w, r)
			return
		}
		if r.Body == nil || r.Body == http.NoBody {
			next.ServeHTTP(w, r)
			return
		}
		if r.ContentLength > max {
			http.Error(w, http.StatusText(http.StatusRequestEntityTooLarge), http.StatusRequestEntityTooLarge)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, max)
		next.ServeHTTP(w, r)
	})
}
