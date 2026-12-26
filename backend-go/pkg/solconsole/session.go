// Package solconsole implements hardened IPMI Serial-over-LAN (SOL) sessions.
package solconsole

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/creack/pty"
)

const (
	DefaultPort        = 623
	DefaultCipherSuite = 17
	MaxSessions        = 4
	maxHostLen         = 253
	deactivateTimeout  = 10 * time.Second
	redactedSecret     = "••••••••"
)

var (
	ErrInvalidHost        = errors.New("invalid host")
	ErrInvalidPort        = errors.New("invalid port")
	ErrInvalidUsername    = errors.New("invalid username")
	ErrInvalidCipherSuite = errors.New("invalid cipher suite")
	ErrPasswordRequired   = errors.New("password is required")
	ErrConflict           = errors.New("target already has an active SOL session")
	ErrLimit              = errors.New("maximum active SOL sessions reached")
	ErrNotFound           = errors.New("session not found")
	ErrShutdown           = errors.New("session manager is shut down")
	ErrStarterUnavailable = errors.New("SOL session starter is unavailable")
	errNoStream           = errors.New("starter returned no stream")
	hostnameRE            = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*$`)
	usernameRE            = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
)

type Target struct {
	Host        string `json:"host"`
	Port        int    `json:"port"`
	Username    string `json:"username"`
	CipherSuite int    `json:"cipherSuite"`
	Password    string `json:"-"`
}
type SessionView struct {
	ID        string    `json:"id"`
	Host      string    `json:"host"`
	Port      int       `json:"port"`
	Username  string    `json:"username"`
	StartedBy string    `json:"startedBy"`
	StartedAt time.Time `json:"startedAt"`
}

func ValidateTarget(t Target) (Target, error) {
	if t.Host == "" || len(t.Host) > maxHostLen || t.Host[0] == '-' {
		return Target{}, ErrInvalidHost
	}
	if _, err := netip.ParseAddr(t.Host); err != nil && !hostnameRE.MatchString(t.Host) {
		return Target{}, ErrInvalidHost
	}
	t.Port = cmp.Or(t.Port, DefaultPort)
	if t.Port < 1 || t.Port > 65535 {
		return Target{}, ErrInvalidPort
	}
	if !usernameRE.MatchString(t.Username) || t.Username[0] == '-' {
		return Target{}, ErrInvalidUsername
	}
	t.CipherSuite = cmp.Or(t.CipherSuite, DefaultCipherSuite)
	if t.CipherSuite != 3 && t.CipherSuite != 17 {
		return Target{}, ErrInvalidCipherSuite
	}
	if t.Password == "" {
		return Target{}, ErrPasswordRequired
	}
	return t, nil
}
func ActivateArgv(t Target) []string   { return argv(t, "activate") }
func DeactivateArgv(t Target) []string { return argv(t, "deactivate") }
func argv(t Target, action string) []string {
	return []string{"ipmitool", "-I", "lanplus", "-H", t.Host, "-p", strconv.Itoa(t.Port),
		"-U", t.Username, "-C", strconv.Itoa(t.CipherSuite), "-E", "sol", action}
}
func PasswordEnv(base []string, password string) []string {
	env := make([]string, 0, len(base)+1)
	for _, entry := range base {
		if !strings.HasPrefix(entry, "IPMI_PASSWORD=") {
			env = append(env, entry)
		}
	}
	return append(env, "IPMI_PASSWORD="+password)
}
func redactError(err error, password string) error {
	if err == nil || password == "" {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), password, redactedSecret))
}

type Starter interface {
	Start(ctx context.Context, spec Target) (io.ReadWriteCloser, error)
	Deactivate(ctx context.Context, spec Target) error
}
type ExecStarter struct{ Path string }

func (e ExecStarter) Start(ctx context.Context, spec Target) (io.ReadWriteCloser, error) {
	norm, err := ValidateTarget(spec)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(cmp.Or(ctx, context.Background()), cmp.Or(e.Path, "ipmitool"), ActivateArgv(norm)[1:]...)
	cmd.Env = PasswordEnv(os.Environ(), norm.Password)
	ptmx, err := pty.Start(cmd)
	if err != nil {
		return nil, fmt.Errorf("start ipmitool sol: %w", redactError(err, norm.Password))
	}
	return &ptyStream{cmd: cmd, ptmx: ptmx}, nil
}
func (e ExecStarter) Deactivate(ctx context.Context, spec Target) error {
	norm, err := ValidateTarget(spec)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(cmp.Or(ctx, context.Background()), cmp.Or(e.Path, "ipmitool"), DeactivateArgv(norm)[1:]...)
	cmd.Env = PasswordEnv(os.Environ(), norm.Password)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("run ipmitool sol deactivate: %w", redactError(err, norm.Password))
	}
	return nil
}

type ptyStream struct {
	cmd  *exec.Cmd
	ptmx *os.File
	once sync.Once
}

func (p *ptyStream) Read(b []byte) (int, error)  { return p.ptmx.Read(b) }
func (p *ptyStream) Write(b []byte) (int, error) { return p.ptmx.Write(b) }
func (p *ptyStream) Close() error {
	p.once.Do(func() {
		_ = p.ptmx.Close()
		if p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
		}
		_ = p.cmd.Wait()
	})
	return nil
}

type Session struct {
	id        string
	target    Target
	startedBy string
	startedAt time.Time
	stream    io.ReadWriteCloser
	manager   *Manager
}

func (s *Session) View() SessionView {
	return SessionView{ID: s.id, Host: s.target.Host, Port: s.target.Port, Username: s.target.Username, StartedBy: s.startedBy, StartedAt: s.startedAt}
}
func (s *Session) Read(p []byte) (int, error)  { return s.stream.Read(p) }
func (s *Session) Write(p []byte) (int, error) { return s.stream.Write(p) }
func (s *Session) Close() error                { return s.manager.Close(s.id) }

type Manager struct {
	starter  Starter
	mu       sync.Mutex
	sessions map[string]*Session
	targets  map[string]struct{}
	next     atomic.Uint64
	closed   bool
	now      func() time.Time
}

func NewManager(starter Starter) *Manager {
	return &Manager{starter: starter, sessions: make(map[string]*Session), targets: make(map[string]struct{}), now: time.Now}
}
func targetKey(t Target) string {
	return net.JoinHostPort(strings.ToLower(t.Host), strconv.Itoa(t.Port))
}
func (m *Manager) Open(ctx context.Context, spec Target, startedBy string) (*Session, error) {
	norm, err := ValidateTarget(spec)
	if err != nil {
		return nil, err
	}
	if m == nil || m.starter == nil {
		return nil, ErrStarterUnavailable
	}
	ctx = cmp.Or(ctx, context.Background())
	key := targetKey(norm)
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, ErrShutdown
	}
	if _, exists := m.targets[key]; exists {
		m.mu.Unlock()
		return nil, ErrConflict
	}
	if len(m.targets) >= MaxSessions {
		m.mu.Unlock()
		return nil, ErrLimit
	}
	id := fmt.Sprintf("sol-%d", m.next.Add(1))
	m.targets[key] = struct{}{}
	m.mu.Unlock()
	stream, err := m.starter.Start(ctx, norm)
	if err != nil || stream == nil {
		if err == nil {
			err = errNoStream
		}
		m.mu.Lock()
		delete(m.targets, key)
		m.mu.Unlock()
		return nil, fmt.Errorf("start sol session: %w", redactError(err, norm.Password))
	}
	sess := &Session{id: id, target: norm, startedBy: startedBy, startedAt: m.now(), stream: stream, manager: m}
	m.mu.Lock()
	if m.closed {
		delete(m.targets, key)
		m.mu.Unlock()
		_ = stream.Close()
		_ = m.deactivate(norm)
		return nil, ErrShutdown
	}
	m.sessions[id] = sess
	m.mu.Unlock()
	return sess, nil
}
func (m *Manager) List() []SessionView {
	views := []SessionView{}
	m.mu.Lock()
	for _, s := range m.sessions {
		views = append(views, s.View())
	}
	m.mu.Unlock()
	sort.Slice(views, func(i, j int) bool {
		if !views[i].StartedAt.Equal(views[j].StartedAt) {
			return views[i].StartedAt.Before(views[j].StartedAt)
		}
		return views[i].ID < views[j].ID
	})
	return views
}
func (m *Manager) deactivate(t Target) error {
	ctx, cancel := context.WithTimeout(context.Background(), deactivateTimeout)
	defer cancel()
	if err := m.starter.Deactivate(ctx, t); err != nil {
		return fmt.Errorf("deactivate sol session: %w", redactError(err, t.Password))
	}
	return nil
}
func (m *Manager) closeSession(sess *Session) error {
	var err error
	if sess.stream != nil {
		err = sess.stream.Close()
	}
	return errors.Join(err, m.deactivate(sess.target))
}
func (m *Manager) Close(id string) error {
	m.mu.Lock()
	sess, ok := m.sessions[id]
	if !ok {
		m.mu.Unlock()
		return ErrNotFound
	}
	delete(m.sessions, id)
	delete(m.targets, targetKey(sess.target))
	m.mu.Unlock()
	return m.closeSession(sess)
}
func (m *Manager) Shutdown() error {
	m.mu.Lock()
	m.closed = true
	sessions := make([]*Session, 0, len(m.sessions))
	for id, s := range m.sessions {
		sessions = append(sessions, s)
		delete(m.sessions, id)
		delete(m.targets, targetKey(s.target))
	}
	m.mu.Unlock()
	var errs []error
	for _, s := range sessions {
		errs = append(errs, m.closeSession(s))
	}
	return errors.Join(errs...)
}
