package solconsole

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"air-traffic-control/backend/pkg/auth"
)

const (
	wsReadLimit   int64 = 64 << 10
	wsWriteWait         = 10 * time.Second
	wsConnectWait       = 15 * time.Second
)

type API struct {
	Manager     *Manager
	CheckOrigin func(*http.Request) bool
}

func NewAPI(manager *Manager) *API { return &API{Manager: manager} }
func (a *API) Register(mux *http.ServeMux) {
	if a == nil || mux == nil {
		return
	}
	mux.HandleFunc("GET /api/bmc/sol/sessions", a.guard(a.listSessions))
	mux.HandleFunc("DELETE /api/bmc/sol/sessions/{id}", a.guard(a.deleteSession))
	mux.HandleFunc("GET /ws/bmc/sol", a.guard(a.serveWS))
}
func (a *API) guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := auth.PrincipalFromContext(r.Context())
		if !ok {
			writeError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		if !p.Role.AtLeast(auth.RoleAdmin) {
			writeError(w, http.StatusForbidden, "admin role required")
			return
		}
		if a == nil || a.Manager == nil || a.Manager.starter == nil {
			writeError(w, http.StatusServiceUnavailable, "SOL console unavailable")
			return
		}
		next(w, r)
	}
}
func (a *API) listSessions(w http.ResponseWriter, r *http.Request) {
	sessions := a.Manager.List()
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "sessions": sessions, "count": len(sessions), "limit": MaxSessions})
}
func (a *API) deleteSession(w http.ResponseWriter, r *http.Request) {
	err := a.Manager.Close(r.PathValue("id"))
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]any{"success": true})
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, "session not found")
	default:
		writeError(w, http.StatusInternalServerError, "failed to close SOL session")
	}
}

type wsFrame struct {
	Type        string       `json:"type"`
	Host        string       `json:"host,omitempty"`
	Port        int          `json:"port,omitempty"`
	Username    string       `json:"username,omitempty"`
	CipherSuite int          `json:"cipherSuite,omitempty"`
	Password    string       `json:"password,omitempty"`
	Data        string       `json:"data,omitempty"`
	Error       string       `json:"error,omitempty"`
	SessionID   string       `json:"sessionId,omitempty"`
	Session     *SessionView `json:"session,omitempty"`
}

var publicErrors = []error{ErrInvalidHost, ErrInvalidPort, ErrInvalidUsername, ErrInvalidCipherSuite,
	ErrPasswordRequired, ErrConflict, ErrLimit, ErrShutdown, ErrStarterUnavailable}

func publicError(err error) string {
	for _, known := range publicErrors {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return "could not start SOL session"
}
func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	reqHost := r.Host
	if h, _, err := net.SplitHostPort(reqHost); err == nil {
		reqHost = h
	}
	reqHost = strings.ToLower(strings.Trim(reqHost, "[]"))
	originHost := strings.ToLower(u.Hostname())
	if originHost == reqHost {
		return true
	}
	oLoop := originHost == "localhost" || (net.ParseIP(originHost) != nil && net.ParseIP(originHost).IsLoopback())
	rLoop := reqHost == "localhost" || (net.ParseIP(reqHost) != nil && net.ParseIP(reqHost).IsLoopback())
	return oLoop && rLoop
}
func (a *API) serveWS(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	check := a.CheckOrigin
	if check == nil {
		check = sameOrigin
	}
	conn, err := (&websocket.Upgrader{CheckOrigin: check}).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	conn.SetReadLimit(wsReadLimit)
	writer := &wsWriter{conn: conn}
	fail := func(msg string) { _ = writer.send(wsFrame{Type: "error", Error: msg}) }
	if err := conn.SetReadDeadline(time.Now().Add(wsConnectWait)); err != nil {
		return
	}
	msgType, raw, err := conn.ReadMessage()
	if err != nil {
		return
	}
	if msgType != websocket.TextMessage {
		fail("initial frame must be JSON text")
		return
	}
	var cf wsFrame
	if err := json.Unmarshal(raw, &cf); err != nil {
		fail("invalid connect frame")
		return
	}
	if typ := strings.ToLower(cf.Type); typ != "" && typ != "connect" && typ != "auth" {
		fail("unsupported connect frame type")
		return
	}
	target, err := ValidateTarget(Target{Host: cf.Host, Port: cf.Port, Username: cf.Username, CipherSuite: cf.CipherSuite, Password: cf.Password})
	if err != nil {
		fail(publicError(err))
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	sess, err := a.Manager.Open(r.Context(), target, p.Username)
	if err != nil {
		fail(publicError(err))
		return
	}
	view := sess.View()
	if err := writer.send(wsFrame{Type: "connected", SessionID: view.ID, Session: &view}); err != nil {
		_ = sess.Close()
		return
	}
	a.bridge(r.Context(), conn, sess, writer)
}
func (a *API) bridge(ctx context.Context, conn *websocket.Conn, sess *Session, writer *wsWriter) {
	fail := func(msg string) { _ = writer.send(wsFrame{Type: "error", Error: msg}) }
	stopCtx := context.AfterFunc(ctx, func() {
		_ = conn.Close()
		_ = sess.Close()
	})
	pumpDone := make(chan struct{})
	go func() {
		defer close(pumpDone)
		buf := make([]byte, 4096)
		for {
			n, err := sess.Read(buf)
			if n > 0 {
				if werr := writer.send(wsFrame{Type: "data", Data: string(buf[:n])}); werr != nil {
					_ = conn.Close()
					return
				}
			}
			if err != nil {
				_ = writer.send(wsFrame{Type: "exit", Error: "console stream ended"})
				_ = conn.Close()
				return
			}
		}
	}()
readLoop:
	for {
		mt, raw, err := conn.ReadMessage()
		if err != nil {
			break
		}
		if mt != websocket.TextMessage {
			fail("frames must be JSON text")
			break
		}
		var f wsFrame
		if err := json.Unmarshal(raw, &f); err != nil {
			fail("invalid frame")
			break
		}
		switch f.Type {
		case "data", "input":
			if _, err := sess.Write([]byte(f.Data)); err != nil {
				fail("console write failed")
				break readLoop
			}
		case "close":
			break readLoop
		default:
			fail("unsupported frame type")
		}
	}
	stopCtx()
	_ = sess.Close()
	_ = conn.Close()
	<-pumpDone
}

type wsWriter struct {
	conn *websocket.Conn
	mu   sync.Mutex
}

func (w *wsWriter) send(f wsFrame) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.conn.SetWriteDeadline(time.Now().Add(wsWriteWait)); err != nil {
		return err
	}
	return w.conn.WriteJSON(f)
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
