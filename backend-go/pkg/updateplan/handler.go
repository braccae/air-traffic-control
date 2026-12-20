package updateplan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/ansqueue"
	"air-traffic-control/backend/pkg/hostcache"
)

const (
	// DefaultTimeout bounds one plan request's host-cache reads.
	DefaultTimeout = 10 * time.Second

	// packageSection is the section the package check writes today; the
	// singular legacySection is kept as a fallback for older caches.
	packageSection = "packages"
	legacySection  = "package"
)

// QueueAppender is the narrow slice of the Ansible queue store the approval
// endpoints need: stage one task and read the current queue. *ansqueue.Store
// satisfies it as-is.
type QueueAppender interface {
	Enqueue(ansqueue.Task) (ansqueue.Task, error)
	Snapshot() ansqueue.QueueState
}

// Handler serves the update plan, playbook and approval endpoints.
type Handler struct {
	store   *hostcache.Store
	queue   QueueAppender
	timeout time.Duration
	now     func() time.Time
}

// HandlerOptions wires a Handler.
type HandlerOptions struct {
	// Store is the shared hosts-cache.sqlite store (required).
	Store *hostcache.Store
	// Queue stages approved OS update tasks. nil disables the queue endpoints
	// (they answer 503); the read-only plan and playbook keep working.
	Queue QueueAppender
	// Timeout bounds the whole plan read. Zero uses DefaultTimeout.
	Timeout time.Duration
	// Now is the injectable clock used for Plan.GeneratedAt. nil uses time.Now.
	Now func() time.Time
}

// NewHandler validates dependencies and builds the handler.
func NewHandler(opts HandlerOptions) (*Handler, error) {
	if opts.Store == nil {
		return nil, fmt.Errorf("updateplan: host cache store is required")
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &Handler{store: opts.Store, queue: opts.Queue, timeout: timeout, now: now}, nil
}

// Register mounts the plan, playbook and approval routes on mux. The daemon's
// auth middleware wraps every /api route, so these inherit the same protection
// as the other APIs.
func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("/api/updates/plan", h.HandlePlan)
	mux.HandleFunc("/api/updates/playbook", h.HandlePlaybook)
	mux.HandleFunc("/api/updates/queue", h.HandleQueue)
}

// HandlePlan answers GET /api/updates/plan with a Plan built from the cached
// per-host package and container data. A missing or malformed package section
// becomes a per-host blocker, never a 500 for the whole plan; only an
// unreadable host inventory (or a timed-out read) fails the request.
func (h *Handler) HandlePlan(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{
			"success": false,
			"error":   "method not allowed",
		})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), h.timeout)
	defer cancel()

	states, err := h.collectStates(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"success": false,
			"error":   fmt.Sprintf("read host inventory: %v", err),
		})
		return
	}

	opts := planOptions(r)
	opts.Now = h.now

	writeJSON(w, http.StatusOK, BuildPlan(states, opts))
}

// HandlePlaybook answers GET /api/updates/playbook with the same plan compiled
// to a reviewable Ansible playbook. It executes nothing: the response is YAML
// text an operator reviews before running.
func (h *Handler) HandlePlaybook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{
			"success": false,
			"error":   "method not allowed",
		})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), h.timeout)
	defer cancel()

	states, err := h.collectStates(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"success": false,
			"error":   fmt.Sprintf("read host inventory: %v", err),
		})
		return
	}

	opts := planOptions(r)
	opts.Now = h.now

	document, err := BuildPlaybook(BuildPlan(states, opts), PlaybookOptions{})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"success": false,
			"error":   fmt.Sprintf("render playbook: %v", err),
		})
		return
	}

	w.Header().Set("Content-Type", "application/x-yaml; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="atc-os-updates.yaml"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(document)
}

const (
	// maxQueueBodyBytes caps the approval JSON body (64 KiB).
	maxQueueBodyBytes = 64 << 10
	// queueAllow is the Allow header for the approval endpoint.
	queueAllow = "GET, POST"
)

// queueTaskView is the trimmed task shape the GET endpoint returns. Only these
// fields leave the daemon; steps and connection data stay in the queue.
type queueTaskView struct {
	ID             string          `json:"id"`
	Title          string          `json:"title"`
	TargetNodeName string          `json:"targetNodeName"`
	Status         ansqueue.Status `json:"status"`
	CreatedAt      int64           `json:"createdAt"`
	ExecutedAt     int64           `json:"executedAt"`
	Error          string          `json:"error"`
}

// HandleQueue serves the approval endpoints:
//
//	POST /api/updates/queue stages one Ansible queue task per approved host.
//	GET  /api/updates/queue lists the staged/running OS update tasks.
//
// It never executes a task: running the queue stays the explicit
// /api/queue/execute action.
func (h *Handler) HandleQueue(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		h.handleQueuePost(w, r)
	case http.MethodGet:
		h.handleQueueGet(w)
	default:
		w.Header().Set("Allow", queueAllow)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{
			"success": false,
			"error":   "method not allowed",
		})
	}
}

