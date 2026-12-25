package gitops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"
)

// APIOptions configures the GitOps HTTP API.
type APIOptions struct {
	Store  *Store
	Cache  CacheReader
	Stager QueueStager
	Now    func() time.Time
}

// API serves the /api/gitops/* routes.
type API struct {
	opts APIOptions
	rec  *Reconciler
}

// NewAPI constructs the GitOps API.
func NewAPI(opts APIOptions) *API {
	return &API{opts: opts, rec: NewReconciler(opts.Cache, opts.Stager, opts.Now)}
}

// Register mounts the GitOps routes on mux.
func (a *API) Register(mux *http.ServeMux) {
	if a == nil || mux == nil {
		return
	}
	mux.HandleFunc("/api/gitops/manifest", a.handleManifest)
	mux.HandleFunc("/api/gitops/revisions", a.handleRevisions)
	mux.HandleFunc("/api/gitops/plan", a.handlePlan)
	mux.HandleFunc("/api/gitops/reconcile", a.handleReconcile)
	mux.HandleFunc("/api/gitops/status", a.handleStatus)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"success": false, "error": msg})
}

func allowMethod(w http.ResponseWriter, r *http.Request, allowed ...string) bool {
	for _, m := range allowed {
		if r.Method == m {
			return true
		}
	}
	w.Header().Set("Allow", strings.Join(allowed, ", "))
	writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	return false
}

func (a *API) ready(w http.ResponseWriter, needCache bool) bool {
	if a == nil || a.opts.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "gitops store unavailable")
		return false
	}
	if needCache && a.opts.Cache == nil {
		writeError(w, http.StatusServiceUnavailable, "host cache unavailable")
		return false
	}
	return true
}

func (a *API) loadLatest(ctx context.Context) (Revision, Manifest, int, string) {
	rev, err := a.opts.Store.LatestRevision(ctx)
	if errors.Is(err, ErrNotFound) {
		return Revision{}, Manifest{}, http.StatusNotFound, "no gitops manifest configured"
	}
	if err != nil {
		return Revision{}, Manifest{}, http.StatusInternalServerError, "failed to load manifest"
	}
	m, err := ParseManifest([]byte(rev.RawYAML))
	if err != nil {
		return Revision{}, Manifest{}, http.StatusInternalServerError, "stored manifest is invalid"
	}
	return rev, m, 0, ""
}

func (a *API) handleManifest(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodGet, http.MethodPut) || !a.ready(w, false) {
		return
	}
	ctx := r.Context()
	if r.Method == http.MethodGet {
		rev, m, code, msg := a.loadLatest(ctx)
		if code != 0 {
			writeError(w, code, msg)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "revision": rev, "manifest": m, "yaml": rev.RawYAML})
		return
	}
	raw, actor, code, msg := readManifestBody(w, r)
	if code != 0 {
		writeError(w, code, msg)
		return
	}
	m, err := ParseManifest(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	rev, err := a.opts.Store.AddRevision(ctx, Revision{SHA256: m.SHA256, RawYAML: string(raw), Actor: actor})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to store manifest")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "revision": rev, "manifest": m})
}

func readLimited(w http.ResponseWriter, r *http.Request) ([]byte, int, string) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxManifestBytes))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return nil, http.StatusRequestEntityTooLarge, "request body exceeds maximum size"
		}
		return nil, http.StatusBadRequest, "failed to read request body"
	}
	return raw, 0, ""
}

func decodeStrict(raw []byte, dst any) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var extra any
	return dec.Decode(dst) == nil && errors.Is(dec.Decode(&extra), io.EOF)
}

