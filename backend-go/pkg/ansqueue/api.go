package ansqueue

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/auth"
)

// APIOptions configures the queue HTTP surface.
type APIOptions struct {
	// Store is the queue store (required).
	Store *Store
	// RunOptions is the template for every /api/queue/execute call.
	RunOptions Options
	// Broadcast is the optional websocket hook. It is nil-safe.
	Broadcast func(event map[string]any)
}

// maxJSONBodyBytes caps JSON request bodies read by this package's handlers so
// an oversized or malicious request cannot exhaust daemon memory. Queued task
// payloads are declarative steps and stay well below 1 MiB in practice.
const maxJSONBodyBytes = 1 << 20

// API mounts the /api/queue* routes with the Express wire contract.
type API struct {
	store     *Store
	runOpts   Options
	broadcast func(event map[string]any)
}

// NewAPI validates its inputs and builds the queue API.
func NewAPI(opts APIOptions) (*API, error) {
	if opts.Store == nil {
		return nil, errors.New("ansqueue: store is required")
	}
	if err := opts.Store.Err(); err != nil {
		return nil, err
	}
	return &API{store: opts.Store, runOpts: opts.RunOptions, broadcast: opts.Broadcast}, nil
}

// Register mounts every queue route. Wrong methods fall through to the daemon's
// JSON 404 catch-all (Express has no route for them either) except on
// /api/queue/history, which answers 405 like the other history endpoints.
func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("/api/queue", a.handleQueue)
	mux.HandleFunc("/api/queue/task", a.handleTask)
	mux.HandleFunc("/api/queue/tasks", a.handleTask)
	mux.HandleFunc("/api/queue/task/", a.handleTaskByID)
	mux.HandleFunc("/api/queue/execute", a.handleExecute)
	mux.HandleFunc("/api/queue/history", a.handleHistory)
	mux.HandleFunc("/api/queue/history/export", a.handleHistoryExport)
}

// ---------------------------------------------------------------------------
// handlers
// ---------------------------------------------------------------------------

func (a *API) handleQueue(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		q := a.store.Snapshot()
		writeJSON(w, http.StatusOK, map[string]any{
			"success":   true,
			"tasks":     q.Tasks,
			"isRunning": q.IsRunning,
		})
	case http.MethodDelete:
		if err := a.store.Clear(); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
			return
		}
		a.emitQueueUpdated()
		writeJSON(w, http.StatusOK, map[string]any{"success": true})
	default:
		a.notFound(w, r)
	}
}

func (a *API) handleTask(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		a.notFound(w, r)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	rawBytes, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{
				"success": false,
				"error":   "request body too large",
			})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"success": false,
			"error":   "Invalid task payload: title, targetNodeId, targetHostRoute, and non-empty steps required",
		})
		return
	}

	var task Task
	if err := json.Unmarshal(rawBytes, &task); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"success": false,
			"error":   "Invalid task payload: title, targetNodeId, targetHostRoute, and non-empty steps required",
		})
		return
	}

	// Support wrapped plugin TaskSpec payloads (`{"nodeId": "...", "task": {"name": "...", "steps": [...]}}`).
	if task.Title == "" && task.TargetNodeID == "" {
		var wrapped struct {
			NodeID string `json:"nodeId"`
			Task   struct {
				ID            string            `json:"id"`
				Name          string            `json:"name"`
				Title         string            `json:"title"`
				Category      string            `json:"category"`
				PrimaryModule string            `json:"primaryModule"`
				Become        *bool             `json:"become"`
				SecretsMasked map[string]string `json:"secretsMasked"`
				Steps         []struct {
					Name         string         `json:"name"`
					Module       string         `json:"module"`
					Params       map[string]any `json:"params"`
					Parameters   map[string]any `json:"parameters"`
					Become       *bool          `json:"become"`
					BecomeUser   string         `json:"becomeUser"`
					BecomeMethod string         `json:"becomeMethod"`
				} `json:"steps"`
			} `json:"task"`
		}
		if err := json.Unmarshal(rawBytes, &wrapped); err == nil && wrapped.NodeID != "" && (wrapped.Task.Name != "" || wrapped.Task.Title != "") {
			title := firstNonEmpty(wrapped.Task.Title, wrapped.Task.Name)
			steps := make([]Step, len(wrapped.Task.Steps))
			for i, s := range wrapped.Task.Steps {
				params := s.Parameters
				if len(params) == 0 {
					params = s.Params
				}
				if params == nil {
					params = map[string]any{}
				}
				steps[i] = Step{
					Name:         s.Name,
					Module:       s.Module,
					Parameters:   params,
					Become:       s.Become,
					BecomeUser:   s.BecomeUser,
					BecomeMethod: s.BecomeMethod,
				}
			}
			primaryMod := wrapped.Task.PrimaryModule
			if primaryMod == "" && len(steps) > 0 {
				primaryMod = steps[0].Module
			}
			task = Task{
				ID:              wrapped.Task.ID,
				Title:           title,
				TargetNodeID:    wrapped.NodeID,
				TargetNodeName:  wrapped.NodeID,
				TargetHostRoute: wrapped.NodeID,
				Category:        firstNonEmpty(wrapped.Task.Category, "database"),
				PrimaryModule:   firstNonEmpty(primaryMod, "ansible.builtin.command"),
				Steps:           steps,
				SecretsMasked:   wrapped.Task.SecretsMasked,
				Become:          wrapped.Task.Become,
				Status:          StatusStaged,
			}
		}
	}

	if task.Title == "" || task.TargetNodeID == "" || task.TargetHostRoute == "" || (len(task.Steps) == 0 && task.PlaybookRun == nil) {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"success": false,
			"error":   "Invalid task payload: title, targetNodeId, targetHostRoute, and non-empty steps required",
		})
		return
	}

	enqueued, err := a.store.Enqueue(task)
	if err != nil {
		msg := err.Error()
		if msg == "" {
			msg = "Failed to enqueue task"
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": msg})
		return
	}

	a.emitQueueUpdated()
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "task": enqueued})
}

