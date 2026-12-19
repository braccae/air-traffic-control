package agent

import (
	"sort"
	"sync"
	"sync/atomic"
)

// Registry tracks live agent sessions by host ID. A host has at most one
// active session; a reconnect supersedes the previous one.
type Registry struct {
	mu     sync.RWMutex
	byHost map[string]*Session
}

// NewRegistry returns an empty session registry.
func NewRegistry() *Registry {
	return &Registry{byHost: map[string]*Session{}}
}

// Register installs s and returns the session it superseded, if any. The
// caller is responsible for telling the old session why it was replaced and
// closing it.
func (r *Registry) Register(s *Session) *Session {
	r.mu.Lock()
	defer r.mu.Unlock()
	previous := r.byHost[s.HostID()]
	r.byHost[s.HostID()] = s
	return previous
}

// Unregister removes s only if it is still the active session for its host,
// so a superseded session closing late cannot evict its replacement.
func (r *Registry) Unregister(s *Session) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if current, ok := r.byHost[s.HostID()]; ok && current == s {
		delete(r.byHost, s.HostID())
	}
}

// Get returns the live session for hostID.
func (r *Registry) Get(hostID string) (*Session, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.byHost[hostID]
	return s, ok
}

// List snapshots every live session, sorted by host ID.
func (r *Registry) List() []SessionInfo {
	r.mu.RLock()
	sessions := make([]*Session, 0, len(r.byHost))
	for _, s := range r.byHost {
		sessions = append(sessions, s)
	}
	r.mu.RUnlock()

	infos := make([]SessionInfo, 0, len(sessions))
	for _, s := range sessions {
		infos = append(infos, s.Info())
	}
	sort.Slice(infos, func(i, j int) bool { return infos[i].HostID < infos[j].HostID })
	return infos
}

// CloseAll revokes and closes every session, used on server shutdown.
func (r *Registry) CloseAll(reason string) {
	r.mu.Lock()
	sessions := make([]*Session, 0, len(r.byHost))
	for _, s := range r.byHost {
		sessions = append(sessions, s)
	}
	r.byHost = map[string]*Session{}
	r.mu.Unlock()

	for _, s := range sessions {
		s.noteRevocation(reason)
		s.close(reason)
	}
}

// defaultServer is the process-wide agent server installed at daemon startup.
// The connection/agent plugin resolves sessions through it.
var defaultServer atomic.Pointer[Server]

// SetDefaultServer publishes the process-wide agent server. Passing nil
// clears it.
func SetDefaultServer(s *Server) {
	defaultServer.Store(s)
}

// DefaultServer returns the process-wide agent server, or nil when the agent
// transport is not enabled.
func DefaultServer() *Server {
	return defaultServer.Load()
}
