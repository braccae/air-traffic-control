package gitops

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/drift"
	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/plugin"
)

const ModeDryRun, ModeStaged = "dry_run", "staged"

var ErrStagerUnavailable = errors.New("queue stager unavailable")

// CacheReader is the read-only host cache contract satisfied by *hostcache.Store.
type CacheReader interface {
	GetAllHosts() ([]hostcache.NodeRecord, error)
	GetHostSection(hostID, section string) (hostcache.SectionEntry, bool, error)
}

// StageRequest is a staging-only request to add declarative steps to the queue.
type StageRequest struct {
	HostID     string            `json:"hostId"`
	Hostname   string            `json:"hostname"`
	RevisionID string            `json:"revisionID,omitempty"`
	Steps      []plugin.TaskStep `json:"steps"`
}

// QueueStager stages generated declarative Ansible steps. It must never execute them.
type QueueStager interface {
	Stage(ctx context.Context, req StageRequest) (taskID string, err error)
}

// StagerFunc adapts a function to QueueStager.
type StagerFunc func(ctx context.Context, req StageRequest) (string, error)

func (f StagerFunc) Stage(ctx context.Context, req StageRequest) (string, error) { return f(ctx, req) }

// HostPlan is the deterministic per-host drift report and staged action set.
type HostPlan struct {
	drift.HostDrift
	Actions      []plugin.TaskStep `json:"actions"`
	StagedTaskID string            `json:"stagedTaskId,omitempty"`
}

// PlanSummary aggregates plan counts.
type PlanSummary struct {
	drift.Summary
	Actions int `json:"actions"`
}

// Plan is the dry-run or apply-ready reconciliation plan.
type Plan struct {
	GeneratedAt string      `json:"generatedAt"`
	RevisionID  string      `json:"revisionID,omitempty"`
	SHA256      string      `json:"sha256"`
	Apply       bool        `json:"apply"`
	ReadOnly    bool        `json:"readOnly"`
	Summary     PlanSummary `json:"summary"`
	Hosts       []HostPlan  `json:"hosts"`
	Warnings    []string    `json:"warnings"`
}

// Result is the outcome of a reconcile call.
type Result struct {
	Plan          Plan     `json:"plan"`
	Mode          string   `json:"mode"`
	StagedTasks   int      `json:"stagedTasks"`
	StagedTaskIDs []string `json:"stagedTaskIds"`
}

// Reconciler compares manifests to the cache and optionally stages actions.
type Reconciler struct {
	Cache  CacheReader
	Stager QueueStager
	Now    func() time.Time
}

// NewReconciler constructs a reconciler.
func NewReconciler(cache CacheReader, stager QueueStager, now func() time.Time) *Reconciler {
	return &Reconciler{Cache: cache, Stager: stager, Now: now}
}

type pinnedCache struct {
	hosts []hostcache.NodeRecord
	CacheReader
}

func (p pinnedCache) GetAllHosts() ([]hostcache.NodeRecord, error) { return p.hosts, nil }

// BuildPlan computes a deterministic read-only plan from cached host sections.
func BuildPlan(ctx context.Context, cache CacheReader, m Manifest, now func() time.Time) (Plan, error) {
	if now == nil {
		now = time.Now
	}
	plan := Plan{GeneratedAt: now().UTC().Format(time.RFC3339), SHA256: m.SHA256, ReadOnly: true, Hosts: []HostPlan{}, Warnings: []string{}}
	if err := ctx.Err(); err != nil {
		return plan, err
	}
	if cache == nil {
		return Plan{}, errors.New("host cache store is required")
	}
	if m.Defaults.RuleCount() == 0 && len(m.Groups) == 0 && len(m.Hosts) == 0 {
		return plan, nil
	}
	hosts, err := cache.GetAllHosts()
	if err != nil {
		return Plan{}, fmt.Errorf("read hosts: %w", err)
	}
	rep, err := drift.Evaluate(ctx, pinnedCache{hosts: hosts, CacheReader: cache}, m.driftBaseline(), now)
	if err != nil {
		if errors.Is(err, drift.ErrInvalidBaseline) {
			return Plan{}, bad(strings.TrimPrefix(err.Error(), drift.ErrInvalidBaseline.Error()+": "))
		}
		return Plan{}, err
	}
	byID := map[string]drift.HostDrift{}
	for _, hd := range rep.Hosts {
		byID[hd.HostID] = hd
	}
	for _, h := range hosts {
		if err := ctx.Err(); err != nil {
			return Plan{}, err
		}
		rules, err := m.ResolveHost(h)
		if err != nil {
			return Plan{}, err
		}
		if rules.RuleCount() == 0 {
			continue
		}
		hp := HostPlan{HostDrift: drift.HostDrift{HostID: h.ID, Hostname: firstStr(h.Name, h.ShortName, h.ID), Group: strings.TrimSpace(h.Group), Items: []drift.DriftItem{}, Warnings: []string{}}, Actions: []plugin.TaskStep{}}
		if hd, ok := byID[h.ID]; ok {
			hp.HostDrift = hd
		}
		for _, c := range rules.CronSchedules {
			hp.Items = append(hp.Items, drift.DriftItem{Kind: "cron", Name: c.Name, Desired: c.Schedule + " " + c.Command, Actual: StatusUnknown, Status: StatusDeclared, Detail: "no cron cache available"})
		}
		sort.Slice(hp.Items, func(i, j int) bool {
			if hp.Items[i].Kind != hp.Items[j].Kind {
				return hp.Items[i].Kind < hp.Items[j].Kind
			}
			return hp.Items[i].Name < hp.Items[j].Name
		})
		hp.DriftedCount, hp.MatchedCount, hp.UnknownCount = 0, 0, 0
		for _, it := range hp.Items {
			switch it.Status {
			case StatusDrifted:
				hp.DriftedCount++
			case StatusMatched:
				hp.MatchedCount++
			default:
				hp.UnknownCount++
			}
		}
		hp.Status = StatusInSync
		if hp.DriftedCount > 0 {
			hp.Status = StatusDrifted
		} else if hp.UnknownCount > 0 {
			hp.Status = StatusUnknown
		}
		buildActions(&hp, rules)
		plan.Hosts = append(plan.Hosts, hp)
	}
	sort.Slice(plan.Hosts, func(i, j int) bool {
		if plan.Hosts[i].Hostname != plan.Hosts[j].Hostname {
			return plan.Hosts[i].Hostname < plan.Hosts[j].Hostname
		}
		return plan.Hosts[i].HostID < plan.Hosts[j].HostID
	})
	for _, hp := range plan.Hosts {
		plan.Summary.Hosts++
		plan.Summary.MatchedItems += hp.MatchedCount
		plan.Summary.DriftedItems += hp.DriftedCount
		plan.Summary.UnknownItems += hp.UnknownCount
		plan.Summary.Actions += len(hp.Actions)
		switch hp.Status {
		case StatusDrifted:
			plan.Summary.Drifted++
		case StatusUnknown:
			plan.Summary.Unknown++
		default:
			plan.Summary.InSync++
		}
	}
	plan.Warnings = rep.Warnings
	if plan.Warnings == nil {
		plan.Warnings = []string{}
	}
	return plan, nil
}

