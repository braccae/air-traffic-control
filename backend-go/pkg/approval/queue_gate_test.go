package approval

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/ansqueue"
	"air-traffic-control/backend/pkg/auth"
)

func openGateTestStore(t *testing.T, clock *time.Time) *Store {
	t.Helper()
	store, err := OpenStore(filepath.Join(t.TempDir(), "approvals.sqlite"), StoreOptions{
		Now: func() time.Time { return *clock },
	})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func mustCreateReq(t *testing.T, store *Store, target string, risk RiskLevel, ttlSec int) Request {
	t.Helper()
	req, err := store.Create(context.Background(), CreateInput{
		Kind:       "queue_task",
		Title:      "Restart firewall",
		TargetHost: target,
		Action:     "restart",
		RiskLevel:  risk,
		TTLSeconds: &ttlSec,
	}, auth.Principal{Username: "op1", Role: auth.RoleOperator})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return req
}

func TestQueueGateNilAndDBErrors(t *testing.T) {
	ctx := context.Background()
	var nilGate *QueueGate
	for name, g := range map[string]*QueueGate{"nil gate": nilGate, "nil store": NewQueueGate(nil), "empty store": NewQueueGate(&Store{})} {
		if err := g.CheckTaskApproval(ctx, ansqueue.Task{RiskLevel: "high"}); !errors.Is(err, ansqueue.ErrApprovalRequired) {
			t.Errorf("%s: err=%v, want ErrApprovalRequired", name, err)
		}
	}

	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	store := openGateTestStore(t, &now)
	gate := NewQueueGate(store)
	// Drop approval_requests to trigger a non-ErrNotFound read error in Get.
	if _, err := store.db.Exec(`DROP TABLE approval_requests`); err != nil {
		t.Fatal(err)
	}
	if err := gate.CheckTaskApproval(ctx, ansqueue.Task{RiskLevel: "high", ApprovalID: "apr_123"}); !errors.Is(err, ansqueue.ErrApprovalRequired) || !strings.Contains(err.Error(), "read approval request") {
		t.Fatalf("read error = %v", err)
	}
	// Closed store triggers a policy load error.
	_ = store.Close()
	if err := gate.CheckTaskApproval(ctx, ansqueue.Task{RiskLevel: "low"}); !errors.Is(err, ansqueue.ErrApprovalRequired) || !strings.Contains(err.Error(), "load approval policy") {
		t.Fatalf("closed store err = %v", err)
	}
}

func TestQueueGateRiskPolicyRules(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	store := openGateTestStore(t, &now)
	gate := NewQueueGate(store)

	for _, risk := range []string{"", "low", " LOW ", "medium"} {
		if err := gate.CheckTaskApproval(ctx, ansqueue.Task{RiskLevel: risk}); err != nil {
			t.Errorf("risk=%q unexpected error: %v", risk, err)
		}
	}
	const rawBad = "SUPER_SECRET_INVALID_RISK"
	if err := gate.CheckTaskApproval(ctx, ansqueue.Task{RiskLevel: rawBad}); !errors.Is(err, ansqueue.ErrApprovalRequired) || strings.Contains(err.Error(), rawBad) {
		t.Fatalf("invalid risk err=%v, must fail closed without echoing input", err)
	}
	for _, risk := range []string{"high", "CRITICAL"} {
		if err := gate.CheckTaskApproval(ctx, ansqueue.Task{RiskLevel: risk}); !errors.Is(err, ansqueue.ErrApprovalRequired) {
			t.Errorf("risk=%q without approvalId err=%v", risk, err)
		}
	}
	// Explicitly supplied approvalId on a low-risk task must still be validated.
	if err := gate.CheckTaskApproval(ctx, ansqueue.Task{RiskLevel: "low", ApprovalID: "apr_missing"}); !errors.Is(err, ansqueue.ErrApprovalRequired) {
		t.Fatalf("low-risk with unknown approvalId err=%v", err)
	}
	// Disabling RequireApprovalForHighRisk lets untagged high/critical tasks pass.
	if _, err := store.UpdatePolicy(ctx, Policy{
		RequireApprovalForHighRisk: false,
		RequireSecondApprover:      true,
		DefaultTTLSeconds:          3600,
		AllowedApproverRoles:       []string{"admin"},
	}, auth.Principal{Username: "admin", Role: auth.RoleAdmin}); err != nil {
		t.Fatal(err)
	}
	for _, risk := range []string{"high", "critical"} {
		if err := gate.CheckTaskApproval(ctx, ansqueue.Task{RiskLevel: risk}); err != nil {
			t.Errorf("policy disabled risk=%q err=%v", risk, err)
		}
	}
}

func TestQueueGateRequestStatusesAndExpiry(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	store := openGateTestStore(t, &now)
	gate := NewQueueGate(store)
	admin := auth.Principal{Username: "admin1", Role: auth.RoleAdmin}
	op := auth.Principal{Username: "op1", Role: auth.RoleOperator}

	pending := mustCreateReq(t, store, "node-a", RiskHigh, 300)
	rejected := mustCreateReq(t, store, "node-a", RiskHigh, 300)
	if _, err := store.Reject(ctx, rejected.ID, "nope", admin); err != nil {
		t.Fatal(err)
	}
	cancelled := mustCreateReq(t, store, "node-a", RiskHigh, 300)
	if _, err := store.Cancel(ctx, cancelled.ID, "withdrawn", op); err != nil {
		t.Fatal(err)
	}
	expired := mustCreateReq(t, store, "node-a", RiskHigh, 60)
	approved := mustCreateReq(t, store, "node-a", RiskHigh, 120)
	if _, err := store.Approve(ctx, approved.ID, "ok", admin); err != nil {
		t.Fatal(err)
	}
	if err := gate.CheckTaskApproval(ctx, ansqueue.Task{RiskLevel: "high", ApprovalID: pending.ID, TargetNodeID: "node-a"}); !errors.Is(err, ansqueue.ErrApprovalRequired) || !strings.Contains(err.Error(), "pending") {
		t.Fatalf("pending err=%v", err)
	}
	if err := gate.CheckTaskApproval(ctx, ansqueue.Task{RiskLevel: "high", ApprovalID: rejected.ID, TargetNodeID: "node-a"}); !errors.Is(err, ansqueue.ErrApprovalRequired) || !strings.Contains(err.Error(), "rejected") {
		t.Fatalf("rejected err=%v", err)
	}
	if err := gate.CheckTaskApproval(ctx, ansqueue.Task{RiskLevel: "high", ApprovalID: cancelled.ID, TargetNodeID: "node-a"}); !errors.Is(err, ansqueue.ErrApprovalRequired) || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("cancelled err=%v", err)
	}
	if err := gate.CheckTaskApproval(ctx, ansqueue.Task{RiskLevel: "high", ApprovalID: "apr_nonexistent", TargetNodeID: "node-a"}); !errors.Is(err, ansqueue.ErrApprovalRequired) || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing err=%v", err)
	}
	if err := gate.CheckTaskApproval(ctx, ansqueue.Task{RiskLevel: "high", ApprovalID: approved.ID, TargetNodeID: "node-a"}); err != nil {
		t.Fatalf("valid approved err=%v", err)
	}
	now = now.Add(60 * time.Second)
	if err := gate.CheckTaskApproval(ctx, ansqueue.Task{RiskLevel: "high", ApprovalID: expired.ID, TargetNodeID: "node-a"}); !errors.Is(err, ansqueue.ErrApprovalRequired) || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expired err=%v", err)
	}
	now = now.Add(60 * time.Second)
	if err := gate.CheckTaskApproval(ctx, ansqueue.Task{RiskLevel: "high", ApprovalID: approved.ID, TargetNodeID: "node-a"}); !errors.Is(err, ansqueue.ErrApprovalRequired) || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("approved past expiry err=%v", err)
	}
}

