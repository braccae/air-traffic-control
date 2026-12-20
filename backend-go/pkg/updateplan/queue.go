package updateplan

import (
	"errors"
	"fmt"
	"time"

	"air-traffic-control/backend/pkg/ansqueue"
)

const (
	// QueueConfirmPhrase is the exact confirmation an operator must send to
	// approve a plan. Matching is exact: no trimming and no case folding.
	QueueConfirmPhrase = "queue os updates"
	// QueueCategory marks staged OS update tasks so they can be told apart
	// from unrelated mutations in the shared Ansible queue.
	QueueCategory = "os-update"
	// DefaultMaxHosts caps how many hosts one approval may stage.
	DefaultMaxHosts = 10
)

// Approval errors. Every one is returned wrapped with %w (and, for host
// specific failures, the offending host name), so callers use errors.Is.
var (
	// ErrApprovalRequired means the confirmation phrase was missing or wrong.
	ErrApprovalRequired = errors.New("updateplan: approval required")
	// ErrNoHosts means the request selected no host.
	ErrNoHosts = errors.New("updateplan: no hosts selected")
	// ErrTooManyHosts means the request exceeded QueueOptions.MaxHosts.
	ErrTooManyHosts = errors.New("updateplan: too many hosts")
	// ErrUnknownHost means a selected name is not a HostPlan.Hostname.
	ErrUnknownHost = errors.New("updateplan: unknown host")
	// ErrBlockedHost means a selected host has plan blockers.
	ErrBlockedHost = errors.New("updateplan: blocked host")
	// ErrUnsafeHostname means a selected hostname is not a safe inventory
	// name. It is refused, never sanitized into something else.
	ErrUnsafeHostname = errors.New("updateplan: unsafe hostname")
)

// QueueOptions tunes approval and task compilation.
type QueueOptions struct {
	// DrainEnabled mirrors the plan's drain setting. When false, a drain step
	// present in the plan is not queued: draining is only a manual reminder,
	// never an automatic workload stop.
	DrainEnabled bool
	// MaxHosts caps how many distinct hosts one request may approve. Zero or
	// negative uses DefaultMaxHosts.
	MaxHosts int
	// Now is the injectable clock carried for symmetry with Options. Task
	// compilation is clock-free: CreatedAt is assigned by the queue store.
	Now func() time.Time
}

// DefaultQueueOptions returns QueueOptions with draining enabled, the host cap
// at DefaultMaxHosts and the system clock.
func DefaultQueueOptions() QueueOptions {
	return QueueOptions{DrainEnabled: true, MaxHosts: DefaultMaxHosts, Now: time.Now}
}

// QueueRequest is the approval body: the exact confirmation phrase and the
// explicit host list. There is deliberately no "all hosts" form.
type QueueRequest struct {
	Confirm string   `json:"confirm"`
	Hosts   []string `json:"hosts"`
}

// QueueResult is the compiled, not yet persisted queue work: one task per
// approved host, in plan order, with the matching host names.
type QueueResult struct {
	Tasks []ansqueue.Task `json:"tasks"`
	Hosts []string        `json:"hosts"`
}

// BuildQueueTasks validates an approval request against a plan and compiles
// one staged Ansible queue task per approved host. It is pure: it enqueues
// nothing, executes nothing and mutates no state. Validation is fail-closed:
// every host is checked before any task is returned, and one bad host refuses
// the whole request.
func BuildQueueTasks(plan Plan, req QueueRequest, opts QueueOptions) (QueueResult, error) {
	if req.Confirm != QueueConfirmPhrase {
		return QueueResult{}, fmt.Errorf("%w: confirm must be exactly %q", ErrApprovalRequired, QueueConfirmPhrase)
	}

	maxHosts := opts.MaxHosts
	if maxHosts <= 0 {
		maxHosts = DefaultMaxHosts
	}
	requested := uniqueHosts(req.Hosts)
	if len(requested) == 0 {
		return QueueResult{}, fmt.Errorf("%w: select at least one host", ErrNoHosts)
	}
	if len(requested) > maxHosts {
		return QueueResult{}, fmt.Errorf("%w: %d requested, limit is %d", ErrTooManyHosts, len(requested), maxHosts)
	}

	// Validate every requested name before compiling anything. A name matches
	// HostPlan.Hostname exactly; a plan with two hosts sharing a name must pass
	// for both, so a blocked or unsafe twin cannot slip through.
	for _, name := range requested {
		matches := 0
		for _, host := range plan.Hosts {
			if host.Hostname != name {
				continue
			}
			matches++
			if len(host.Blockers) > 0 {
				return QueueResult{}, fmt.Errorf("%w: host %q has blockers", ErrBlockedHost, name)
			}
			if !safeHostPattern.MatchString(host.Hostname) {
				return QueueResult{}, fmt.Errorf("%w: host %q", ErrUnsafeHostname, name)
			}
		}
		if matches == 0 {
			return QueueResult{}, fmt.Errorf("%w: host %q is not in the plan", ErrUnknownHost, name)
		}
	}

	selected := make(map[string]bool, len(requested))
	for _, name := range requested {
		selected[name] = true
	}

	result := QueueResult{
		Tasks: make([]ansqueue.Task, 0, len(requested)),
		Hosts: make([]string, 0, len(requested)),
	}
	// Plan order, never request or map order, so the queue is deterministic.
	for _, host := range plan.Hosts {
		if !selected[host.Hostname] {
			continue
		}
		result.Tasks = append(result.Tasks, buildQueueTask(host, opts))
		result.Hosts = append(result.Hosts, host.Hostname)
	}
	return result, nil
}

// uniqueHosts collapses duplicates while preserving first-seen order.
func uniqueHosts(hosts []string) []string {
	seen := make(map[string]bool, len(hosts))
	out := make([]string, 0, len(hosts))
	for _, host := range hosts {
		if seen[host] {
			continue
		}
		seen[host] = true
		out = append(out, host)
	}
	return out
}

// queueSteps maps an approved host's ordered plan steps to queue steps with
// the same table the playbook uses.
func queueSteps(host HostPlan, opts QueueOptions) []ansqueue.Step {
	manager := normalizeManager(host.Manager)
	steps := make([]ansqueue.Step, 0, len(host.Steps))
	for _, step := range host.Steps {
		switch step.Kind {
		case StepDrain:
			if !opts.DrainEnabled {
				continue
			}
			steps = append(steps, drainSteps(step)...)
		case StepUpdate:
			steps = append(steps, updateSteps(manager, step)...)
		case StepReboot:
			steps = append(steps, rebootSteps(step)...)
		case StepVerify:
			steps = append(steps, verifySteps(manager, host.Hostname, step)...)
		}
	}
	return steps
}

// buildQueueTask compiles one approved host into a staged queue task. The ID
// stays empty: the store assigns it on Enqueue.
func buildQueueTask(host HostPlan, opts QueueOptions) ansqueue.Task {
	steps := queueSteps(host, opts)
	return ansqueue.Task{
		Title:           "OS update: " + host.Hostname,
		Category:        QueueCategory,
		TargetNodeID:    host.HostID,
		TargetNodeName:  host.Hostname,
		TargetHostRoute: host.Hostname,
		PrimaryModule:   primaryModule(steps),
		Steps:           steps,
		Status:          ansqueue.StatusStaged,
		Become:          ansqueue.BoolPtr(needsBecome(host)),
	}
}

// primaryModule returns the first step's module, or "" for no steps.
func primaryModule(steps []ansqueue.Step) string {
	if len(steps) == 0 {
		return ""
	}
	return steps[0].Module
}
