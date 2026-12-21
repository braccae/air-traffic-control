package maintenance

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Settings persists global setting values; *plugin.SettingsStore satisfies it.
type Settings interface {
	Load(pageID string) (map[string]any, error)
	Save(pageID string, values map[string]any) error
}

// Options configures the maintenance API.
type Options struct {
	Settings Settings         // nil serves an empty list and rejects writes
	Now      func() time.Time // nil uses time.Now
}

// API serves and persists the maintenance windows.
type API struct {
	settings   Settings
	settingsMu sync.Mutex // serializes the POST/DELETE read-modify-write
	now        func() time.Time
}

// NewAPI builds the maintenance API; a nil settings store only disables persistence.
func NewAPI(opts Options) *API {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &API{settings: opts.Settings, now: opts.Now}
}

// Register mounts the maintenance routes on mux.
func (a *API) Register(mux *http.ServeMux) {
	if a == nil || mux == nil {
		return
	}
	mux.HandleFunc("/api/maintenance", a.handleWindows)
	mux.HandleFunc("/api/maintenance/", a.handleWindow)
}

// handleWindows serves the collection: GET lists, POST adds, anything else is 405.
func (a *API) handleWindows(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		a.getWindows(w, r)
	case http.MethodPost:
		a.postWindow(w, r)
	default:
		w.Header().Set("Allow", http.MethodGet+", "+http.MethodPost)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "error": "Method not allowed"})
	}
}

// handleWindow serves one window by id: DELETE only.
func (a *API) handleWindow(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		w.Header().Set("Allow", http.MethodDelete)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "error": "Method not allowed"})
		return
	}
	a.deleteWindow(w, r)
}

// getWindows lists the unexpired windows, optionally filtered by ?host=.
func (a *API) getWindows(w http.ResponseWriter, r *http.Request) {
	now := a.now()
	windows := []Window{}
	if a.settings != nil {
		stored, err := a.loadWindows()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
			return
		}
		windows = pruneExpired(stored, now)
	}
	hostID := strings.TrimSpace(r.URL.Query().Get("host"))
	if hostID != "" {
		kept := make([]Window, 0, len(windows))
		for _, window := range windows {
			if window.HostID == hostID {
				kept = append(kept, window)
			}
		}
		windows = kept
	}
	sortWindows(windows)
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "now": now.UTC().Format(time.RFC3339), "windows": windows})
}

// postWindow validates and stores one window; an identical one is returned as is.
func (a *API) postWindow(w http.ResponseWriter, r *http.Request) {
	if a.settings == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"success": false, "error": "settings store unavailable"})
		return
	}
	request, err := decodeWindowRequest(w, r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}
	now := a.now()
	window, err := request.window(now)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}
	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()
	stored, err := a.loadWindows()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}
	active := pruneExpired(stored, now)
	for _, existing := range active {
		if existing.ID == window.ID {
			writeJSON(w, http.StatusCreated, map[string]any{"success": true, "window": existing})
			return
		}
	}
	if len(active) >= MaxWindows {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": fmt.Sprintf("windows: at most %d active windows are allowed", MaxWindows)})
		return
	}
	if err := a.saveWindows(append(active, window)); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"success": true, "window": window})
}

// deleteWindow removes one unexpired window by id.
func (a *API) deleteWindow(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/maintenance/")
	if id == "" || strings.Contains(id, "/") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "id: must be a single path segment"})
		return
	}
	if a.settings == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"success": false, "error": "settings store unavailable"})
		return
	}
	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()
	stored, err := a.loadWindows()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}
	active := pruneExpired(stored, a.now())
	kept := make([]Window, 0, len(active))
	found := false
	for _, window := range active {
		if window.ID == id {
			found = true
			continue
		}
		kept = append(kept, window)
	}
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]any{"success": false, "error": "maintenance window not found"})
		return
	}
	if err := a.saveWindows(kept); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// decodeWindowRequest reads the capped POST body without echoing it in errors.
func decodeWindowRequest(w http.ResponseWriter, r *http.Request) (windowRequest, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	var request windowRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return windowRequest{}, fmt.Errorf("body: must be at most %d bytes", maxBodyBytes)
		}
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) && typeErr.Field != "" {
			return windowRequest{}, fmt.Errorf("%s: has the wrong type", typeErr.Field)
		}
		return windowRequest{}, errors.New("body: must be valid JSON")
	}
	return request, nil
}

// loadWindows reads every stored window.
func (a *API) loadWindows() ([]Window, error) {
	values, err := a.settings.Load(maintenanceSettingsPage)
	if err != nil {
		return nil, err
	}
	return decodeWindows(values[windowsSettingsKey]), nil
}

// saveWindows rewrites only the windows field; callers hold settingsMu.
func (a *API) saveWindows(windows []Window) error {
	values, err := a.settings.Load(maintenanceSettingsPage)
	if err != nil {
		return err
	}
	values[windowsSettingsKey] = windows
	return a.settings.Save(maintenanceSettingsPage, values)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