func TestQueueGateTargetHostBinding(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	store := openGateTestStore(t, &now)
	gate := NewQueueGate(store)
	admin := auth.Principal{Username: "admin1", Role: auth.RoleAdmin}

	bound := mustCreateReq(t, store, "Web-01", RiskCritical, 300)
	if _, err := store.Approve(ctx, bound.ID, "ok", admin); err != nil {
		t.Fatal(err)
	}
	unbound := mustCreateReq(t, store, "", RiskHigh, 300)
	if _, err := store.Approve(ctx, unbound.ID, "ok", admin); err != nil {
		t.Fatal(err)
	}
	for name, task := range map[string]ansqueue.Task{
		"node id":    {RiskLevel: "critical", ApprovalID: bound.ID, TargetNodeID: "web-01"},
		"node name":  {RiskLevel: "critical", ApprovalID: bound.ID, TargetNodeName: "WEB-01"},
		"host route": {RiskLevel: "critical", ApprovalID: bound.ID, TargetHostRoute: "web-01"},
		"any host":   {RiskLevel: "high", ApprovalID: unbound.ID, TargetNodeID: "other"},
	} {
		if err := gate.CheckTaskApproval(ctx, task); err != nil {
			t.Errorf("%s: unexpected err=%v", name, err)
		}
	}
	if err := gate.CheckTaskApproval(ctx, ansqueue.Task{
		RiskLevel:       "critical",
		ApprovalID:      bound.ID,
		TargetNodeID:    "db-01",
		TargetNodeName:  "db-01",
		TargetHostRoute: "100.64.0.9",
	}); !errors.Is(err, ansqueue.ErrApprovalRequired) || !strings.Contains(err.Error(), "target host mismatch") {
		t.Fatalf("mismatch err=%v", err)
	}
}