// handleQueuePost validates an approval request against the current plan and
// stages the compiled tasks in order. A store failure mid-way reports what was
// already queued instead of pretending the request rolled back.
func (h *Handler) handleQueuePost(w http.ResponseWriter, r *http.Request) {
	if h.queue == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"success": false,
			"error":   "ansible queue unavailable",
		})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxQueueBodyBytes)
	var req QueueRequest
	decoder := json.NewDecoder(r.Body)
	if err := decoder.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"success": false,
			"error":   "invalid request body",
		})
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"success": false,
			"error":   "invalid request body: expected one JSON object",
		})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), h.timeout)
	defer cancel()

	states, err := h.collectStates(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"success": false,
			"error":   fmt.Sprintf("read host inventory: %v", err),
		})
		return
	}

	opts := planOptions(r)
	opts.Now = h.now
	queueOpts := DefaultQueueOptions()
	queueOpts.DrainEnabled = opts.DrainEnabled
	queueOpts.Now = h.now

	result, err := BuildQueueTasks(BuildPlan(states, opts), req, queueOpts)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"success": false,
			"error":   queueErrorMessage(err),
		})
		return
	}

	queued := make([]string, 0, len(result.Tasks))
	for i, task := range result.Tasks {
		stored, enqueueErr := h.queue.Enqueue(task)
		if enqueueErr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{
				"success": false,
				"error":   fmt.Sprintf("enqueue OS update task: %v", enqueueErr),
				"queued":  queued,
				"hosts":   result.Hosts[:i],
			})
			return
		}
		queued = append(queued, stored.ID)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"queued":  queued,
		"hosts":   result.Hosts,
	})
}

// handleQueueGet returns the OS update tasks in the queue, trimmed to the
// fields the approval view needs.
func (h *Handler) handleQueueGet(w http.ResponseWriter) {
	if h.queue == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"success": false,
			"error":   "ansible queue unavailable",
		})
		return
	}

	state := h.queue.Snapshot()
	tasks := make([]queueTaskView, 0, len(state.Tasks))
	for _, task := range state.Tasks {
		if task.Category != QueueCategory {
			continue
		}
		tasks = append(tasks, queueTaskView{
			ID:             task.ID,
			Title:          task.Title,
			TargetNodeName: task.TargetNodeName,
			Status:         task.Status,
			CreatedAt:      task.CreatedAt,
			ExecutedAt:     task.ExecutedAt,
			Error:          task.Error,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"success":   true,
		"tasks":     tasks,
		"isRunning": state.IsRunning,
	})
}

// queueErrorMessage maps an approval sentinel to a stable operator message. It
// never echoes request host names back: they are untrusted input.
func queueErrorMessage(err error) string {
	switch {
	case errors.Is(err, ErrApprovalRequired):
		return fmt.Sprintf("approval required: confirm must be exactly %q", QueueConfirmPhrase)
	case errors.Is(err, ErrNoHosts):
		return "no hosts selected"
	case errors.Is(err, ErrTooManyHosts):
		return fmt.Sprintf("too many hosts selected (limit %d)", DefaultMaxHosts)
	case errors.Is(err, ErrUnknownHost):
		return "a selected host is not in the plan"
	case errors.Is(err, ErrBlockedHost):
		return "a selected host is blocked"
	case errors.Is(err, ErrUnsafeHostname):
		return "a selected host has an unsafe inventory name"
	default:
		return "invalid queue request"
	}
}

// planOptions parses the query parameters shared by the plan and playbook
// endpoints. An unparsable drain value is ignored, keeping the default (on).
func planOptions(r *http.Request) Options {
	opts := DefaultOptions()
	if raw := strings.TrimSpace(r.URL.Query().Get("drain")); raw != "" {
		if enabled, parseErr := strconv.ParseBool(raw); parseErr == nil {
			opts.DrainEnabled = enabled
		}
	}
	return opts
}

// collectStates reads every host's cached state under the request deadline.
// The hostcache read API does not accept a context, so the deadline is checked
// before every read instead of being passed down.
func (h *Handler) collectStates(ctx context.Context) ([]HostUpdateState, error) {
	hosts, err := h.store.GetAllHosts()
	if err != nil {
		return nil, err
	}
	states := make([]HostUpdateState, 0, len(hosts))
	for _, host := range hosts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		states = append(states, h.hostState(ctx, host))
	}
	return states, nil
}

// hostState assembles one host's normalized planner input. Cache read errors
// degrade to "no data" (a blocker) instead of failing the whole plan.
func (h *Handler) hostState(ctx context.Context, host hostcache.NodeRecord) HostUpdateState {
	state := HostUpdateState{
		HostID:   host.ID,
		Hostname: firstNonEmpty(host.Name, host.ShortName, host.ID),
		Manager:  "unknown",
	}

	if entry, ok, err := h.readPackageSection(ctx, host.ID); err == nil && ok {
		state = decodePackagePayload(state, entry.DataJSON)
	}

	if ctx.Err() == nil {
		if containers, ok, err := h.store.GetHostContainers(host.ID); err == nil && ok {
			state.RunningWorkloads = countWorkloads(containers)
		}
	}
	return state
}

