package playbooklib

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

const maxBodyBytes int64 = 16 << 10

type API struct{ stager QueueStager }

func NewAPI(stager QueueStager) *API { return &API{stager: stager} }

func (a *API) Register(mux *http.ServeMux) {
	if a == nil || mux == nil {
		return
	}
	mux.HandleFunc("/api/playbook-library", a.handle)
	mux.HandleFunc("/api/playbook-library/", a.handle)
}

func (a *API) handle(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/playbook-library")
	if rest == "" {
		if !allowMethod(w, r, http.MethodGet) {
			return
		}
		a.handleList(w, r)
		return
	}
	parts := strings.Split(strings.TrimPrefix(rest, "/"), "/")
	if parts[0] == "" || len(parts) > 2 || (len(parts) == 2 && parts[1] == "") {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	job, found := GetJob(parts[0])
	if !found {
		writeError(w, http.StatusNotFound, "playbook job not found")
		return
	}
	if len(parts) == 1 {
		if !allowMethod(w, r, http.MethodGet) {
			return
		}
		writeJSON(w, http.StatusOK, job)
		return
	}
	action := parts[1]
	if action != "render" && action != "stage" {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	if action == "stage" && a.stager == nil {
		writeError(w, http.StatusServiceUnavailable, "playbook stager unavailable")
		return
	}
	var req RenderRequest
	if !readJSONBody(w, r, &req) {
		return
	}
	result, values, err := renderJob(job, req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if action == "render" {
		writeJSON(w, http.StatusOK, result)
		return
	}
	receipt, err := a.stager.StageTask(r.Context(), StageRequest{
		JobID: job.ID, JobName: job.Name, TargetHost: result.TargetHost,
		CheckMode: result.CheckMode, Params: values, YAML: result.YAML,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to stage playbook task")
		return
	}
	if receipt.JobID == "" {
		receipt.JobID = job.ID
	}
	if receipt.TargetHost == "" {
		receipt.TargetHost = result.TargetHost
	}
	receipt.CheckMode = result.CheckMode
	writeJSON(w, http.StatusOK, stageResponse{Success: true, StageReceipt: receipt})
}

func (a *API) handleList(w http.ResponseWriter, r *http.Request) {
	category := strings.TrimSpace(r.URL.Query().Get("category"))
	jobs := Jobs()
	if category != "" {
		filtered := make([]Job, 0, len(jobs))
		for _, job := range jobs {
			if job.Category == category {
				filtered = append(filtered, job)
			}
		}
		jobs = filtered
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": jobs, "count": len(jobs)})
}

type stageResponse struct {
	Success bool `json:"success"`
	StageReceipt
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

func readJSONBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	err := dec.Decode(dst)
	if err == nil {
		err = dec.Decode(new(struct{}))
		if errors.Is(err, io.EOF) {
			return true
		}
		if err == nil {
			writeError(w, http.StatusBadRequest, "invalid JSON body")
			return false
		}
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
		return false
	}
	writeError(w, http.StatusBadRequest, "invalid JSON body")
	return false
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{"success": false, "error": message})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
