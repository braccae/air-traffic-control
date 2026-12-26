package approval

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/auditapi"
	"air-traffic-control/backend/pkg/auth"
)

type stubAuditRecorder struct {
	entries []auditapi.Entry
	err     error
}

func (r *stubAuditRecorder) Record(entry auditapi.Entry) error {
	r.entries = append(r.entries, entry)
	return r.err
}

func TestAuditEntryFromEventMappingAndPrivacy(t *testing.T) {
	ts := time.Date(2026, 3, 4, 5, 6, 7, 123456789, time.FixedZone("EST", -5*3600))
	wantTS := ts.UTC().Format(time.RFC3339Nano)
	const secretNote = "SENSITIVE_NOTE_DO_NOT_RECORD"

	cases := []struct {
		name, method, path, actor, role string
		ev                              AuditEvent
		status                          int
	}{
		{"created", http.MethodPost, "/api/approvals", "alice", "operator", AuditEvent{Event: EventCreated, RequestID: "apr_0123", Actor: "alice", ActorRole: auth.RoleOperator, Note: secretNote, Timestamp: ts}, http.StatusCreated},
		{"approved", http.MethodPost, "/api/approvals/apr_0123.a-b/approve", "admin2", "admin", AuditEvent{Event: EventApproved, RequestID: "apr_0123.a-b", Actor: "admin2", ActorRole: auth.RoleAdmin, Note: secretNote, Timestamp: ts}, http.StatusOK},
		{"rejected", http.MethodPost, "/api/approvals/apr_0456/reject", "admin", "admin", AuditEvent{Event: EventRejected, RequestID: "apr_0456", Actor: "admin", ActorRole: auth.RoleAdmin, Note: secretNote, Timestamp: ts}, http.StatusOK},
		{"cancelled", http.MethodPost, "/api/approvals/apr_0789/cancel", "bob", "operator", AuditEvent{Event: EventCancelled, RequestID: "apr_0789", Actor: "bob", ActorRole: auth.RoleOperator, Note: secretNote, Timestamp: ts}, http.StatusOK},
		{"policy_updated", http.MethodPut, "/api/approvals/policy", "admin", "admin", AuditEvent{Event: EventPolicyUpdated, Actor: "admin", ActorRole: auth.RoleAdmin, Note: secretNote, Timestamp: ts}, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entry, err := AuditEntryFromEvent(tc.ev)
			if err != nil {
				t.Fatalf("AuditEntryFromEvent: %v", err)
			}
			if entry.Method != tc.method || entry.Path != tc.path || entry.Status != tc.status ||
				entry.Actor != tc.actor || entry.Role != tc.role || entry.Timestamp != wantTS {
				t.Fatalf("entry = %+v, want method=%s path=%s status=%d actor=%s role=%s ts=%s",
					entry, tc.method, tc.path, tc.status, tc.actor, tc.role, wantTS)
			}
			raw, err := json.Marshal(entry)
			if err != nil || strings.Contains(string(raw), secretNote) {
				t.Fatalf("marshal err=%v or leaked note: %s", err, raw)
			}
		})
	}
}

func TestAuditEntryFromEventZeroTimestampFallback(t *testing.T) {
	before := time.Now().UTC()
	entry, err := AuditEntryFromEvent(AuditEvent{Event: EventCreated, Actor: "alice", ActorRole: auth.RoleOperator})
	after := time.Now().UTC()
	if err != nil || !strings.HasSuffix(entry.Timestamp, "Z") {
		t.Fatalf("entry=%+v err=%v", entry, err)
	}
	got, err := time.Parse(time.RFC3339Nano, entry.Timestamp)
	if err != nil || got.Before(before) || got.After(after) {
		t.Fatalf("timestamp %q (parsed %v) outside [%v, %v], err=%v", entry.Timestamp, got, before, after, err)
	}
}

func TestAuditEntryFromEventUnknownAndIDSanitization(t *testing.T) {
	const rawUnknown = "SECRET_UNKNOWN_EVENT"
	if _, err := AuditEntryFromEvent(AuditEvent{Event: rawUnknown, Actor: "alice", ActorRole: auth.RoleOperator}); err == nil || strings.Contains(err.Error(), rawUnknown) {
		t.Fatalf("unknown event err = %v, want non-nil without raw event", err)
	}

	badIDs := []string{"", "../evil", "a/b", "a..b", ".leading", "has space", "apr_bad\n", "apr_bad\x00id", strings.Repeat("a", 65)}
	for _, evName := range []string{EventApproved, EventRejected, EventCancelled} {
		for _, id := range badIDs {
			entry, err := AuditEntryFromEvent(AuditEvent{Event: evName, RequestID: id, Actor: "admin", ActorRole: auth.RoleAdmin})
			if err != nil || entry.Path != "/api/approvals" {
				t.Fatalf("%s id=%q -> entry=%+v err=%v, want /api/approvals", evName, id, entry, err)
			}
		}
	}
	maxValidID := strings.Repeat("Z", 64)
	if entry, err := AuditEntryFromEvent(AuditEvent{Event: EventApproved, RequestID: maxValidID, Actor: "admin", ActorRole: auth.RoleAdmin}); err != nil || entry.Path != "/api/approvals/"+maxValidID+"/approve" {
		t.Fatalf("64-char valid id -> entry=%+v err=%v", entry, err)
	}
}