func (a *API) handleTaskByID(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		a.notFound(w, r)
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/api/queue/task/")
	id = strings.TrimSuffix(id, "/")
	if id == "" {
		a.notFound(w, r)
		return
	}

	removed, err := a.store.Remove(id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}
	if !removed {
		writeJSON(w, http.StatusNotFound, map[string]any{
			"success": false,
			"error":   fmt.Sprintf("Task %s not found in queue", id),
		})
		return
	}

	a.emitQueueUpdated()
	writeJSON(w, http.StatusOK, map[string]any{"success": true})
}

func (a *API) handleExecute(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		a.notFound(w, r)
		return
	}

	var body struct {
		TaskID        string `json:"taskId"`
		InventoryPath string `json:"inventoryPath"`
	}
	if r.Body != nil {
		// An absent body is `{}` (Express `req.body || {}`), malformed JSON is a 400.
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "Invalid JSON body"})
			return
		}
	}

	inventoryPath := body.InventoryPath
	if inventoryPath == "" {
		workdir := a.runOpts.WorkDir
		if workdir == "" {
			workdir = ResolveWorkDir()
		}
		candidate := filepath.Join(workdir, "inventory", "tailscale_inventory.py")
		if _, err := os.Stat(candidate); err == nil {
			inventoryPath = candidate
		}
		// When the default inventory is absent, leave it empty so the runner
		// applies its own "<targetHostRoute>," fallback.
	}

	if a.broadcast != nil {
		event := map[string]any{
			"type":  "queue_execution_started",
			"queue": a.store.Snapshot(),
		}
		if body.TaskID != "" {
			event["taskId"] = body.TaskID
		}
		a.broadcast(event)
	}

	opts := a.runOpts
	opts.TaskID = body.TaskID
	opts.InventoryPath = inventoryPath
	// Attribute the execution to the authenticated caller; without a principal
	// (auth not configured) both stay empty. context.WithoutCancel keeps values.
	if principal, ok := auth.PrincipalFromContext(r.Context()); ok {
		opts.Actor = principal.Username
		opts.ActorRole = string(principal.Role)
	}

	// Detach from the request context: a client that hangs up must not kill a
	// mutation already running on a host (Express keeps the promise alive). The
	// runner's own per-playbook Timeout still bounds the run.
	outcome, err := a.store.ExecuteNextTask(context.WithoutCancel(r.Context()), opts)

	if a.broadcast != nil {
		event := map[string]any{
			"type":           "queue_execution_finished",
			"result":         outcome.Result,
			"remainingCount": outcome.RemainingCount,
			"haltedOnError":  outcome.HaltedOnError,
			"queue":          a.store.Snapshot(),
		}
		if outcome.Result != nil {
			event["taskId"] = outcome.Result.TaskID
		}
		a.broadcast(event)
	}

	if err != nil {
		if errors.Is(err, ErrApprovalRequired) {
			writeJSON(w, http.StatusConflict, map[string]any{
				"success":        false,
				"result":         nil,
				"remainingCount": outcome.RemainingCount,
				"haltedOnError":  true,
				"error":          RedactSecrets(err.Error()),
			})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"success":        false,
			"result":         nil,
			"remainingCount": a.store.StagedCount(),
			"haltedOnError":  false,
			"error":          RedactSecrets(err.Error()),
		})
		return
	}

	success := outcome.Result != nil && outcome.Result.Success
	writeJSON(w, http.StatusOK, map[string]any{
		"success":        success,
		"result":         outcome.Result,
		"remainingCount": outcome.RemainingCount,
		"haltedOnError":  outcome.HaltedOnError,
	})
}