func buildActions(hp *HostPlan, rs RuleSet) {
	mounts := map[string]drift.MountRule{}
	for _, m := range rs.Mounts {
		mounts[m.Target] = m
	}
	for _, it := range hp.Items {
		if it.Status != StatusDrifted {
			continue
		}
		switch it.Kind {
		case "package":
			hp.Actions = append(hp.Actions, plugin.TaskStep{Name: "ensure package " + it.Name, Module: "ansible.builtin.package", Params: map[string]any{"name": it.Name, "state": rs.Packages[it.Name]}})
		case "service":
			sr, params := rs.Services[it.Name], map[string]any{"name": it.Name}
			if sr.State != "" {
				params["state"] = map[string]string{"active": "started", "inactive": "stopped"}[sr.State]
			}
			if sr.Enabled != nil {
				params["enabled"] = *sr.Enabled
			}
			hp.Actions = append(hp.Actions, plugin.TaskStep{Name: "ensure service " + it.Name, Module: "ansible.builtin.service", Params: params})
		case "mount":
			params := map[string]any{"path": it.Name, "state": "mounted"}
			if m, ok := mounts[it.Name]; ok && m.FSType != "" {
				params["fstype"] = m.FSType
			}
			hp.Actions = append(hp.Actions, plugin.TaskStep{Name: "ensure mount " + it.Name, Module: "ansible.posix.mount", Params: params})
		case "sysctl":
			value := rs.Sysctls[it.Name]
			if value == "" {
				value = it.Desired
			}
			hp.Actions = append(hp.Actions, plugin.TaskStep{Name: "ensure sysctl " + it.Name, Module: "ansible.posix.sysctl", Params: map[string]any{"name": it.Name, "value": value, "state": "present", "reload": true}})
		}
	}
	sort.SliceStable(hp.Actions, func(i, j int) bool {
		if hp.Actions[i].Module != hp.Actions[j].Module {
			return hp.Actions[i].Module < hp.Actions[j].Module
		}
		return hp.Actions[i].Name < hp.Actions[j].Name
	})
}

// Plan computes a read-only plan for a manifest.
func (r *Reconciler) Plan(ctx context.Context, m Manifest) (Plan, error) {
	if r == nil {
		return Plan{}, errors.New("reconciler is required")
	}
	return BuildPlan(ctx, r.Cache, m, r.Now)
}

// Reconcile plans and, when apply is true, stages generated tasks via the stager.
func (r *Reconciler) Reconcile(ctx context.Context, m Manifest, revisionID string, apply bool) (Result, error) {
	plan, err := r.Plan(ctx, m)
	if err != nil {
		return Result{}, err
	}
	plan.RevisionID, plan.Apply, plan.ReadOnly = revisionID, apply, !apply
	res := Result{Plan: plan, Mode: ModeDryRun, StagedTaskIDs: []string{}}
	if !apply {
		return res, nil
	}
	if r.Stager == nil {
		return Result{}, ErrStagerUnavailable
	}
	res.Mode = ModeStaged
	for i := range res.Plan.Hosts {
		hp := &res.Plan.Hosts[i]
		if len(hp.Actions) == 0 {
			continue
		}
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		id, err := r.Stager.Stage(ctx, StageRequest{HostID: hp.HostID, Hostname: hp.Hostname, RevisionID: revisionID, Steps: hp.Actions})
		if err != nil {
			return Result{}, fmt.Errorf("stage host changes: %w", err)
		}
		hp.StagedTaskID = id
		res.StagedTaskIDs = append(res.StagedTaskIDs, id)
		res.StagedTasks++
	}
	return res, nil
}

func firstStr(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
