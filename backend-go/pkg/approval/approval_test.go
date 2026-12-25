package approval

import (
	"air-traffic-control/backend/pkg/auth"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	admin1  = auth.Principal{Username: "admin", Role: auth.RoleAdmin}
	admin2  = auth.Principal{Username: "admin2", Role: auth.RoleAdmin}
	alice   = auth.Principal{Username: "alice", Role: auth.RoleOperator}
	bob     = auth.Principal{Username: "bob", Role: auth.RoleOperator}
	viewer1 = auth.Principal{Username: "viewer", Role: auth.RoleViewer}
)

type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func newTestClock() *testClock {
	return &testClock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
}
func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func openTestStore(t *testing.T, opts StoreOptions) *Store {
	t.Helper()
	if opts.Now == nil {
		opts.Now = newTestClock().Now
	}
	s, err := OpenStore(filepath.Join(t.TempDir(), "approvals.sqlite"), opts)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func intPtr(v int) *int { return &v }

func baseCreateInput() CreateInput {
	return CreateInput{Kind: "deployment", Title: "Deploy app", TargetHost: "host-a", Action: "deploy", RiskLevel: RiskHigh, Payload: json.RawMessage(`{"env":"prod"}`)}
}

func newMux(s *Store) *http.ServeMux {
	mux := http.NewServeMux()
	NewAPI(s).Register(mux)
	return mux
}

func doRequest(mux *http.ServeMux, method, path string, p *auth.Principal, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if p != nil {
		req = req.WithContext(auth.WithPrincipal(req.Context(), *p))
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func decodeBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return out
}

func TestOpenStoreValidationPermissionsAndPersistence(t *testing.T) {
	if _, err := OpenStore("   ", StoreOptions{}); !errors.Is(err, ErrValidation) {
		t.Fatalf("empty path error = %v, want ErrValidation", err)
	}
	notDir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStore(filepath.Join(notDir, "db.sqlite"), StoreOptions{}); err == nil {
		t.Fatal("expected MkdirAll failure under a regular file")
	}
	if _, err := OpenStore(t.TempDir(), StoreOptions{}); err == nil {
		t.Fatal("expected OpenFile failure when path is a directory")
	}
	badURI := "file:" + filepath.Join(t.TempDir(), "missing", "db.sqlite") + "?mode=rw"
	if _, err := OpenStore(badURI, StoreOptions{}); err == nil {
		t.Fatal("expected schema error for missing file URI database")
	}
	path := filepath.Join(t.TempDir(), "nested", "approvals.sqlite")
	clock := newTestClock()
	s, err := OpenStore(path, StoreOptions{Now: clock.Now})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("db permissions = %o, want 600", got)
	}
	var journalMode string
	if err := s.db.QueryRow(`PRAGMA journal_mode`).Scan(&journalMode); err != nil || !strings.EqualFold(journalMode, "wal") {
		t.Fatalf("journal_mode = %q, err = %v", journalMode, err)
	}
	var busyTimeout int
	if err := s.db.QueryRow(`PRAGMA busy_timeout`).Scan(&busyTimeout); err != nil || busyTimeout != 5000 {
		t.Fatalf("busy_timeout = %d, err = %v", busyTimeout, err)
	}
	ctx := context.Background()
	req, err := s.Create(ctx, baseCreateInput(), alice)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := s.UpdatePolicy(ctx, Policy{RequireApprovalForHighRisk: true, RequireSecondApprover: false, DefaultTTLSeconds: 120, AllowedApproverRoles: []string{"admin", "operator"}}, admin1); err != nil {
		t.Fatalf("UpdatePolicy: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reopened, err := OpenStore(path, StoreOptions{Now: clock.Now})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()
	got, err := reopened.Get(ctx, req.ID)
	if err != nil || got.Title != req.Title || got.Status != StatusPending {
		t.Fatalf("persisted request = %+v, err = %v", got, err)
	}
	pol, err := reopened.GetPolicy(ctx)
	if err != nil || pol.DefaultTTLSeconds != 120 || len(pol.AllowedApproverRoles) != 2 {
		t.Fatalf("persisted policy = %+v, err = %v", pol, err)
	}
	var nilStore *Store
	if err := nilStore.Close(); err != nil {
		t.Fatalf("nil Close = %v", err)
	}
	if err := (&Store{}).Close(); err != nil {
		t.Fatalf("empty Close = %v", err)
	}
}

func TestPolicyValidationAndEvents(t *testing.T) {
	var events []AuditEvent
	clock := newTestClock()
	s := openTestStore(t, StoreOptions{Now: clock.Now, OnEvent: func(_ context.Context, ev AuditEvent) { events = append(events, ev) }})
	ctx := context.Background()
	pol, err := s.GetPolicy(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !pol.RequireApprovalForHighRisk || !pol.RequireSecondApprover || pol.DefaultTTLSeconds != DefaultTTLSeconds || len(pol.AllowedApproverRoles) != 1 || pol.AllowedApproverRoles[0] != "admin" {
		t.Fatalf("default policy = %+v", pol)
	}
	if !pol.RequiresApproval(RiskHigh) || !pol.RequiresApproval(RiskCritical) || pol.RequiresApproval(RiskMedium) || pol.RequiresApproval(RiskLow) {
		t.Fatal("RequiresApproval classification mismatch")
	}
	if !pol.AllowsRole(auth.RoleAdmin) || pol.AllowsRole(auth.RoleOperator) || pol.AllowsRole(auth.Role("")) {
		t.Fatal("AllowsRole mismatch")
	}
	off := Policy{RequireApprovalForHighRisk: false, RequireSecondApprover: false, DefaultTTLSeconds: 60, AllowedApproverRoles: []string{"admin"}}
	if off.RequiresApproval(RiskCritical) {
		t.Fatal("disabled policy should not require approval")
	}
	invalid := []Policy{
		{DefaultTTLSeconds: 59, AllowedApproverRoles: []string{"admin"}},
		{DefaultTTLSeconds: 604801, AllowedApproverRoles: []string{"admin"}},
		{DefaultTTLSeconds: 60, AllowedApproverRoles: []string{"root"}},
		{DefaultTTLSeconds: 60, AllowedApproverRoles: []string{}},
	}
	for _, p := range invalid {
		if _, err := ValidatePolicy(p); !errors.Is(err, ErrValidation) {
			t.Fatalf("ValidatePolicy(%+v) error = %v, want ErrValidation", p, err)
		}
	}
	norm, err := ValidatePolicy(Policy{RequireApprovalForHighRisk: true, RequireSecondApprover: true, DefaultTTLSeconds: 60, AllowedApproverRoles: []string{"ADMIN", " admin ", "operator"}})
	if err != nil || len(norm.AllowedApproverRoles) != 2 || norm.AllowedApproverRoles[0] != "admin" || norm.AllowedApproverRoles[1] != "operator" {
		t.Fatalf("normalized policy = %+v, err = %v", norm, err)
	}
	valid := Policy{RequireApprovalForHighRisk: true, RequireSecondApprover: false, DefaultTTLSeconds: 180, AllowedApproverRoles: []string{"admin", "operator"}}
	if _, err := s.UpdatePolicy(ctx, valid, auth.Principal{}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("empty actor error = %v, want ErrUnauthorized", err)
	}
	if _, err := s.UpdatePolicy(ctx, valid, auth.Principal{Username: "x", Role: "invalid"}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("invalid role actor error = %v, want ErrUnauthorized", err)
	}
	if _, err := s.UpdatePolicy(ctx, valid, alice); !errors.Is(err, ErrForbidden) {
		t.Fatalf("operator UpdatePolicy error = %v, want ErrForbidden", err)
	}
	if _, err := s.UpdatePolicy(ctx, invalid[0], admin1); !errors.Is(err, ErrValidation) {
		t.Fatalf("invalid policy error = %v, want ErrValidation", err)
	}
	updated, err := s.UpdatePolicy(ctx, valid, admin1)
	if err != nil || updated.DefaultTTLSeconds != 180 {
		t.Fatalf("UpdatePolicy = %+v, err = %v", updated, err)
	}
	persisted, err := s.GetPolicy(ctx)
	if err != nil || persisted.DefaultTTLSeconds != 180 || len(persisted.AllowedApproverRoles) != 2 {
		t.Fatalf("GetPolicy after update = %+v, err = %v", persisted, err)
	}
	if len(events) != 1 || events[0].Event != EventPolicyUpdated || events[0].Actor != "admin" || events[0].ActorRole != auth.RoleAdmin || !events[0].Timestamp.Equal(clock.Now()) {
		t.Fatalf("events = %+v", events)
	}
	_ = s.Close()
	if _, err := s.GetPolicy(ctx); err == nil {
		t.Fatal("expected GetPolicy error after close")
	}
	if _, err := s.UpdatePolicy(ctx, valid, admin1); err == nil {
		t.Fatal("expected UpdatePolicy error after close")
	}
}

func TestCreateValidationAndEvents(t *testing.T) {
	var events []AuditEvent
	clock := newTestClock()
	s := openTestStore(t, StoreOptions{Now: clock.Now, OnEvent: func(_ context.Context, ev AuditEvent) { events = append(events, ev) }})
	ctx := context.Background()
	base := baseCreateInput()
	if _, err := s.Create(ctx, base, auth.Principal{}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("empty actor error = %v, want ErrUnauthorized", err)
	}
	if _, err := s.Create(ctx, base, auth.Principal{Username: "x", Role: "nope"}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("invalid role error = %v, want ErrUnauthorized", err)
	}
	if _, err := s.Create(ctx, base, viewer1); !errors.Is(err, ErrForbidden) {
		t.Fatalf("viewer create error = %v, want ErrForbidden", err)
	}
	bad := []CreateInput{
		{Title: "t", Action: "a", RiskLevel: RiskLow},
		{Kind: strings.Repeat("k", 65), Title: "t", Action: "a", RiskLevel: RiskLow},
		{Kind: "k", Action: "a", RiskLevel: RiskLow},
		{Kind: "k", Title: strings.Repeat("t", 201), Action: "a", RiskLevel: RiskLow},
		{Kind: "k", Title: "t", RiskLevel: RiskLow},
		{Kind: "k", Title: "t", Action: strings.Repeat("a", 129), RiskLevel: RiskLow},
		{Kind: "k", Title: "t", Action: "a", TargetHost: strings.Repeat("h", 254), RiskLevel: RiskLow},
		{Kind: "k", Title: "t", Action: "a", RiskLevel: "urgent"},
		{Kind: "k", Title: "t", Action: "a", RiskLevel: RiskLow, Payload: json.RawMessage(`{bad`)},
		{Kind: "k", Title: "t", Action: "a", RiskLevel: RiskLow, Payload: json.RawMessage(`"` + strings.Repeat("x", 8192) + `"`)},
		{Kind: "k", Title: "t", Action: "a", RiskLevel: RiskLow, TTLSeconds: intPtr(59)},
		{Kind: "k", Title: "t", Action: "a", RiskLevel: RiskLow, TTLSeconds: intPtr(604801)},
	}
	for i, in := range bad {
		if _, err := s.Create(ctx, in, alice); !errors.Is(err, ErrValidation) {
			t.Fatalf("bad create %d error = %v, want ErrValidation", i, err)
		}
	}
	req, err := s.Create(ctx, CreateInput{Kind: " deployment ", Title: " Deploy ", Action: " deploy ", TargetHost: " host-a ", RiskLevel: RiskHigh, Payload: json.RawMessage(`null`)}, alice)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if !strings.HasPrefix(req.ID, "apr_") || req.Kind != "deployment" || req.Title != "Deploy" || req.Action != "deploy" || req.TargetHost != "host-a" || req.PayloadJSON != "" || req.Status != StatusPending || req.RequestedBy != "alice" || req.RequestedRole != auth.RoleOperator {
		t.Fatalf("created request = %+v", req)
	}
	if !req.CreatedAt.Equal(clock.Now()) || !req.ExpiresAt.Equal(clock.Now().Add(DefaultTTLSeconds*time.Second)) {
		t.Fatalf("timestamps = %v / %v", req.CreatedAt, req.ExpiresAt)
	}
	withTTL, err := s.Create(ctx, CreateInput{Kind: "k", Title: "t", Action: "a", RiskLevel: RiskLow, TTLSeconds: intPtr(90), Payload: json.RawMessage(`{"x":1}`)}, bob)
	if err != nil || !withTTL.ExpiresAt.Equal(clock.Now().Add(90*time.Second)) || withTTL.PayloadJSON != `{"x":1}` {
		t.Fatalf("TTL create = %+v, err = %v", withTTL, err)
	}
	if len(events) != 2 || events[0].Event != EventCreated || events[0].RequestID != req.ID || events[0].Actor != "alice" || events[1].RequestID != withTTL.ID {
		t.Fatalf("events = %+v", events)
	}
	noCallback := openTestStore(t, StoreOptions{Now: clock.Now})
	if _, err := noCallback.Create(ctx, base, alice); err != nil {
		t.Fatalf("create without callback: %v", err)
	}
	closed := openTestStore(t, StoreOptions{Now: clock.Now})
	_ = closed.Close()
	if _, err := closed.Create(ctx, base, alice); err == nil {
		t.Fatal("expected Create loadPolicy error on closed store")
	}
	broken := openTestStore(t, StoreOptions{Now: clock.Now})
	if _, err := broken.db.Exec(`DROP TABLE approval_requests`); err != nil {
		t.Fatal(err)
	}
	if _, err := broken.Create(ctx, base, alice); err == nil {
		t.Fatal("expected Create insert error when table is missing")
	}
}

func TestGetListFiltersAndExpiry(t *testing.T) {
	clock := newTestClock()
	s := openTestStore(t, StoreOptions{Now: clock.Now})
	ctx := context.Background()
	r1, err := s.Create(ctx, CreateInput{Kind: "k", Title: "r1", Action: "a", TargetHost: "host-a", RiskLevel: RiskLow, TTLSeconds: intPtr(60)}, alice)
	if err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Second)
	r2, err := s.Create(ctx, CreateInput{Kind: "k", Title: "r2", Action: "a", TargetHost: "host-b", RiskLevel: RiskHigh, TTLSeconds: intPtr(120)}, admin1)
	if err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Second)
	r3, err := s.Create(ctx, CreateInput{Kind: "k", Title: "r3", Action: "a", TargetHost: "host-a", RiskLevel: RiskMedium, TTLSeconds: intPtr(60)}, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, "   "); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty Get error = %v, want ErrNotFound", err)
	}
	if _, err := s.Get(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing Get error = %v, want ErrNotFound", err)
	}
	if _, err := s.List(ctx, ListFilter{Status: "bogus"}); !errors.Is(err, ErrValidation) {
		t.Fatalf("invalid status filter error = %v, want ErrValidation", err)
	}
	all, err := s.List(ctx, ListFilter{})
	if err != nil || len(all) != 3 {
		t.Fatalf("List all = %d, err = %v", len(all), err)
	}
	if all[0].ID != r3.ID || all[1].ID != r2.ID || all[2].ID != r1.ID {
		t.Fatalf("List order = %v, %v, %v", all[0].ID, all[1].ID, all[2].ID)
	}
	hostA, err := s.List(ctx, ListFilter{TargetHost: " host-a "})
	if err != nil || len(hostA) != 2 {
		t.Fatalf("List host-a = %d, err = %v", len(hostA), err)
	}
	if _, err := s.Approve(ctx, r2.ID, "ok", admin2); err != nil {
		t.Fatalf("Approve r2: %v", err)
	}
	approved, err := s.List(ctx, ListFilter{Status: StatusApproved})
	if err != nil || len(approved) != 1 || approved[0].ID != r2.ID {
		t.Fatalf("List approved = %+v, err = %v", approved, err)
	}
	byAlice, err := s.List(ctx, ListFilter{RequestedBy: "alice", Limit: 1})
	if err != nil || len(byAlice) != 1 {
		t.Fatalf("List alice limit = %+v, err = %v", byAlice, err)
	}
	none, err := s.List(ctx, ListFilter{RequestedBy: "nobody"})
	if err != nil || none == nil || len(none) != 0 {
		t.Fatalf("List nobody = %#v, err = %v", none, err)
	}
	clock.Advance(61 * time.Second)
	expired, err := s.Get(ctx, r1.ID)
	if err != nil || expired.Status != StatusExpired {
		t.Fatalf("Get expired = %+v, err = %v", expired, err)
	}
	if _, err := s.Approve(ctx, r1.ID, "", admin2); !errors.Is(err, ErrConflict) {
		t.Fatalf("Approve already expired error = %v, want ErrConflict", err)
	}
	if _, err := s.Reject(ctx, r3.ID, "", admin2); !errors.Is(err, ErrExpired) {
		t.Fatalf("Reject expired error = %v, want ErrExpired", err)
	}
	gotR3, err := s.Get(ctx, r3.ID)
	if err != nil || gotR3.Status != StatusExpired {
		t.Fatalf("r3 after expired reject = %+v, err = %v", gotR3, err)
	}
	expiredList, err := s.List(ctx, ListFilter{Status: StatusExpired})
	if err != nil || len(expiredList) != 2 {
		t.Fatalf("List expired = %+v, err = %v", expiredList, err)
	}
	pending, err := s.List(ctx, ListFilter{Status: StatusPending})
	if err != nil || len(pending) != 0 {
		t.Fatalf("List pending = %+v, err = %v", pending, err)
	}
	_ = s.Close()
	if _, err := s.Get(ctx, r2.ID); err == nil {
		t.Fatal("expected Get error after close")
	}
	if _, err := s.List(ctx, ListFilter{}); err == nil {
		t.Fatal("expected List error after close")
	}
}

func TestDecisionAuthorizationAndTransitions(t *testing.T) {
	clock := newTestClock()
	var events []AuditEvent
	s := openTestStore(t, StoreOptions{Now: clock.Now, OnEvent: func(_ context.Context, ev AuditEvent) { events = append(events, ev) }})
	ctx := context.Background()
	base := baseCreateInput()
	base.RiskLevel = RiskLow
	req, err := s.Create(ctx, base, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Approve(ctx, req.ID, "", auth.Principal{}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("empty actor approve error = %v, want ErrUnauthorized", err)
	}
	if _, err := s.Reject(ctx, req.ID, "", auth.Principal{Username: "x", Role: "bad"}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("invalid role reject error = %v, want ErrUnauthorized", err)
	}
	if _, err := s.Cancel(ctx, req.ID, "", auth.Principal{Username: "x"}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("invalid role cancel error = %v, want ErrUnauthorized", err)
	}
	if _, err := s.Reject(ctx, req.ID, strings.Repeat("n", 501), admin1); !errors.Is(err, ErrValidation) {
		t.Fatalf("long note error = %v, want ErrValidation", err)
	}
	if _, err := s.Approve(ctx, "   ", "", admin1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty id approve error = %v, want ErrNotFound", err)
	}
	if _, err := s.Approve(ctx, "missing", "", admin1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing id approve error = %v, want ErrNotFound", err)
	}
	if _, err := s.Approve(ctx, req.ID, "", alice); !errors.Is(err, ErrForbidden) {
		t.Fatalf("operator approve error = %v, want ErrForbidden", err)
	}
	if _, err := s.Reject(ctx, req.ID, "", alice); !errors.Is(err, ErrForbidden) {
		t.Fatalf("operator reject error = %v, want ErrForbidden", err)
	}
	selfReq, err := s.Create(ctx, base, admin1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Approve(ctx, selfReq.ID, "", admin1); !errors.Is(err, ErrForbidden) {
		t.Fatalf("self approve with second approver error = %v, want ErrForbidden", err)
	}
	stillPending, err := s.Get(ctx, selfReq.ID)
	if err != nil || stillPending.Status != StatusPending {
		t.Fatalf("self request after denied approval = %+v, err = %v", stillPending, err)
	}
	// Rejection is not blocked by the second-approver rule.
	rejectedSelf, err := s.Reject(ctx, selfReq.ID, "not needed", admin1)
	if err != nil || rejectedSelf.Status != StatusRejected || rejectedSelf.DecidedBy != "admin" {
		t.Fatalf("self reject = %+v, err = %v", rejectedSelf, err)
	}
	if _, err := s.UpdatePolicy(ctx, Policy{RequireApprovalForHighRisk: true, RequireSecondApprover: false, DefaultTTLSeconds: 300, AllowedApproverRoles: []string{"admin", "operator"}}, admin1); err != nil {
		t.Fatal(err)
	}
	self2, err := s.Create(ctx, base, admin1)
	if err != nil {
		t.Fatal(err)
	}
	approvedSelf, err := s.Approve(ctx, self2.ID, "ok", admin1)
	if err != nil || approvedSelf.Status != StatusApproved || approvedSelf.DecidedBy != "admin" || approvedSelf.DecidedRole != auth.RoleAdmin || approvedSelf.DecisionNote != "ok" || approvedSelf.DecidedAt == nil {
		t.Fatalf("self approve without second approver = %+v, err = %v", approvedSelf, err)
	}
	if _, err := s.Reject(ctx, self2.ID, "", admin2); !errors.Is(err, ErrConflict) {
		t.Fatalf("double reject error = %v, want ErrConflict", err)
	}
	if _, err := s.Cancel(ctx, self2.ID, "", admin2); !errors.Is(err, ErrConflict) {
		t.Fatalf("cancel approved error = %v, want ErrConflict", err)
	}
	approveReq, err := s.Create(ctx, base, alice)
	if err != nil {
		t.Fatal(err)
	}
	approved, err := s.Approve(ctx, approveReq.ID, "  looks good  ", bob)
	if err != nil || approved.Status != StatusApproved || approved.DecidedBy != "bob" || approved.DecidedRole != auth.RoleOperator || approved.DecisionNote != "looks good" {
		t.Fatalf("operator approve = %+v, err = %v", approved, err)
	}
	if _, err := s.Approve(ctx, approveReq.ID, "", admin2); !errors.Is(err, ErrConflict) {
		t.Fatalf("double approve error = %v, want ErrConflict", err)
	}
	cancelOwn, err := s.Create(ctx, base, alice)
	if err != nil {
		t.Fatal(err)
	}
	cancelled, err := s.Cancel(ctx, cancelOwn.ID, "no longer needed", alice)
	if err != nil || cancelled.Status != StatusCancelled || cancelled.DecidedBy != "alice" || cancelled.DecisionNote != "no longer needed" {
		t.Fatalf("requester cancel = %+v, err = %v", cancelled, err)
	}
	if _, err := s.Reject(ctx, cancelOwn.ID, "", admin1); !errors.Is(err, ErrConflict) {
		t.Fatalf("reject cancelled error = %v, want ErrConflict", err)
	}
	cancelOther, err := s.Create(ctx, base, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Cancel(ctx, cancelOther.ID, "", bob); !errors.Is(err, ErrForbidden) {
		t.Fatalf("other user cancel error = %v, want ErrForbidden", err)
	}
	cancelledByAdmin, err := s.Cancel(ctx, cancelOther.ID, "admin override", admin1)
	if err != nil || cancelledByAdmin.Status != StatusCancelled || cancelledByAdmin.DecidedBy != "admin" {
		t.Fatalf("admin cancel = %+v, err = %v", cancelledByAdmin, err)
	}
	eventNames := map[string]int{}
	for _, ev := range events {
		eventNames[ev.Event]++
	}
	for _, name := range []string{EventCreated, EventApproved, EventRejected, EventCancelled, EventPolicyUpdated} {
		if eventNames[name] == 0 {
			t.Fatalf("missing event %q in %+v", name, events)
		}
	}
	_ = s.Close()
	if _, err := s.Approve(ctx, "x", "", admin1); err == nil {
		t.Fatal("expected Approve error after close")
	}
}

func TestExpiredDecisionSelfApprovalReturnsExpired(t *testing.T) {
	clock := newTestClock()
	s := openTestStore(t, StoreOptions{Now: clock.Now})
	ctx := context.Background()
	in := baseCreateInput()
	in.TTLSeconds = intPtr(60)
	req, err := s.Create(ctx, in, admin1)
	if err != nil {
		t.Fatal(err)
	}
	clock.Advance(60 * time.Second)
	if _, err := s.Approve(ctx, req.ID, "", admin1); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired self approval error = %v, want ErrExpired", err)
	}
	got, err := s.Get(ctx, req.ID)
	if err != nil || got.Status != StatusExpired {
		t.Fatalf("request after expired approval = %+v, err = %v", got, err)
	}
}

func TestConcurrentAccess(t *testing.T) {
	clock := newTestClock()
	s := openTestStore(t, StoreOptions{Now: clock.Now})
	ctx := context.Background()
	req, err := s.Create(ctx, baseCreateInput(), alice)
	if err != nil {
		t.Fatal(err)
	}
	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			p := auth.Principal{Username: fmt.Sprintf("admin-%d", i), Role: auth.RoleAdmin}
			_, err := s.Approve(ctx, req.ID, fmt.Sprintf("note-%d", i), p)
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	success, conflict := 0, 0
	for err := range errs {
		switch {
		case err == nil:
			success++
		case errors.Is(err, ErrConflict):
			conflict++
		default:
			t.Fatalf("unexpected concurrent decision error: %v", err)
		}
	}
	if success != 1 || conflict != workers-1 {
		t.Fatalf("success = %d, conflict = %d", success, conflict)
	}
	final, err := s.Get(ctx, req.ID)
	if err != nil || final.Status != StatusApproved {
		t.Fatalf("final request = %+v, err = %v", final, err)
	}
	for i := 0; i < 12; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			_, err := s.Create(ctx, CreateInput{Kind: "k", Title: fmt.Sprintf("concurrent-%d", i), Action: "a", RiskLevel: RiskLow}, alice)
			if err != nil {
				t.Errorf("concurrent create: %v", err)
			}
		}(i)
		go func() {
			defer wg.Done()
			if _, err := s.List(ctx, ListFilter{Limit: 10}); err != nil {
				t.Errorf("concurrent list: %v", err)
			}
		}()
	}
	wg.Wait()
}

func TestAPINilStoreAndRouting(t *testing.T) {
	mux := http.NewServeMux()
	NewAPI(nil).Register(mux)
	cases := []struct {
		method, path string
	}{
		{http.MethodGet, "/api/approvals"},
		{http.MethodGet, "/api/approvals/policy"},
		{http.MethodGet, "/api/approvals/abc"},
		{http.MethodPost, "/api/approvals"},
		{http.MethodPut, "/api/approvals/policy"},
		{http.MethodPost, "/api/approvals/abc/approve"},
		{http.MethodPost, "/api/approvals/abc/reject"},
		{http.MethodPost, "/api/approvals/abc/cancel"},
	}
	for _, tc := range cases {
		rec := doRequest(mux, tc.method, tc.path, &admin1, `{}`)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s status = %d, want 503", tc.method, tc.path, rec.Code)
		}
	}
	rec := doRequest(mux, http.MethodDelete, "/api/approvals", &admin1, "")
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, POST" {
		t.Fatalf("DELETE /api/approvals status = %d, Allow = %q", rec.Code, rec.Header().Get("Allow"))
	}
	var nilAPI *API
	nilAPI.Register(http.NewServeMux())
	NewAPI(nil).Register(nil)
	NewAPI(nil).Register(http.NewServeMux())
}