// handleHistory serves the durable queue execution history, newest first.
func (a *API) handleHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "error": "Method not allowed"})
		return
	}
	limit, err := requestHistoryLimit(r.URL.Query())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}

	// ListExecutions always returns a non-nil slice on success, so `entries`
	// is an array in the response, never null.
	entries, err := a.store.ListExecutions(limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "entries": entries})
}

// queueHistoryExportColumns is the CSV header of GET /api/queue/history/export,
// in the fixed column order matching the ExecutionRecord JSON field names.
var queueHistoryExportColumns = []string{
	"id", "task_id", "title", "target_node", "target_host", "category",
	"actor", "actor_role", "success", "changed", "failed", "error",
	"duration_ms", "started_at", "finished_at",
}

// csvSafeCell neutralizes spreadsheet formula triggers at the start of a CSV
// cell by prefixing a single apostrophe, so spreadsheet apps treat the value
// as text. Non-triggering values are returned unchanged.
func csvSafeCell(s string) string {
	if s == "" {
		return s
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	}
	return s
}

// handleHistoryExport serves the same execution history as GET
// /api/queue/history as a CSV attachment, rows in ListExecutions order.
func (a *API) handleHistoryExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "error": "Method not allowed"})
		return
	}
	limit, err := requestHistoryLimit(r.URL.Query())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}
	entries, err := a.store.ListExecutions(limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}

	stamp := time.Now().UTC().Format("20060102T150405Z")
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", "queue-history-export-"+stamp+".csv"))
	w.WriteHeader(http.StatusOK)

	writer := csv.NewWriter(w)
	_ = writer.Write(queueHistoryExportColumns)
	for _, entry := range entries {
		_ = writer.Write([]string{
			strconv.FormatInt(entry.ID, 10),
			csvSafeCell(entry.TaskID),
			csvSafeCell(entry.Title),
			csvSafeCell(entry.TargetNode),
			csvSafeCell(entry.TargetHost),
			csvSafeCell(entry.Category),
			csvSafeCell(entry.Actor),
			csvSafeCell(entry.ActorRole),
			strconv.FormatBool(entry.Success),
			strconv.FormatBool(entry.Changed),
			strconv.FormatBool(entry.Failed),
			csvSafeCell(entry.Error),
			strconv.FormatInt(entry.DurationMs, 10),
			strconv.FormatInt(entry.StartedAt, 10),
			strconv.FormatInt(entry.FinishedAt, 10),
		})
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		log.Printf("queue: export CSV: %v", err)
	}
}

// requestHistoryLimit parses the optional limit query parameter: absent means
// the default page, values above the maximum are clamped, and a non-integer or
// below-one value is rejected.
func requestHistoryLimit(query url.Values) (int, error) {
	raw := strings.TrimSpace(query.Get("limit"))
	if raw == "" {
		return defaultExecutionHistoryLimit, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("limit: %q is not an integer", raw)
	}
	if value < 1 {
		return 0, fmt.Errorf("limit: must be at least 1")
	}
	if value > maxExecutionHistoryLimit {
		return maxExecutionHistoryLimit, nil
	}
	return value, nil
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

func (a *API) emitQueueUpdated() {
	if a.broadcast == nil {
		return
	}
	a.broadcast(map[string]any{
		"type":  "queue_updated",
		"queue": a.store.Snapshot(),
	})
}

func (a *API) notFound(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusNotFound, map[string]any{
		"success": false,
		"error":   fmt.Sprintf("API route not found: %s %s", r.Method, r.URL.Path),
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}
