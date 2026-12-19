package agent

import "errors"

// Sentinel errors surfaced by the agent transport. Callers compare with
// errors.Is so the HTTP and gRPC layers can map them to explicit statuses.
var (
	// ErrHostNotFound means no live agent session exists for the host.
	ErrHostNotFound = errors.New("agent: no live session for host")
	// ErrSessionClosed means the session ended while a request was in flight.
	ErrSessionClosed = errors.New("agent: session closed")
	// ErrRateLimited means the per-session request budget was exhausted.
	ErrRateLimited = errors.New("agent: request rate limit exceeded")
	// ErrTooManyInflight means the per-session concurrency cap was reached.
	ErrTooManyInflight = errors.New("agent: too many in-flight requests")
	// ErrEnrollmentTokenInvalid covers unknown, used and expired tokens; the
	// message deliberately does not distinguish them to callers.
	ErrEnrollmentTokenInvalid = errors.New("agent: enrollment token is invalid, used or expired")
	// ErrCertificateRevoked means the presented certificate serial is revoked.
	ErrCertificateRevoked = errors.New("agent: certificate revoked")
)
