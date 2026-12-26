package approval

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/auditapi"
)

// AuditRecorder is the narrow persistence seam satisfied by *auditapi.Store.
type AuditRecorder interface {
	Record(entry auditapi.Entry) error
}

var _ AuditRecorder = (*auditapi.Store)(nil)

var (
	errUnknownAuditEvent = errors.New("approval: unknown audit event")
	safeAuditRequestID   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

// AuditEntryFromEvent maps an approval AuditEvent to an auditapi.Entry matching
// the /api/approvals HTTP contract. Request payloads and ev.Note are never
// copied into the returned entry. Invalid or unsafe request IDs fall back to
// /api/approvals instead of being interpolated into the path.
func AuditEntryFromEvent(ev AuditEvent) (auditapi.Entry, error) {
	var (
		method string
		path   string
		status int
	)
	switch ev.Event {
	case EventCreated:
		method, path, status = http.MethodPost, "/api/approvals", http.StatusCreated
	case EventApproved:
		method, path, status = http.MethodPost, decisionAuditPath(ev.RequestID, "approve"), http.StatusOK
	case EventRejected:
		method, path, status = http.MethodPost, decisionAuditPath(ev.RequestID, "reject"), http.StatusOK
	case EventCancelled:
		method, path, status = http.MethodPost, decisionAuditPath(ev.RequestID, "cancel"), http.StatusOK
	case EventPolicyUpdated:
		method, path, status = http.MethodPut, "/api/approvals/policy", http.StatusOK
	default:
		return auditapi.Entry{}, errUnknownAuditEvent
	}

	ts := ev.Timestamp
	if ts.IsZero() {
		ts = time.Now()
	}
	return auditapi.Entry{
		Timestamp: ts.UTC().Format(time.RFC3339Nano),
		Actor:     ev.Actor,
		Role:      string(ev.ActorRole),
		Method:    method,
		Path:      path,
		Status:    status,
	}, nil
}

// NewAuditEventHandler returns a StoreOptions.OnEvent callback that converts
// approval events via AuditEntryFromEvent and persists them through recorder.
// A nil recorder yields a safe no-op handler. Conversion and recording errors
// are forwarded to onError when non-nil.
func NewAuditEventHandler(recorder AuditRecorder, onError func(error)) func(ctx context.Context, ev AuditEvent) {
	if recorder == nil {
		return func(context.Context, AuditEvent) {}
	}
	return func(_ context.Context, ev AuditEvent) {
		entry, err := AuditEntryFromEvent(ev)
		if err != nil {
			if onError != nil {
				onError(err)
			}
			return
		}
		if err := recorder.Record(entry); err != nil && onError != nil {
			onError(err)
		}
	}
}

func decisionAuditPath(id, action string) string {
	if !safeAuditRequestID.MatchString(id) || strings.Contains(id, "..") {
		return "/api/approvals"
	}
	return "/api/approvals/" + id + "/" + action
}
