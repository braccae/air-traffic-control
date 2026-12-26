package gitops

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"air-traffic-control/backend/pkg/ansqueue"
	"air-traffic-control/backend/pkg/plugin"
)

const (
	stagerCategory    = "gitops"
	revisionPrefixLen = 12
)

var (
	errStagerUnavailable    = errors.New("gitops queue stager unavailable")
	errStageContextRequired = errors.New("gitops stage context is required")
	errInvalidStageRequest  = errors.New("invalid gitops stage request")
	errInvalidStageStep     = errors.New("invalid gitops stage step")
)

// ansqueueStager is the concrete staging-only QueueStager. It only enqueues a
// StatusStaged ansqueue.Task; it never invokes ExecuteNextTask or any runner.
type ansqueueStager struct{ store *ansqueue.Store }

// NewAnsQueueStager returns a QueueStager that stages validated declarative
// reconciliation steps into the shared Ansible mutation queue as StatusStaged
// tasks without executing them.
func NewAnsQueueStager(store *ansqueue.Store) QueueStager {
	return &ansqueueStager{store: store}
}

// Stage converts declarative plugin.TaskStep actions into ansqueue.Step entries
// and persists a StatusStaged task through ansqueue.Store.Enqueue. Validation
// errors never echo request parameters, hostnames, or YAML.
func (s *ansqueueStager) Stage(ctx context.Context, req StageRequest) (string, error) {
	if s == nil || s.store == nil {
		return "", errStagerUnavailable
	}
	if ctx == nil {
		return "", errStageContextRequired
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	hostID := strings.TrimSpace(req.HostID)
	hostname := strings.TrimSpace(req.Hostname)
	if hostID == "" || hostname == "" || len(req.Steps) == 0 || hasCtrl(hostID) || hasCtrl(hostname) {
		return "", errInvalidStageRequest
	}
	steps := make([]ansqueue.Step, 0, len(req.Steps))
	for _, ts := range req.Steps {
		step, err := toAnsQueueStep(ts)
		if err != nil {
			return "", err
		}
		steps = append(steps, step)
	}
	revID := strings.TrimSpace(req.RevisionID)
	if hasCtrl(revID) {
		return "", errInvalidStageRequest
	}
	title := "GitOps reconcile: " + hostname
	if revID != "" {
		if len(revID) > revisionPrefixLen {
			revID = revID[:revisionPrefixLen]
		}
		title = fmt.Sprintf("GitOps reconcile: %s (revision %s)", hostname, revID)
	}
	stored, err := s.store.Enqueue(ansqueue.Task{
		Title:           title,
		TargetNodeID:    hostID,
		TargetNodeName:  hostname,
		TargetHostRoute: hostname,
		Category:        stagerCategory,
		PrimaryModule:   steps[0].Module,
		Steps:           steps,
		Become:          ansqueue.BoolPtr(true),
		Status:          ansqueue.StatusStaged,
	})
	if err != nil {
		return "", fmt.Errorf("stage gitops task: %w", err)
	}
	return stored.ID, nil
}

func toAnsQueueStep(ts plugin.TaskStep) (ansqueue.Step, error) {
	mod := strings.TrimSpace(ts.Module)
	if mod == "" || hasCtrl(mod) || isForbiddenModule(mod) {
		return ansqueue.Step{}, errInvalidStageStep
	}
	params := make(map[string]any, len(ts.Params))
	for k, v := range ts.Params {
		params[k] = v
	}
	var become *bool
	if ts.Become != nil {
		become = ansqueue.BoolPtr(*ts.Become)
	}
	return ansqueue.Step{
		Name:         ts.Name,
		Module:       mod,
		Parameters:   params,
		IgnoreErrors: ts.IgnoreErrors,
		DelegateTo:   ts.DelegateTo,
		NoLog:        ts.NoLog,
		Become:       become,
		BecomeUser:   ts.BecomeUser,
		BecomeMethod: ts.BecomeMethod,
	}, nil
}

func isForbiddenModule(module string) bool {
	switch strings.ToLower(module) {
	case "shell", "command", "raw",
		"ansible.builtin.shell", "ansible.builtin.command", "ansible.builtin.raw":
		return true
	default:
		return false
	}
}