func TestAPIValidationAndBodyLimits(t *testing.T) {
	clock := newTestClock()
	s := openTestStore(t, StoreOptions{Now: clock.Now})
	mux := newMux(s)
	createBody := `{"kind":"deployment","title":"Deploy","action":"deploy","riskLevel":"high"}`
	if rec := doRequest(mux, http.MethodPost, "/api/approvals", nil, createBody); rec.Code != http.StatusUnauthorized {
		t.Fatalf("create without principal status = %d", rec.Code)
	}
	emptyUser := auth.Principal{Username: " ", Role: auth.RoleAdmin}
	if rec := doRequest(mux, http.MethodPost, "/api/approvals", &emptyUser, createBody); rec.Code != http.StatusUnauthorized {
		t.Fatalf("create empty username status = %d", rec.Code)
	}
	badRole := auth.Principal{Username: "x", Role: "nope"}
	if rec := doRequest(mux, http.MethodPost, "/api/approvals", &badRole, createBody); rec.Code != http.StatusUnauthorized {
		t.Fatalf("create bad role status = %d", rec.Code)
	}
	for _, path := range []string{"/api/approvals/x/approve", "/api/approvals/x/reject", "/api/approvals/x/cancel"} {
		if rec := doRequest(mux, http.MethodPost, path, nil, ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("POST %s without principal status = %d", path, rec.Code)
		}
	}
	if rec := doRequest(mux, http.MethodPut, "/api/approvals/policy", nil, `{}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("policy PUT without principal status = %d", rec.Code)
	}
	badBodies := []string{
		`{`,
		`{"kind":"deployment","title":"Deploy","action":"deploy","riskLevel":"high","unknown":true}`,
		createBody + ` trailing`,
		createBody + `{}`,
	}
	for _, body := range badBodies {
		rec := doRequest(mux, http.MethodPost, "/api/approvals", &admin1, body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bad create body %q status = %d, want 400", body, rec.Code)
		}
	}
	if rec := doRequest(mux, http.MethodPost, "/api/approvals", &admin1, `{"kind":"k","title":"t","action":"a","riskLevel":"secret-risk"}`); rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), "secret-risk") {
		t.Fatalf("invalid risk response = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(mux, http.MethodPost, "/api/approvals", &admin1, `{"kind":"k","title":"t","action":"a","riskLevel":"low","payload":{"a":[1,2]}}`); rec.Code != http.StatusCreated {
		t.Fatalf("valid create status = %d body=%s", rec.Code, rec.Body.String())
	}
	oversize := strings.Repeat("x", 17<<10)
	bigCreate := `{"kind":"k","title":"` + oversize + `","action":"a","riskLevel":"low"}`
	if rec := doRequest(mux, http.MethodPost, "/api/approvals", &admin1, bigCreate); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize create status = %d, want 413", rec.Code)
	}
	bigPolicy := `{"requireApprovalForHighRisk":true,"requireSecondApprover":true,"defaultTTLSeconds":60,"allowedApproverRoles":["` + oversize + `"]}`
	if rec := doRequest(mux, http.MethodPut, "/api/approvals/policy", &admin1, bigPolicy); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize policy status = %d, want 413", rec.Code)
	}
	bigDecision := `{"note":"` + oversize + `"}`
	if rec := doRequest(mux, http.MethodPost, "/api/approvals/x/approve", &admin1, bigDecision); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize decision status = %d, want 413", rec.Code)
	}
	for _, limit := range []string{"abc", "0", "-1"} {
		if rec := doRequest(mux, http.MethodGet, "/api/approvals?limit="+limit, nil, ""); rec.Code != http.StatusBadRequest {
			t.Fatalf("limit %q status = %d, want 400", limit, rec.Code)
		}
	}
	if rec := doRequest(mux, http.MethodGet, "/api/approvals?status=bogus", nil, ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad status filter status = %d, want 400", rec.Code)
	}
	if rec := doRequest(mux, http.MethodGet, "/api/approvals/missing", nil, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("missing GET status = %d, want 404", rec.Code)
	}
	if rec := doRequest(mux, http.MethodPost, "/api/approvals/missing/approve", &admin1, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("missing approve status = %d, want 404", rec.Code)
	}
	for _, path := range []string{"/api/approvals/", "/api/approvals/policy/approve", "/api/approvals/x/unknown"} {
		if rec := doRequest(mux, http.MethodPost, path, &admin1, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("POST %s status = %d, want 404", path, rec.Code)
		}
	}
	if rec := doRequest(mux, http.MethodDelete, "/api/approvals/x", &admin1, ""); rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET" {
		t.Fatalf("DELETE request status = %d Allow=%q", rec.Code, rec.Header().Get("Allow"))
	}
	if rec := doRequest(mux, http.MethodGet, "/api/approvals/x/approve", &admin1, ""); rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "POST" {
		t.Fatalf("GET approve status = %d Allow=%q", rec.Code, rec.Header().Get("Allow"))
	}
	if rec := doRequest(mux, http.MethodPost, "/api/approvals/policy", &admin1, "{}"); rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, PUT" {
		t.Fatalf("POST policy status = %d Allow=%q", rec.Code, rec.Header().Get("Allow"))
	}
	if rec := doRequest(mux, http.MethodPut, "/api/approvals/x/approve", &admin1, "{}"); rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "POST" {
		t.Fatalf("PUT approve status = %d Allow=%q", rec.Code, rec.Header().Get("Allow"))
	}
}

func TestAPIRBACWorkflowsAndPolicy(t *testing.T) {
	clock := newTestClock()
	s := openTestStore(t, StoreOptions{Now: clock.Now})
	mux := newMux(s)
	createBody := `{"kind":"deployment","title":"Deploy","targetHost":"host-a","action":"deploy","riskLevel":"high","payload":{"env":"prod"}}`
	if rec := doRequest(mux, http.MethodPost, "/api/approvals", &viewer1, createBody); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer create status = %d, want 403", rec.Code)
	}
	rec := doRequest(mux, http.MethodPost, "/api/approvals", &alice, createBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d body=%s", rec.Code, rec.Body.String())
	}
	created := decodeBody(t, rec)
	id, _ := created["id"].(string)
	if id == "" || created["status"] != string(StatusPending) || created["requestedBy"] != "alice" || created["requestedRole"] != string(auth.RoleOperator) {
		t.Fatalf("create response = %+v", created)
	}
	if rec := doRequest(mux, http.MethodPost, "/api/approvals/"+id+"/approve", &alice, `{}`); rec.Code != http.StatusForbidden {
		t.Fatalf("operator approve status = %d, want 403", rec.Code)
	}
	rec = doRequest(mux, http.MethodPost, "/api/approvals/"+id+"/approve", &admin1, `{"note":"approved by admin1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("approve status = %d body=%s", rec.Code, rec.Body.String())
	}
	approved := decodeBody(t, rec)
	if approved["status"] != string(StatusApproved) || approved["decidedBy"] != "admin" || approved["decisionNote"] != "approved by admin1" || approved["decidedAt"] == nil {
		t.Fatalf("approve response = %+v", approved)
	}
	if rec := doRequest(mux, http.MethodPost, "/api/approvals/"+id+"/approve", &admin2, ``); rec.Code != http.StatusConflict {
		t.Fatalf("double approve status = %d, want 409", rec.Code)
	}
	if rec := doRequest(mux, http.MethodPost, "/api/approvals/"+id+"/reject", &admin2, ``); rec.Code != http.StatusConflict {
		t.Fatalf("reject approved status = %d, want 409", rec.Code)
	}
	if rec := doRequest(mux, http.MethodPost, "/api/approvals/"+id+"/cancel", &admin2, ``); rec.Code != http.StatusConflict {
		t.Fatalf("cancel approved status = %d, want 409", rec.Code)
	}
	if rec := doRequest(mux, http.MethodGet, "/api/approvals/"+id, nil, ""); rec.Code != http.StatusOK || decodeBody(t, rec)["status"] != string(StatusApproved) {
		t.Fatalf("get approved status = %d body=%s", rec.Code, rec.Body.String())
	}
	selfRec := doRequest(mux, http.MethodPost, "/api/approvals", &admin1, createBody)
	selfID := decodeBody(t, selfRec)["id"].(string)
	if rec := doRequest(mux, http.MethodPost, "/api/approvals/"+selfID+"/approve", &admin1, `{}`); rec.Code != http.StatusForbidden {
		t.Fatalf("self approve status = %d, want 403", rec.Code)
	}
	// Reject, requester cancel, and admin cancel flows.
	rejectRec := doRequest(mux, http.MethodPost, "/api/approvals", &alice, createBody)
	rejectID := decodeBody(t, rejectRec)["id"].(string)
	if rec := doRequest(mux, http.MethodPost, "/api/approvals/"+rejectID+"/reject", &admin2, ``); rec.Code != http.StatusOK || decodeBody(t, rec)["status"] != string(StatusRejected) {
		t.Fatalf("reject status = %d body=%s", rec.Code, rec.Body.String())
	}
	cancelRec := doRequest(mux, http.MethodPost, "/api/approvals", &alice, createBody)
	cancelID := decodeBody(t, cancelRec)["id"].(string)
	if rec := doRequest(mux, http.MethodPost, "/api/approvals/"+cancelID+"/cancel", &bob, `{}`); rec.Code != http.StatusForbidden {
		t.Fatalf("other operator cancel status = %d, want 403", rec.Code)
	}
	if rec := doRequest(mux, http.MethodPost, "/api/approvals/"+cancelID+"/cancel", &alice, ``); rec.Code != http.StatusOK || decodeBody(t, rec)["status"] != string(StatusCancelled) {
		t.Fatalf("requester cancel status = %d body=%s", rec.Code, rec.Body.String())
	}
	adminCancelRec := doRequest(mux, http.MethodPost, "/api/approvals", &alice, createBody)
	adminCancelID := decodeBody(t, adminCancelRec)["id"].(string)
	if rec := doRequest(mux, http.MethodPost, "/api/approvals/"+adminCancelID+"/cancel", &admin1, `{"note":"cleanup"}`); rec.Code != http.StatusOK || decodeBody(t, rec)["status"] != string(StatusCancelled) {
		t.Fatalf("admin cancel status = %d body=%s", rec.Code, rec.Body.String())
	}
	// Expiry via decision attempt.
	expiringRec := doRequest(mux, http.MethodPost, "/api/approvals", &alice, createBody)
	expiringID := decodeBody(t, expiringRec)["id"].(string)
	clock.Advance(DefaultTTLSeconds*time.Second + time.Second)
	if rec := doRequest(mux, http.MethodPost, "/api/approvals/"+expiringID+"/approve", &admin2, ``); rec.Code != http.StatusConflict {
		t.Fatalf("expired approve status = %d, want 409", rec.Code)
	}
	if rec := doRequest(mux, http.MethodGet, "/api/approvals/"+expiringID, nil, ""); rec.Code != http.StatusOK || decodeBody(t, rec)["status"] != string(StatusExpired) {
		t.Fatalf("expired GET status = %d body=%s", rec.Code, rec.Body.String())
	}
	// Policy GET/PUT authorization and validation.
	polRec := doRequest(mux, http.MethodGet, "/api/approvals/policy", nil, "")
	if polRec.Code != http.StatusOK || decodeBody(t, polRec)["defaultTTLSeconds"] != float64(DefaultTTLSeconds) {
		t.Fatalf("policy GET status = %d body=%s", polRec.Code, polRec.Body.String())
	}
	validPolicy := `{"requireApprovalForHighRisk":true,"requireSecondApprover":false,"defaultTTLSeconds":120,"allowedApproverRoles":["admin","operator"]}`
	if rec := doRequest(mux, http.MethodPut, "/api/approvals/policy", &alice, validPolicy); rec.Code != http.StatusForbidden {
		t.Fatalf("operator policy PUT status = %d, want 403", rec.Code)
	}
	if rec := doRequest(mux, http.MethodPut, "/api/approvals/policy", &admin1, `{"requireApprovalForHighRisk":true,"requireSecondApprover":false,"defaultTTLSeconds":10,"allowedApproverRoles":["admin"]}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid policy PUT status = %d, want 400", rec.Code)
	}
	if rec := doRequest(mux, http.MethodPut, "/api/approvals/policy", &admin1, `{"requireApprovalForHighRisk":true,"requireSecondApprover":false,"defaultTTLSeconds":120,"allowedApproverRoles":["admin"],"extra":1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field policy PUT status = %d, want 400", rec.Code)
	}
	if rec := doRequest(mux, http.MethodPut, "/api/approvals/policy", &admin1, validPolicy); rec.Code != http.StatusOK {
		t.Fatalf("policy PUT status = %d body=%s", rec.Code, rec.Body.String())
	}
	polRec = doRequest(mux, http.MethodGet, "/api/approvals/policy", nil, "")
	if polRec.Code != http.StatusOK || decodeBody(t, polRec)["defaultTTLSeconds"] != float64(120) {
		t.Fatalf("policy GET after PUT = %d %s", polRec.Code, polRec.Body.String())
	}
	afterPolicy := doRequest(mux, http.MethodPost, "/api/approvals", &alice, createBody)
	afterID := decodeBody(t, afterPolicy)["id"].(string)
	stored, err := s.Get(context.Background(), afterID)
	if err != nil || stored.ExpiresAt.Sub(stored.CreatedAt) != 120*time.Second {
		t.Fatalf("request TTL after policy update = %+v, err = %v", stored, err)
	}
	if rec := doRequest(mux, http.MethodPost, "/api/approvals/"+afterID+"/approve", &alice, ``); rec.Code != http.StatusOK {
		t.Fatalf("operator self approve after policy update status = %d body=%s", rec.Code, rec.Body.String())
	}
	// List filters and count.
	if rec := doRequest(mux, http.MethodGet, "/api/approvals?status=approved&requestedBy=alice&targetHost=host-a&limit=10", nil, ""); rec.Code != http.StatusOK {
		t.Fatalf("filtered list status = %d body=%s", rec.Code, rec.Body.String())
	} else {
		body := decodeBody(t, rec)
		if body["count"] != float64(2) {
			t.Fatalf("filtered list = %+v", body)
		}
	}
	if rec := doRequest(mux, http.MethodGet, "/api/approvals?requestedBy=nobody", nil, ""); rec.Code != http.StatusOK {
		body := decodeBody(t, rec)
		if body["count"] != float64(0) || body["requests"] == nil {
			t.Fatalf("empty list = %+v", body)
		}
	}
}

func TestInternalErrorPaths(t *testing.T) {
	if _, err := scanRequest(errRow{err: sql.ErrNoRows}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("scanRequest ErrNoRows = %v, want ErrNotFound", err)
	}
	if _, err := scanRequest(errRow{err: errors.New("boom")}); err == nil {
		t.Fatal("expected scanRequest error")
	}
	rec := httptest.NewRecorder()
	respond(rec, http.StatusOK, nil, ErrUnauthorized)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("respond ErrUnauthorized status = %d", rec.Code)
	}
	s := openTestStore(t, StoreOptions{})
	ctx := context.Background()
	if _, err := s.db.Exec(`DROP TABLE approval_requests`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, "x"); err == nil {
		t.Fatal("expected Get error when approval_requests is missing")
	}
	if _, err := s.List(ctx, ListFilter{}); err == nil {
		t.Fatal("expected List error when approval_requests is missing")
	}
	if _, err := s.Approve(ctx, "x", "", admin1); err == nil {
		t.Fatal("expected Approve error when approval_requests is missing")
	}
	if _, err := s.db.Exec(`DROP TABLE approval_policy`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetPolicy(ctx); err == nil {
		t.Fatal("expected GetPolicy error when approval_policy is missing")
	}
	if _, err := s.Create(ctx, baseCreateInput(), alice); err == nil {
		t.Fatal("expected Create error when approval_policy is missing")
	}
	if _, err := s.UpdatePolicy(ctx, Policy{DefaultTTLSeconds: 60, AllowedApproverRoles: []string{"admin"}}, admin1); err == nil {
		t.Fatal("expected UpdatePolicy error when approval_policy is missing")
	}
	// Malformed request table: UPDATE succeeds, SELECT fails inside scan/query.
	s2 := openTestStore(t, StoreOptions{})
	if _, err := s2.db.Exec(`DROP TABLE approval_requests; CREATE TABLE approval_requests (id TEXT, status TEXT, expires_at INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s2.Get(ctx, "x"); err == nil {
		t.Fatal("expected Get scan error with malformed table")
	}
	if _, err := s2.List(ctx, ListFilter{}); err == nil {
		t.Fatal("expected List query error with malformed table")
	}
	// Trigger-induced update failure inside the decision transaction.
	s3 := openTestStore(t, StoreOptions{})
	req, err := s3.Create(ctx, baseCreateInput(), alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s3.db.Exec(`CREATE TRIGGER block_update BEFORE UPDATE ON approval_requests BEGIN SELECT RAISE(ABORT, 'blocked'); END;`); err != nil {
		t.Fatal(err)
	}
	if _, err := s3.Approve(ctx, req.ID, "", admin2); err == nil {
		t.Fatal("expected Approve update error from trigger")
	}
}

type errRow struct{ err error }

func (r errRow) Scan(...any) error { return r.err }