func readManifestBody(w http.ResponseWriter, r *http.Request) ([]byte, string, int, string) {
	raw, code, msg := readLimited(w, r)
	if code != 0 {
		return nil, "", code, msg
	}
	mt, actor := "", ""
	if ct := strings.TrimSpace(r.Header.Get("Content-Type")); ct != "" {
		var err error
		if mt, _, err = mime.ParseMediaType(ct); err != nil {
			return nil, "", http.StatusBadRequest, "invalid content type"
		}
		mt = strings.ToLower(mt)
	}
	if mt == "application/json" {
		var body struct {
			YAML     string `json:"yaml"`
			Manifest string `json:"manifest"`
			Actor    string `json:"actor"`
		}
		if !decodeStrict(raw, &body) {
			return nil, "", http.StatusBadRequest, "invalid JSON request body"
		}
		raw, actor = []byte(body.YAML), body.Actor
		if len(raw) == 0 {
			raw = []byte(body.Manifest)
		}
	} else if mt != "" && mt != "application/x-yaml" && mt != "text/yaml" && mt != "text/plain" {
		return nil, "", http.StatusBadRequest, "unsupported content type"
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, "", http.StatusBadRequest, "manifest YAML is required"
	}
	actor = strings.TrimSpace(actor)
	if actor == "" {
		actor = strings.TrimSpace(r.Header.Get("X-ATC-Actor"))
	}
	if actor == "" {
		actor = strings.TrimSpace(r.URL.Query().Get("actor"))
	}
	if actor == "" {
		actor = "api"
	}
	if len(actor) > 128 || hasCtrl(actor) {
		return nil, "", http.StatusBadRequest, "invalid actor"
	}
	return raw, actor, 0, ""
}

func (a *API) handleRevisions(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodGet) || !a.ready(w, false) {
		return
	}
	revs, err := a.opts.Store.ListRevisions(r.Context(), 0)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list revisions")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "revisions": revs, "count": len(revs)})
}

func (a *API) handlePlan(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodPost) || !a.ready(w, true) {
		return
	}
	ctx := r.Context()
	rev, m, code, msg := a.loadLatest(ctx)
	if code != 0 {
		writeError(w, code, msg)
		return
	}
	plan, err := a.rec.Plan(ctx, m)
	if err != nil {
		if errors.Is(err, ErrInvalidManifest) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to compute plan")
		return
	}
	plan.RevisionID = rev.ID
	writeJSON(w, http.StatusOK, struct {
		Success bool `json:"success"`
		Plan
	}{Success: true, Plan: plan})
}

func (a *API) handleReconcile(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodPost) || !a.ready(w, true) {
		return
	}
	raw, code, msg := readLimited(w, r)
	if code != 0 {
		writeError(w, code, msg)
		return
	}
	apply := false
	if len(bytes.TrimSpace(raw)) > 0 {
		var body struct {
			Apply bool `json:"apply"`
		}
		if !decodeStrict(raw, &body) {
			writeError(w, http.StatusBadRequest, "invalid JSON request body")
			return
		}
		apply = body.Apply
	}
	if apply && a.opts.Stager == nil {
		writeError(w, http.StatusServiceUnavailable, "queue stager unavailable")
		return
	}
	ctx := r.Context()
	rev, m, code, msg := a.loadLatest(ctx)
	if code != 0 {
		writeError(w, code, msg)
		return
	}
	res, err := a.rec.Reconcile(ctx, m, rev.ID, apply)
	if err != nil {
		if errors.Is(err, ErrStagerUnavailable) {
			writeError(w, http.StatusServiceUnavailable, "queue stager unavailable")
			return
		}
		if errors.Is(err, ErrInvalidManifest) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "reconciliation failed")
		return
	}
	summary, _ := json.Marshal(map[string]any{"summary": res.Plan.Summary, "mode": res.Mode, "stagedTaskIds": res.StagedTaskIDs})
	run, err := a.opts.Store.AddRun(ctx, Run{RevisionID: rev.ID, Mode: res.Mode, DriftedHosts: res.Plan.Summary.Drifted, StagedTasks: res.StagedTasks, SummaryJSON: string(summary)})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to record reconciliation run")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "mode": res.Mode, "driftedHosts": res.Plan.Summary.Drifted, "stagedTasks": res.StagedTasks, "run": run, "plan": res.Plan})
}

func (a *API) handleStatus(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodGet) || !a.ready(w, false) {
		return
	}
	ctx := r.Context()
	revs, err := a.opts.Store.ListRevisions(ctx, 0)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load gitops status")
		return
	}
	resp := map[string]any{"success": true, "configured": false, "revision": nil, "manifest": nil, "latestRun": nil, "revisionCount": len(revs)}
	if len(revs) > 0 {
		rev := revs[0]
		resp["configured"], resp["revision"] = true, rev
		if m, err := ParseManifest([]byte(rev.RawYAML)); err == nil {
			resp["manifest"] = m
		}
	}
	run, err := a.opts.Store.LatestRun(ctx)
	if err == nil {
		resp["latestRun"] = run
	} else if !errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusInternalServerError, "failed to load gitops status")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}