// readPackageSection returns the cached package payload, preferring today's
// "packages" section and falling back to the legacy "package" name.
func (h *Handler) readPackageSection(ctx context.Context, hostID string) (hostcache.SectionEntry, bool, error) {
	for _, section := range []string{packageSection, legacySection} {
		if err := ctx.Err(); err != nil {
			return hostcache.SectionEntry{}, false, err
		}
		entry, ok, err := h.store.GetHostSection(hostID, section)
		if err != nil {
			return hostcache.SectionEntry{}, false, err
		}
		if ok && len(entry.DataJSON) > 0 {
			return entry, true, nil
		}
	}
	return hostcache.SectionEntry{}, false, nil
}

// cachedPackagePayload is the subset of a package check payload the planner
// understands. Every package plugin shares the manager/updates/reboot shape;
// immutable managers add image or deployment fields.
type cachedPackagePayload struct {
	Manager           string         `json:"manager"`
	Immutable         *bool          `json:"isImmutable"`
	Updates           []cachedUpdate `json:"updates"`
	RebootRequired    *bool          `json:"rebootRequired"`
	PendingDeployment *bool          `json:"pendingDeployment"`
	StagedOrigin      string         `json:"stagedOrigin"`
	StagedVersion     string         `json:"stagedVersion"`
}

// cachedUpdate mirrors the shared per-package update shape.
type cachedUpdate struct {
	Name           string `json:"name"`
	CurrentVersion string `json:"currentVersion"`
	NewVersion     string `json:"newVersion"`
	Security       bool   `json:"security"`
}

// decodePackagePayload parses a cached payload field by field so one bad or
// missing field (older JSON, partial write) cannot discard the whole payload.
// HasData stays false when the blob is not a JSON object or carries no
// recognizable field, which the planner reports as a blocker.
func decodePackagePayload(state HostUpdateState, raw json.RawMessage) HostUpdateState {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || len(fields) == 0 {
		return state
	}

	var payload cachedPackagePayload
	recognized := false

	if value, ok := fields["manager"]; ok {
		if err := json.Unmarshal(value, &payload.Manager); err == nil {
			recognized = true
		}
	}
	if value, ok := fields["isImmutable"]; ok {
		var immutable bool
		if err := json.Unmarshal(value, &immutable); err == nil {
			payload.Immutable = &immutable
			recognized = true
		}
	}
	if value, ok := fields["updates"]; ok {
		if err := json.Unmarshal(value, &payload.Updates); err != nil {
			// The update list is the core of the payload: if it exists but
			// cannot be decoded, treat the section as unusable instead of
			// claiming the host is current.
			return state
		}
		recognized = true
	}
	if value, ok := fields["rebootRequired"]; ok {
		var reboot bool
		if err := json.Unmarshal(value, &reboot); err == nil {
			payload.RebootRequired = &reboot
			recognized = true
		}
	}
	if value, ok := fields["pendingDeployment"]; ok {
		var pending bool
		if err := json.Unmarshal(value, &pending); err == nil {
			payload.PendingDeployment = &pending
			recognized = true
		}
	}
	if value, ok := fields["stagedOrigin"]; ok {
		_ = json.Unmarshal(value, &payload.StagedOrigin)
	}
	if value, ok := fields["stagedVersion"]; ok {
		_ = json.Unmarshal(value, &payload.StagedVersion)
	}

	if !recognized {
		return state
	}

	state.HasData = true
	state.Manager = normalizeManager(payload.Manager)
	if payload.Immutable != nil {
		state.Immutable = *payload.Immutable
	}
	for _, update := range payload.Updates {
		state.Updates = append(state.Updates, Update{
			Name:           update.Name,
			CurrentVersion: update.CurrentVersion,
			NewVersion:     update.NewVersion,
			Security:       update.Security,
		})
	}
	if payload.RebootRequired != nil {
		state.RebootRequired = *payload.RebootRequired
	}

	// rpm-ostree reports deployments instead of an updates array: surface a
	// staged deployment the same way the package check endpoint does.
	if payload.PendingDeployment != nil && *payload.PendingDeployment {
		state.RebootRequired = true
		if len(state.Updates) == 0 {
			name := strings.TrimSpace(payload.StagedOrigin)
			if name == "" {
				name = "staged deployment"
			}
			state.Updates = append(state.Updates, Update{
				Name:       name,
				NewVersion: strings.TrimSpace(payload.StagedVersion),
			})
		}
	}
	return state
}

// countWorkloads counts cached container and pod entries for a host. It is
// deliberately conservative: any cached entry counts as a workload, so a
// drain is planned rather than missed when a status field is absent.
func countWorkloads(entry hostcache.ContainersEntry) int {
	total := 0
	for _, blob := range []json.RawMessage{
		entry.RootContainersJSON,
		entry.RootPodsJSON,
		entry.DockerContainersJSON,
	} {
		var items []json.RawMessage
		if len(blob) == 0 || json.Unmarshal(blob, &items) != nil {
			continue
		}
		total += len(items)
	}
	return total
}

// firstNonEmpty returns the first trimmed non-empty value.
func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// writeJSON writes a JSON response with the given status.
func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