func TestNewAuditEventHandler(t *testing.T) {
	ctx := context.Background()
	noop := NewAuditEventHandler(nil, func(err error) { t.Fatalf("unexpected error: %v", err) })
	noop(ctx, AuditEvent{Event: "unknown"})
	noop(ctx, AuditEvent{Event: EventCreated, Actor: "alice", ActorRole: auth.RoleOperator})

	rec := &stubAuditRecorder{}
	var gotErr error
	handler := NewAuditEventHandler(rec, func(err error) { gotErr = err })
	handler(ctx, AuditEvent{Event: "RAW_BAD_EVENT", Actor: "alice", ActorRole: auth.RoleOperator})
	if len(rec.entries) != 0 || gotErr == nil || strings.Contains(gotErr.Error(), "RAW_BAD_EVENT") {
		t.Fatalf("unknown event entries=%d gotErr=%v", len(rec.entries), gotErr)
	}

	sentinel := errors.New("disk full")
	recErr := &stubAuditRecorder{err: sentinel}
	gotErr = nil
	NewAuditEventHandler(recErr, func(err error) { gotErr = err })(ctx, AuditEvent{Event: EventCreated, Actor: "alice", ActorRole: auth.RoleOperator})
	if !errors.Is(gotErr, sentinel) || len(recErr.entries) != 1 {
		t.Fatalf("gotErr=%v entries=%d", gotErr, len(recErr.entries))
	}

	NewAuditEventHandler(recErr, nil)(ctx, AuditEvent{Event: "unknown"})
	NewAuditEventHandler(recErr, nil)(ctx, AuditEvent{Event: EventCreated, Actor: "alice", ActorRole: auth.RoleOperator})
}

func TestApprovalStoreAuditIntegrationSQLite(t *testing.T) {
	auditStore, err := auditapi.OpenAuditStore(filepath.Join(t.TempDir(), "audit.sqlite"))
	if err != nil {
		t.Fatalf("OpenAuditStore: %v", err)
	}
	t.Cleanup(func() { _ = auditStore.Close() })

	clock := newTestClock()
	var handlerErrs []error
	store := openTestStore(t, StoreOptions{
		Now:     clock.Now,
		OnEvent: NewAuditEventHandler(auditStore, func(err error) { handlerErrs = append(handlerErrs, err) }),
	})

	ctx := context.Background()
	secrets := []string{"SECRET_PAYLOAD_1", "SECRET_PAYLOAD_2", "SECRET_PAYLOAD_3", "SECRET_APPROVE_NOTE", "SECRET_REJECT_NOTE", "SECRET_CANCEL_NOTE"}
	mkInput := func(secret string) CreateInput {
		in := baseCreateInput()
		in.Payload = json.RawMessage(`{"token":"` + secret + `"}`)
		return in
	}

	r1, err := store.Create(ctx, mkInput(secrets[0]), admin1)
	if err != nil {
		t.Fatalf("Create r1: %v", err)
	}
	clock.Advance(time.Second)
	if _, err := store.Approve(ctx, r1.ID, secrets[3], admin2); err != nil {
		t.Fatalf("Approve r1: %v", err)
	}
	clock.Advance(time.Second)
	r2, err := store.Create(ctx, mkInput(secrets[1]), alice)
	if err != nil {
		t.Fatalf("Create r2: %v", err)
	}
	clock.Advance(time.Second)
	if _, err := store.Reject(ctx, r2.ID, secrets[4], admin1); err != nil {
		t.Fatalf("Reject r2: %v", err)
	}
	clock.Advance(time.Second)
	r3, err := store.Create(ctx, mkInput(secrets[2]), bob)
	if err != nil {
		t.Fatalf("Create r3: %v", err)
	}
	clock.Advance(time.Second)
	if _, err := store.Cancel(ctx, r3.ID, secrets[5], bob); err != nil {
		t.Fatalf("Cancel r3: %v", err)
	}
	clock.Advance(time.Second)
	if _, err := store.UpdatePolicy(ctx, Policy{RequireApprovalForHighRisk: true, RequireSecondApprover: true, DefaultTTLSeconds: 600, AllowedApproverRoles: []string{"admin"}}, admin1); err != nil {
		t.Fatalf("UpdatePolicy: %v", err)
	}
	if len(handlerErrs) != 0 {
		t.Fatalf("unexpected audit handler errors: %v", handlerErrs)
	}

	entries, err := auditStore.List(auditapi.Query{Limit: 20})
	if err != nil {
		t.Fatalf("auditStore.List: %v", err)
	}
	want := []struct {
		method, path, actor, role string
		status                    int
	}{
		{http.MethodPut, "/api/approvals/policy", "admin", "admin", http.StatusOK},
		{http.MethodPost, "/api/approvals/" + r3.ID + "/cancel", "bob", "operator", http.StatusOK},
		{http.MethodPost, "/api/approvals", "bob", "operator", http.StatusCreated},
		{http.MethodPost, "/api/approvals/" + r2.ID + "/reject", "admin", "admin", http.StatusOK},
		{http.MethodPost, "/api/approvals", "alice", "operator", http.StatusCreated},
		{http.MethodPost, "/api/approvals/" + r1.ID + "/approve", "admin2", "admin", http.StatusOK},
		{http.MethodPost, "/api/approvals", "admin", "admin", http.StatusCreated},
	}
	if len(entries) != len(want) {
		t.Fatalf("got %d audit entries (%+v), want %d", len(entries), entries, len(want))
	}
	for i, w := range want {
		e := entries[i]
		if e.Method != w.method || e.Path != w.path || e.Status != w.status || e.Actor != w.actor || e.Role != w.role {
			t.Fatalf("entry[%d] = %+v, want %+v", i, e, w)
		}
		if _, err := time.Parse(time.RFC3339Nano, e.Timestamp); err != nil {
			t.Fatalf("entry[%d] invalid timestamp %q: %v", i, e.Timestamp, err)
		}
		raw, _ := json.Marshal(e)
		for _, secret := range secrets {
			if strings.Contains(string(raw), secret) {
				t.Fatalf("entry[%d] leaked %q: %s", i, secret, raw)
			}
		}
	}
}
