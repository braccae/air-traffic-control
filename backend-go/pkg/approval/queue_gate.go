package approval

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/ansqueue"
)

// QueueGate adapts *Store to ansqueue.ApprovalChecker.
type QueueGate struct {
	store *Store
}

var _ ansqueue.ApprovalChecker = (*QueueGate)(nil)

// NewQueueGate returns a QueueGate backed by store. A nil store fails closed.
func NewQueueGate(store *Store) *QueueGate {
	return &QueueGate{store: store}
}

// CheckTaskApproval verifies whether task is cleared to execute against the
// current approval policy and stored requests. Untrusted input values are never
// echoed in returned errors.
func (g *QueueGate) CheckTaskApproval(ctx context.Context, task ansqueue.Task) error {
	if g == nil || g.store == nil || g.store.db == nil {
		return fmt.Errorf("%w: approval store unavailable", ansqueue.ErrApprovalRequired)
	}
	pol, err := g.store.GetPolicy(ctx)
	if err != nil {
		return fmt.Errorf("%w: failed to load approval policy", ansqueue.ErrApprovalRequired)
	}

	risk := RiskLevel(strings.ToLower(strings.TrimSpace(task.RiskLevel)))
	approvalID := strings.TrimSpace(task.ApprovalID)
	switch risk {
	case "", RiskLow, RiskMedium, RiskHigh, RiskCritical:
	default:
		return fmt.Errorf("%w: invalid task risk level", ansqueue.ErrApprovalRequired)
	}
	if !pol.RequiresApproval(risk) && approvalID == "" {
		return nil
	}
	if approvalID == "" {
		return fmt.Errorf("%w: high-risk task requires an approved request", ansqueue.ErrApprovalRequired)
	}

	req, err := g.store.Get(ctx, approvalID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return fmt.Errorf("%w: approval request not found", ansqueue.ErrApprovalRequired)
		}
		return fmt.Errorf("%w: failed to read approval request", ansqueue.ErrApprovalRequired)
	}
	if req.Status != StatusApproved {
		return fmt.Errorf("%w: approval request is %s", ansqueue.ErrApprovalRequired, req.Status)
	}
	nowFn := g.store.now
	if nowFn == nil {
		nowFn = time.Now
	}
	if !nowFn().UTC().Before(req.ExpiresAt) {
		return fmt.Errorf("%w: approval request expired", ansqueue.ErrApprovalRequired)
	}
	if target := strings.TrimSpace(req.TargetHost); target != "" && !matchesTaskTarget(target, task) {
		return fmt.Errorf("%w: approval target host mismatch", ansqueue.ErrApprovalRequired)
	}
	return nil
}

func matchesTaskTarget(target string, task ansqueue.Task) bool {
	for _, candidate := range []string{task.TargetNodeID, task.TargetNodeName, task.TargetHostRoute} {
		if c := strings.TrimSpace(candidate); c != "" && strings.EqualFold(target, c) {
			return true
		}
	}
	return false
}
