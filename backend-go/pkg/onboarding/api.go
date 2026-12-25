package onboarding

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

const maxBodyBytes int64 = 16 << 10 // 16 KiB

type API struct {
	workflow *Workflow
}

func NewAPI(workflow *Workflow) *API {
	if workflow == nil {
		workflow = NewWorkflow(WorkflowOptions{})
	}
	return &API{workflow: workflow}
}

func (a *API) Register(mux *http.ServeMux) {
	if a == nil || mux == nil {
		return
	}
	mux.HandleFunc("/api/onboarding/plan", a.handlePlan)
	mux.HandleFunc("/api/onboarding/ssh-key", a.handleSSHKey)
	mux.HandleFunc("/api/onboarding/prerequisites", a.handlePrerequisites)
	mux.HandleFunc("/api/onboarding/register", a.handleRegister)
}
func (a *API) requireRunner(w http.ResponseWriter) bool {
	if a != nil && a.workflow != nil && a.workflow.runner != nil {
		return true
	}
	writeError(w, http.StatusServiceUnavailable, "onboarding command runner unavailable")
	return false
}
func (a *API) requireRegistrar(w http.ResponseWriter) bool {
	if a != nil && a.workflow != nil && a.workflow.registrar != nil {
		return true
	}
	writeError(w, http.StatusServiceUnavailable, "onboarding node registrar unavailable")
	return false
}
func (a *API) handlePlan(w http.ResponseWriter, r *http.Request) {
	if !requirePOST(w, r) {
		return
	}
	req, ok := decodeRequest(w, r)
	if !ok {
		return
	}
	plan, err := a.workflow.Plan(req)
	if err != nil {
		writeWorkflowError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Success bool `json:"success"`
		Plan
	}{Success: true, Plan: plan})
}
func (a *API) handleSSHKey(w http.ResponseWriter, r *http.Request) {
	if !requirePOST(w, r) || !a.requireRunner(w) {
		return
	}
	req, ok := decodeRequest(w, r)
	if !ok {
		return
	}
	result, err := a.workflow.DeploySSHKey(r.Context(), req)
	if err != nil {
		writeWorkflowError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Success bool `json:"success"`
		SSHKeyResult
	}{Success: true, SSHKeyResult: result})
}
func (a *API) handlePrerequisites(w http.ResponseWriter, r *http.Request) {
	if !requirePOST(w, r) || !a.requireRunner(w) {
		return
	}
	req, ok := decodeRequest(w, r)
	if !ok {
		return
	}
	result, err := a.workflow.CheckAndStagePrerequisites(r.Context(), req)
	if err != nil {
		writeWorkflowError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Success bool `json:"success"`
		PrerequisitesResult
	}{Success: true, PrerequisitesResult: result})
}
func (a *API) handleRegister(w http.ResponseWriter, r *http.Request) {
	if !requirePOST(w, r) || !a.requireRegistrar(w) {
		return
	}
	req, ok := decodeRequest(w, r)
	if !ok {
		return
	}
	result, err := a.workflow.RegisterHost(r.Context(), req)
	if err != nil {
		writeWorkflowError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Success bool `json:"success"`
		RegisteredNode
	}{Success: true, RegisteredNode: result})
}
func requirePOST(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodPost {
		return true
	}
	w.Header().Set("Allow", http.MethodPost)
	writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	return false
}
func decodeRequest(w http.ResponseWriter, r *http.Request) (Request, bool) {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	var req Request
	err := dec.Decode(&req)
	if err == nil {
		if err = dec.Decode(new(struct{})); errors.Is(err, io.EOF) {
			return req, true
		}
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
	} else {
		writeError(w, http.StatusBadRequest, "invalid JSON request body")
	}
	return Request{}, false
}
func writeWorkflowError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrValidation):
		writeError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), ErrValidation.Error()+": "))
	case errors.Is(err, ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, strings.TrimPrefix(err.Error(), ErrUnavailable.Error()+": "))
	case errors.Is(err, ErrCommandFailed):
		writeError(w, http.StatusBadGateway, "failed to execute onboarding command on target host")
	case errors.Is(err, ErrRegistration):
		writeError(w, http.StatusInternalServerError, "failed to register host")
	default:
		writeError(w, http.StatusInternalServerError, "onboarding operation failed")
	}
}
func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"success": false, "error": msg})
}
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
