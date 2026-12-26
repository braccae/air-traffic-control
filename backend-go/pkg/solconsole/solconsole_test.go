package solconsole

import (
	"air-traffic-control/backend/pkg/auth"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gorilla/websocket"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const testSecret = "super-secret-pw"

var (
	adminPrincipal    = auth.Principal{Username: "admin", Role: auth.RoleAdmin}
	operatorPrincipal = auth.Principal{Username: "operator", Role: auth.RoleOperator}
	viewerPrincipal   = auth.Principal{Username: "viewer", Role: auth.RoleViewer}
)

func validTarget(host string) Target {
	return Target{Host: host, Port: 623, Username: "admin", CipherSuite: 17, Password: testSecret}
}
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type fakeStream struct {
	mu     sync.Mutex
	closed bool
	writes []byte
	input  []byte
}

func (f *fakeStream) Read(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.input) > 0 {
		n := copy(p, f.input)
		f.input = f.input[n:]
		return n, nil
	}
	return 0, io.EOF
}
func (f *fakeStream) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return 0, errors.New("stream closed")
	}
	f.writes = append(f.writes, p...)
	return len(p), nil
}
func (f *fakeStream) Close() error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	return nil
}
func (f *fakeStream) isClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

type fakeStarter struct {
	mu           sync.Mutex
	starts       []Target
	deactivates  []Target
	streams      []*fakeStream
	startFn      func(context.Context, Target) (io.ReadWriteCloser, error)
	deactivateFn func(context.Context, Target) error
}

func (f *fakeStarter) Start(ctx context.Context, spec Target) (io.ReadWriteCloser, error) {
	f.mu.Lock()
	f.starts = append(f.starts, spec)
	fn := f.startFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, spec)
	}
	s := &fakeStream{}
	f.mu.Lock()
	f.streams = append(f.streams, s)
	f.mu.Unlock()
	return s, nil
}
func (f *fakeStarter) Deactivate(ctx context.Context, spec Target) error {
	f.mu.Lock()
	f.deactivates = append(f.deactivates, spec)
	fn := f.deactivateFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, spec)
	}
	return nil
}
func (f *fakeStarter) counts() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.starts), len(f.deactivates)
}
func (f *fakeStarter) stream(i int) *fakeStream {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.streams[i]
}
func (f *fakeStarter) lastDeactivate() Target {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.deactivates[len(f.deactivates)-1]
}
func waitFor(t *testing.T, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal(msg)
}
func TestValidateTarget(t *testing.T) {
	cases := []struct {
		name    string
		in      Target
		wantErr error
		check   func(Target) bool
	}{
		{name: "hostname defaults", in: Target{Host: "bmc-1.example.com", Username: "admin.user-1", Password: testSecret},
			check: func(g Target) bool { return g.Port == DefaultPort && g.CipherSuite == DefaultCipherSuite }},
		{name: "ipv4", in: Target{Host: "192.168.1.10", Username: "u", CipherSuite: 3, Password: "p"}},
		{name: "ipv6", in: Target{Host: "2001:db8::1", Port: 623, Username: "u", Password: "p"}},
		{name: "custom port", in: Target{Host: "bmc.local", Port: 2623, Username: "u", CipherSuite: 3, Password: "p"}},
		{name: "empty host", in: Target{Username: "u", Password: "p"}, wantErr: ErrInvalidHost},
		{name: "long host", in: Target{Host: strings.Repeat("a", 254), Username: "u", Password: "p"}, wantErr: ErrInvalidHost},
		{name: "space host", in: Target{Host: "bad host", Username: "u", Password: "p"}, wantErr: ErrInvalidHost},
		{name: "port negative", in: Target{Host: "bmc", Port: -1, Username: "u", Password: "p"}, wantErr: ErrInvalidPort},
		{name: "port high", in: Target{Host: "bmc", Port: 65536, Username: "u", Password: "p"}, wantErr: ErrInvalidPort},
		{name: "empty username", in: Target{Host: "bmc", Password: "p"}, wantErr: ErrInvalidUsername},
		{name: "dash username", in: Target{Host: "bmc", Username: "-admin", Password: "p"}, wantErr: ErrInvalidUsername},
		{name: "cipher 1", in: Target{Host: "bmc", Username: "u", CipherSuite: 1, Password: "p"}, wantErr: ErrInvalidCipherSuite},
		{name: "missing password", in: Target{Host: "bmc", Username: "u"}, wantErr: ErrPasswordRequired},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ValidateTarget(tc.in)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				if tc.in.Password == testSecret && strings.Contains(err.Error(), tc.in.Password) {
					t.Fatalf("error echoed password: %q", err.Error())
				}
				return
			}
			must(t, err)
			if tc.check != nil && !tc.check(got) {
				t.Fatalf("result = %+v", got)
			}
			if got.Password != tc.in.Password {
				t.Fatal("password changed")
			}
		})
	}
}
func TestArgvAndCredentialIsolation(t *testing.T) {
	norm, err := ValidateTarget(Target{Host: "192.168.1.20", Username: "admin", Password: "top-secret-pw"})
	must(t, err)
	want := []string{"ipmitool", "-I", "lanplus", "-H", "192.168.1.20", "-p", "623", "-U", "admin", "-C", "17", "-E", "sol", "activate"}
	if got := ActivateArgv(norm); !slices.Equal(got, want) {
		t.Fatalf("activate argv = %v, want %v", got, want)
	}
	wantDeact := slices.Clone(want)
	wantDeact[len(wantDeact)-1] = "deactivate"
	if got := DeactivateArgv(norm); !slices.Equal(got, wantDeact) {
		t.Fatalf("deactivate argv = %v, want %v", got, wantDeact)
	}
	for _, arg := range append(ActivateArgv(norm), DeactivateArgv(norm)...) {
		if strings.Contains(arg, norm.Password) {
			t.Fatalf("password in argv: %q", arg)
		}
	}
	env := PasswordEnv([]string{"PATH=/bin", "IPMI_PASSWORD=old", "HOME=/root", "IPMI_PASSWORD=older"}, "new-secret")
	if !slices.Equal(env, []string{"PATH=/bin", "HOME=/root", "IPMI_PASSWORD=new-secret"}) {
		t.Fatalf("PasswordEnv = %v", env)
	}
	raw, err := json.Marshal(norm)
	must(t, err)
	if strings.Contains(string(raw), "top-secret-pw") || strings.Contains(string(raw), `"password"`) {
		t.Fatalf("Target JSON leaked password: %s", raw)
	}
	if redactError(nil, "x") != nil || redactError(errors.New("boom"), "").Error() != "boom" {
		t.Fatal("redactError nil/empty-password behavior broke")
	}
	got := redactError(errors.New("auth top-secret-pw failed"), "top-secret-pw")
	if strings.Contains(got.Error(), "top-secret-pw") || !strings.Contains(got.Error(), redactedSecret) {
		t.Fatalf("redactError = %v", got)
	}
}
func TestManagerLifecycleListAndShutdown(t *testing.T) {
	fs := &fakeStarter{}
	m := NewManager(fs)
	base := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	var tick int
	m.now = func() time.Time { tick++; return base.Add(time.Duration(tick) * time.Second) }
	s1, err := m.Open(context.Background(), validTarget("10.0.0.1"), "alice")
	must(t, err)
	s2, err := m.Open(context.Background(), validTarget("10.0.0.2"), "bob")
	must(t, err)
	s3, err := m.Open(context.Background(), validTarget("10.0.0.3"), "carol")
	must(t, err)
	if s1.View().ID != "sol-1" || s2.View().ID != "sol-2" || s3.View().ID != "sol-3" || !s1.View().StartedAt.Equal(base.Add(time.Second)) {
		t.Fatalf("unexpected views: %+v %+v %+v", s1.View(), s2.View(), s3.View())
	}
	views := m.List()
	if len(views) != 3 || views[0].Host != "10.0.0.1" || views[2].Host != "10.0.0.3" {
		t.Fatalf("List = %+v", views)
	}
	raw, _ := json.Marshal(views)
	if strings.Contains(string(raw), testSecret) || strings.Contains(string(raw), `"password"`) {
		t.Fatalf("List JSON leaked password: %s", raw)
	}
	s1Stream := fs.stream(0)
	_, err = s1.Write([]byte("hello"))
	must(t, err)
	s1Stream.mu.Lock()
	written := string(s1Stream.writes)
	s1Stream.input = []byte("world")
	s1Stream.mu.Unlock()
	if written != "hello" {
		t.Fatalf("writes = %q", written)
	}
	buf := make([]byte, 8)
	n, err := s1.Read(buf)
	if err != nil || string(buf[:n]) != "world" {
		t.Fatalf("Read = %q, %v", buf[:n], err)
	}
	must(t, s1.Close())
	if !s1Stream.isClosed() {
		t.Fatal("Session.Close did not close stream")
	}
	if _, deact := fs.counts(); deact != 1 || fs.lastDeactivate().Host != "10.0.0.1" || fs.lastDeactivate().Password != testSecret {
		t.Fatalf("deactivate target = %+v", fs.lastDeactivate())
	}
	if err := m.Close("sol-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second Close = %v, want ErrNotFound", err)
	}
	must(t, m.Shutdown())
	if len(m.List()) != 0 {
		t.Fatal("sessions remain after Shutdown")
	}
	starts, deacts := fs.counts()
	if starts != 3 || deacts != 3 || !fs.stream(1).isClosed() || !fs.stream(2).isClosed() {
		t.Fatalf("counts after Shutdown = %d/%d", starts, deacts)
	}
	if _, err := m.Open(context.Background(), validTarget("10.0.0.4"), "dave"); !errors.Is(err, ErrShutdown) {
		t.Fatalf("Open after Shutdown = %v, want ErrShutdown", err)
	}
	must(t, m.Shutdown())
}
func TestManagerLimitsAndHostExclusivity(t *testing.T) {
	fs := &fakeStarter{}
	m := NewManager(fs)
	var sessions []*Session
	for i := 0; i < MaxSessions; i++ {
		s, err := m.Open(context.Background(), validTarget(fmt.Sprintf("10.0.1.%d", i+1)), "admin")
		must(t, err)
		sessions = append(sessions, s)
	}
	if _, err := m.Open(context.Background(), validTarget("10.0.1.99"), "admin"); !errors.Is(err, ErrLimit) {
		t.Fatalf("fifth Open = %v, want ErrLimit", err)
	}
	if _, err := m.Open(context.Background(), validTarget("10.0.1.1"), "admin"); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting Open = %v, want ErrConflict", err)
	}
	must(t, sessions[0].Close())
	if _, err := m.Open(context.Background(), validTarget("10.0.1.5"), "admin"); err != nil {
		t.Fatalf("open after close: %v", err)
	}
	if _, err := m.Open(context.Background(), validTarget("10.0.1.5"), "admin"); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate Open = %v, want ErrConflict", err)
	}
	otherPort := validTarget("10.0.1.5")
	otherPort.Port = 9623
	if _, err := m.Open(context.Background(), otherPort, "admin"); !errors.Is(err, ErrLimit) {
		t.Fatalf("other port at cap = %v, want ErrLimit", err)
	}
	must(t, m.Shutdown())
	if _, err := m.Open(context.Background(), validTarget("10.0.1.6"), "admin"); !errors.Is(err, ErrShutdown) {
		t.Fatalf("Open after Shutdown = %v, want ErrShutdown", err)
	}
}
func TestManagerStarterErrorsRedactionAndCancel(t *testing.T) {
	var nilManager *Manager
	if _, err := nilManager.Open(context.Background(), validTarget("10.0.2.1"), "admin"); !errors.Is(err, ErrStarterUnavailable) {
		t.Fatalf("nil manager Open = %v", err)
	}
	if _, err := NewManager(nil).Open(context.Background(), validTarget("10.0.2.1"), "admin"); !errors.Is(err, ErrStarterUnavailable) {
		t.Fatalf("nil starter Open = %v", err)
	}
	fs := &fakeStarter{}
	m := NewManager(fs)
	if _, err := m.Open(context.Background(), Target{}, "admin"); !errors.Is(err, ErrInvalidHost) {
		t.Fatalf("invalid target Open = %v", err)
	}
	if starts, _ := fs.counts(); starts != 0 {
		t.Fatalf("starter called for invalid target: %d", starts)
	}
	fs.startFn = func(ctx context.Context, spec Target) (io.ReadWriteCloser, error) {
		return nil, fmt.Errorf("driver rejected password %s", spec.Password)
	}
	if _, err := m.Open(context.Background(), validTarget("10.0.2.2"), "admin"); err == nil || strings.Contains(err.Error(), testSecret) || !strings.Contains(err.Error(), redactedSecret) {
		t.Fatalf("redacted start error = %v", err)
	}
	fs.startFn = func(ctx context.Context, spec Target) (io.ReadWriteCloser, error) { return nil, nil }
	if _, err := m.Open(context.Background(), validTarget("10.0.2.2"), "admin"); err == nil || !strings.Contains(err.Error(), errNoStream.Error()) {
		t.Fatalf("nil stream error = %v", err)
	}
	fs.startFn = nil
	fs.deactivateFn = func(ctx context.Context, spec Target) error {
		return fmt.Errorf("deactivate failed for %s", spec.Password)
	}
	s, err := m.Open(context.Background(), validTarget("10.0.2.3"), "admin")
	must(t, err)
	if err := m.Close(s.View().ID); err == nil || strings.Contains(err.Error(), testSecret) || !strings.Contains(err.Error(), redactedSecret) {
		t.Fatalf("redacted deactivate error = %v", err)
	}
	if len(m.List()) != 0 {
		t.Fatal("session not removed after deactivate error")
	}
	s, err = m.Open(context.Background(), validTarget("10.0.2.4"), "admin")
	must(t, err)
	if err := m.Shutdown(); err == nil || strings.Contains(err.Error(), testSecret) {
		t.Fatalf("Shutdown error = %v", err)
	}
	if _, deact := fs.counts(); deact != 2 || s.View().ID == "" {
		t.Fatalf("deactivates after shutdown = %d", deact)
	}
	fs.deactivateFn = nil
	started := make(chan struct{})
	release := make(chan struct{})
	stream := &fakeStream{}
	fs.startFn = func(ctx context.Context, spec Target) (io.ReadWriteCloser, error) {
		close(started)
		<-release
		return stream, nil
	}
	m2 := NewManager(fs)
	openErr := make(chan error, 1)
	go func() {
		_, err := m2.Open(context.Background(), validTarget("10.0.2.5"), "admin")
		openErr <- err
	}()
	<-started
	must(t, m2.Shutdown())
	close(release)
	if err := <-openErr; !errors.Is(err, ErrShutdown) {
		t.Fatalf("in-flight Open after Shutdown = %v, want ErrShutdown", err)
	}
	if !stream.isClosed() {
		t.Fatal("in-flight stream not closed on Shutdown")
	}
}

type readResult struct {
	text string
	err  error
}

func readUntil(t *testing.T, r io.Reader, want string) string {
	t.Helper()
	done := make(chan readResult, 1)
	go func() {
		var buf strings.Builder
		b := make([]byte, 256)
		var err error
		for !strings.Contains(buf.String(), want) && err == nil {
			var n int
			n, err = r.Read(b)
			buf.Write(b[:n])
		}
		done <- readResult{buf.String(), err}
	}()
	select {
	case res := <-done:
		if !strings.Contains(res.text, want) {
			t.Fatalf("read %q (err=%v), want %q", res.text, res.err, want)
		}
		return res.text
	case <-time.After(5 * time.Second):
		t.Fatal("timed out reading stream")
		return ""
	}
}
func TestExecStarterWithStubBinary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX stub only")
	}
	dir := t.TempDir()
	capture := filepath.Join(dir, "capture")
	must(t, os.MkdirAll(capture, 0o755))
	t.Setenv("SOL_TEST_CAPTURE", capture)
	script := filepath.Join(dir, "ipmitool-stub")
	body := `#!/bin/sh
printf '%s\n' "$@" > "$SOL_TEST_CAPTURE/argv"
printf '%s' "$IPMI_PASSWORD" > "$SOL_TEST_CAPTURE/password"
case "$*" in *" sol activate") echo SOL-READY; IFS= read -r line; echo "GOT:$line";; esac
`
	must(t, os.WriteFile(script, []byte(body), 0o755))
	target := validTarget("192.0.2.10")
	target.Password = "stub-secret-pw"
	es := ExecStarter{Path: script}
	if _, err := es.Start(context.Background(), Target{}); !errors.Is(err, ErrInvalidHost) {
		t.Fatalf("Start invalid target = %v", err)
	}
	if err := es.Deactivate(context.Background(), Target{}); !errors.Is(err, ErrInvalidHost) {
		t.Fatalf("Deactivate invalid target = %v", err)
	}
	stream, err := es.Start(context.Background(), target)
	must(t, err)
	readUntil(t, stream, "SOL-READY")
	_, err = stream.Write([]byte("ping\n"))
	must(t, err)
	readUntil(t, stream, "GOT:ping")
	argvRaw, err := os.ReadFile(filepath.Join(capture, "argv"))
	must(t, err)
	gotArgv := strings.Split(strings.TrimSuffix(string(argvRaw), "\n"), "\n")
	if !slices.Equal(gotArgv, ActivateArgv(target)[1:]) || strings.Contains(string(argvRaw), target.Password) {
		t.Fatalf("stub argv = %v", gotArgv)
	}
	pwRaw, err := os.ReadFile(filepath.Join(capture, "password"))
	must(t, err)
	if string(pwRaw) != target.Password {
		t.Fatalf("IPMI_PASSWORD = %q, want %q", pwRaw, target.Password)
	}
	must(t, stream.Close())
	must(t, stream.Close())
	must(t, es.Deactivate(context.Background(), target))
	argvRaw, err = os.ReadFile(filepath.Join(capture, "argv"))
	must(t, err)
	gotArgv = strings.Split(strings.TrimSuffix(string(argvRaw), "\n"), "\n")
	if !slices.Equal(gotArgv, DeactivateArgv(target)[1:]) || strings.Contains(string(argvRaw), target.Password) {
		t.Fatalf("deactivate argv = %v", gotArgv)
	}
	missing := ExecStarter{Path: filepath.Join(dir, "missing")}
	if _, err := missing.Start(context.Background(), target); err == nil || strings.Contains(err.Error(), target.Password) {
		t.Fatalf("missing binary Start = %v", err)
	}
	if err := missing.Deactivate(context.Background(), target); err == nil || strings.Contains(err.Error(), target.Password) {
		t.Fatalf("missing binary Deactivate = %v", err)
	}
}
func doReq(mux *http.ServeMux, method, path string, p *auth.Principal, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if p != nil {
		req = req.WithContext(auth.WithPrincipal(req.Context(), *p))
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}
func TestAPIRBACAndFailClosed(t *testing.T) {
	mux := http.NewServeMux()
	NewAPI(NewManager(&fakeStarter{})).Register(mux)
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/bmc/sol/sessions"},
		{http.MethodDelete, "/api/bmc/sol/sessions/x"},
		{http.MethodGet, "/ws/bmc/sol"},
	} {
		if rec := doReq(mux, tc.method, tc.path, nil, ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s without principal = %d", tc.method, tc.path, rec.Code)
		}
		for _, p := range []auth.Principal{viewerPrincipal, operatorPrincipal} {
			if rec := doReq(mux, tc.method, tc.path, &p, ""); rec.Code != http.StatusForbidden {
				t.Fatalf("%s %s role %s = %d", tc.method, tc.path, p.Role, rec.Code)
			}
		}
	}
	if rec := doReq(mux, http.MethodGet, "/api/bmc/sol/sessions", &adminPrincipal, ""); rec.Code != http.StatusOK {
		t.Fatalf("admin list = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doReq(mux, http.MethodDelete, "/api/bmc/sol/sessions/missing", &adminPrincipal, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("admin delete missing = %d", rec.Code)
	}
	for _, api := range []*API{NewAPI(nil), NewAPI(NewManager(nil))} {
		m := http.NewServeMux()
		api.Register(m)
		for _, tc := range []struct{ method, path string }{
			{http.MethodGet, "/api/bmc/sol/sessions"},
			{http.MethodDelete, "/api/bmc/sol/sessions/x"},
			{http.MethodGet, "/ws/bmc/sol"},
		} {
			rec := doReq(m, tc.method, tc.path, &adminPrincipal, "")
			if rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), testSecret) {
				t.Fatalf("%s %s unavailable = %d %s", tc.method, tc.path, rec.Code, rec.Body.String())
			}
		}
	}
	var nilAPI *API
	nilAPI.Register(http.NewServeMux())
	NewAPI(NewManager(&fakeStarter{})).Register(nil)
}
func TestAPIListAndDelete(t *testing.T) {
	fs := &fakeStarter{}
	m := NewManager(fs)
	mux := http.NewServeMux()
	NewAPI(m).Register(mux)
	for i := 0; i < 2; i++ {
		_, err := m.Open(context.Background(), validTarget(fmt.Sprintf("10.0.3.%d", i+1)), "admin")
		must(t, err)
	}
	rec := doReq(mux, http.MethodGet, "/api/bmc/sol/sessions", &adminPrincipal, "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), testSecret) || strings.Contains(rec.Body.String(), `"password"`) {
		t.Fatalf("list = %d: %s", rec.Code, rec.Body.String())
	}
	var list struct {
		Success  bool          `json:"success"`
		Sessions []SessionView `json:"sessions"`
		Count    int           `json:"count"`
		Limit    int           `json:"limit"`
	}
	must(t, json.Unmarshal(rec.Body.Bytes(), &list))
	if !list.Success || list.Count != 2 || list.Limit != MaxSessions || len(list.Sessions) != 2 {
		t.Fatalf("list payload = %+v", list)
	}
	rec = doReq(mux, http.MethodDelete, "/api/bmc/sol/sessions/"+list.Sessions[0].ID, &adminPrincipal, "")
	if rec.Code != http.StatusOK || len(m.List()) != 1 || !fs.stream(0).isClosed() {
		t.Fatalf("delete = %d: %s", rec.Code, rec.Body.String())
	}
	fs.deactivateFn = func(ctx context.Context, spec Target) error {
		return errors.New("deactivate failed for " + spec.Password)
	}
	s, err := m.Open(context.Background(), validTarget("10.0.3.10"), "admin")
	must(t, err)
	rec = doReq(mux, http.MethodDelete, "/api/bmc/sol/sessions/"+s.View().ID, &adminPrincipal, "")
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), testSecret) || !strings.Contains(rec.Body.String(), "failed to close SOL session") {
		t.Fatalf("delete error = %d: %s", rec.Code, rec.Body.String())
	}
}
func readFrame(t *testing.T, ws *websocket.Conn) (wsFrame, string) {
	t.Helper()
	_ = ws.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, raw, err := ws.ReadMessage()
	if err != nil {
		t.Fatalf("read frame: %v", err)
	}
	var f wsFrame
	must(t, json.Unmarshal(raw, &f))
	return f, string(raw)
}
func dialWS(t *testing.T, url string, header http.Header) *websocket.Conn {
	t.Helper()
	ws, _, err := websocket.DefaultDialer.Dial(url, header)
	if err != nil {
		t.Fatalf("dial %s: %v", url, err)
	}
	return ws
}
func newWSServer(t *testing.T, api *API, wrap func(http.HandlerFunc) http.HandlerFunc) (*httptest.Server, string, *http.ServeMux) {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(auth.WithPrincipal(r.Context(), adminPrincipal))
		next := func(w http.ResponseWriter, rr *http.Request) { mux.ServeHTTP(w, rr) }
		if wrap != nil {
			wrap(next)(w, r)
			return
		}
		next(w, r)
	})
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv, "ws" + strings.TrimPrefix(srv.URL, "http"), mux
}
func TestAPIWebSocketRoundTripAndTeardown(t *testing.T) {
	peers := make(chan net.Conn, 8)
	fs := &fakeStarter{}
	fs.startFn = func(ctx context.Context, spec Target) (io.ReadWriteCloser, error) {
		server, client := net.Pipe()
		peers <- client
		return server, nil
	}
	m := NewManager(fs)
	srv, wsURL, _ := newWSServer(t, NewAPI(m), nil)
	header := http.Header{}
	header.Set("Origin", srv.URL)
	ws := dialWS(t, wsURL+"/ws/bmc/sol", header)
	secret := "ws-secret-pw"
	connect := wsFrame{Type: "connect", Host: "bmc.example.com", Port: 623, Username: "admin", CipherSuite: 3, Password: secret}
	must(t, ws.WriteJSON(connect))
	connected, raw := readFrame(t, ws)
	if connected.Type != "connected" || connected.SessionID == "" || connected.Session == nil ||
		connected.Session.Host != "bmc.example.com" || connected.Session.Port != 623 ||
		connected.Session.Username != "admin" || connected.Session.StartedBy != "admin" {
		t.Fatalf("connected frame = %+v", connected)
	}
	if strings.Contains(raw, secret) || strings.Contains(raw, `"password"`) {
		t.Fatalf("connected frame leaked password: %s", raw)
	}
	peer := <-peers
	must(t, ws.WriteJSON(wsFrame{Type: "data", Data: "ipmi\n"}))
	_ = peer.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 5)
	_, err := io.ReadFull(peer, buf)
	must(t, err)
	if string(buf) != "ipmi\n" {
		t.Fatalf("peer got %q", buf)
	}
	_, err = peer.Write([]byte("boot output"))
	must(t, err)
	outFrame, outRaw := readFrame(t, ws)
	if outFrame.Type != "data" || outFrame.Data != "boot output" || strings.Contains(outRaw, secret) {
		t.Fatalf("data frame = %+v raw=%s", outFrame, outRaw)
	}
	must(t, ws.WriteJSON(wsFrame{Type: "bogus"}))
	if unknown, _ := readFrame(t, ws); unknown.Type != "error" || unknown.Error != "unsupported frame type" {
		t.Fatalf("unknown frame response = %+v", unknown)
	}
	must(t, ws.WriteJSON(wsFrame{Type: "close"}))
	waitFor(t, func() bool {
		_, deacts := fs.counts()
		return len(m.List()) == 0 && deacts == 1
	}, "session was not deactivated after close frame")
	if fs.lastDeactivate().Host != "bmc.example.com" || fs.lastDeactivate().Password != secret {
		t.Fatalf("deactivate target = %+v", fs.lastDeactivate())
	}
	_ = peer.Close()
	_ = ws.Close()
	eofPeers := make(chan net.Conn, 4)
	fs.startFn = func(ctx context.Context, spec Target) (io.ReadWriteCloser, error) {
		server, client := net.Pipe()
		eofPeers <- client
		return server, nil
	}
	ws2 := dialWS(t, wsURL+"/ws/bmc/sol", nil)
	must(t, ws2.WriteJSON(wsFrame{Type: "auth", Host: "10.0.4.1", Username: "admin", Password: secret}))
	if f, _ := readFrame(t, ws2); f.Type != "connected" {
		t.Fatalf("second connected frame = %+v", f)
	}
	peer2 := <-eofPeers
	_ = peer2.Close()
	var exitFrame wsFrame
	waitFor(t, func() bool {
		var f wsFrame
		f, _ = readFrame(t, ws2)
		exitFrame = f
		return f.Type == "exit"
	}, "did not receive exit frame after stream EOF")
	if exitFrame.Error != "console stream ended" {
		t.Fatalf("exit frame = %+v", exitFrame)
	}
	waitFor(t, func() bool {
		_, deacts := fs.counts()
		return len(m.List()) == 0 && deacts == 2
	}, "EOF session was not deactivated")
	_ = ws2.Close()
}
func TestAPIWebSocketConnectErrorsOriginLimitAndCancel(t *testing.T) {
	fs := &fakeStarter{}
	m := NewManager(fs)
	api := NewAPI(m)
	_, wsURL, _ := newWSServer(t, api, nil)
	url := wsURL + "/ws/bmc/sol"
	badOrigin := http.Header{}
	badOrigin.Set("Origin", "http://evil.example")
	if _, resp, err := websocket.DefaultDialer.Dial(url, badOrigin); err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("evil origin dial err=%v resp=%v", err, resp)
	}
	api.CheckOrigin = func(*http.Request) bool { return true }
	ws := dialWS(t, url, badOrigin)
	must(t, ws.WriteMessage(websocket.BinaryMessage, []byte{1, 2, 3}))
	if f, _ := readFrame(t, ws); f.Error != "initial frame must be JSON text" {
		t.Fatalf("binary initial frame response = %+v", f)
	}
	_ = ws.Close()
	api.CheckOrigin = nil
	checkConnectError := func(raw, want string) {
		t.Helper()
		c := dialWS(t, url, nil)
		defer c.Close()
		must(t, c.WriteMessage(websocket.TextMessage, []byte(raw)))
		f, rawResp := readFrame(t, c)
		if f.Type != "error" || f.Error != want || strings.Contains(rawResp, testSecret) {
			t.Fatalf("connect error frame = %+v raw=%s, want %q", f, rawResp, want)
		}
	}
	checkConnectError("{", "invalid connect frame")
	checkConnectError(`{"type":"bogus"}`, "unsupported connect frame type")
	checkConnectError(`{"type":"connect","host":"bad host","username":"admin","password":"`+testSecret+`"}`, "invalid host")
	fs.startFn = func(ctx context.Context, spec Target) (io.ReadWriteCloser, error) {
		return nil, errors.New("start refused for " + spec.Password)
	}
	checkConnectError(`{"type":"connect","host":"10.0.5.1","username":"admin","password":"`+testSecret+`"}`, "could not start SOL session")
	fs.startFn = nil
	for i := 0; i < MaxSessions; i++ {
		_, err := m.Open(context.Background(), validTarget(fmt.Sprintf("10.0.6.%d", i+1)), "admin")
		must(t, err)
	}
	checkConnectError(`{"type":"connect","host":"10.0.5.2","username":"admin","password":"`+testSecret+`"}`, "maximum active SOL sessions reached")
	must(t, m.Shutdown())
	peers := make(chan net.Conn, 4)
	fs2 := &fakeStarter{}
	fs2.startFn = func(ctx context.Context, spec Target) (io.ReadWriteCloser, error) {
		server, client := net.Pipe()
		peers <- client
		return server, nil
	}
	m2 := NewManager(fs2)
	cancelCh := make(chan context.CancelFunc, 1)
	_, wsURL2, _ := newWSServer(t, NewAPI(m2), func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithCancel(r.Context())
			cancelCh <- cancel
			next(w, r.WithContext(ctx))
		}
	})
	ws2 := dialWS(t, wsURL2+"/ws/bmc/sol", nil)
	must(t, ws2.WriteJSON(wsFrame{Type: "connect", Host: "10.0.7.1", Username: "admin", Password: testSecret}))
	if f, _ := readFrame(t, ws2); f.Type != "connected" {
		t.Fatalf("cancel test connected = %+v", f)
	}
	peer := <-peers
	cancel := <-cancelCh
	cancel()
	waitFor(t, func() bool {
		_, deacts := fs2.counts()
		return len(m2.List()) == 0 && deacts == 1
	}, "context cancel did not deactivate session")
	_ = peer.Close()
	_ = ws2.Close()
}
func TestWSReadLimitAndGoroutineCleanup(t *testing.T) {
	peers := make(chan net.Conn, 16)
	fs := &fakeStarter{}
	fs.startFn = func(ctx context.Context, spec Target) (io.ReadWriteCloser, error) {
		server, client := net.Pipe()
		peers <- client
		return server, nil
	}
	m := NewManager(fs)
	srv, wsURL, _ := newWSServer(t, NewAPI(m), nil)
	baseline := runtime.NumGoroutine()
	for i := 0; i < 5; i++ {
		ws := dialWS(t, wsURL+"/ws/bmc/sol", nil)
		must(t, ws.WriteJSON(wsFrame{Type: "connect", Host: fmt.Sprintf("10.0.8.%d", i+1), Username: "admin", Password: testSecret}))
		if f, _ := readFrame(t, ws); f.Type != "connected" {
			t.Fatalf("connect %d = %+v", i, f)
		}
		peer := <-peers
		must(t, ws.WriteJSON(wsFrame{Type: "close"}))
		waitFor(t, func() bool {
			_, deacts := fs.counts()
			return len(m.List()) == 0 && deacts == i+1
		}, "session did not close")
		_ = peer.Close()
		_ = ws.Close()
	}
	waitFor(t, func() bool { return runtime.NumGoroutine() <= baseline+4 }, "goroutines leaked after sequential sessions")
	ws := dialWS(t, wsURL+"/ws/bmc/sol", nil)
	if err := ws.WriteMessage(websocket.TextMessage, bytes.Repeat([]byte("a"), int(wsReadLimit)+1024)); err != nil {
		t.Fatalf("write oversized frame: %v", err)
	}
	var readErr error
	for i := 0; i < 3; i++ {
		_ = ws.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, _, readErr = ws.ReadMessage(); readErr != nil {
			break
		}
	}
	if readErr == nil || (!websocket.IsCloseError(readErr, websocket.CloseMessageTooBig) &&
		!strings.Contains(readErr.Error(), "close") && !strings.Contains(readErr.Error(), "reset") &&
		!strings.Contains(readErr.Error(), "EOF")) {
		t.Fatalf("oversized frame error: %v", readErr)
	}
	if starts, _ := fs.counts(); starts != 5 {
		t.Fatalf("oversized frame started a session: %d", starts)
	}
	_ = ws.Close()
	srv.Close()
}
func TestSameOriginAndPublicError(t *testing.T) {
	cases := []struct {
		host, origin string
		want         bool
	}{
		{"atc.example.com:8080", "", true},
		{"atc.example.com:8080", "https://atc.example.com:9999", true},
		{"127.0.0.1:18090", "http://localhost:5173", true},
		{"[::1]:18090", "http://127.0.0.1:5173", true},
		{"atc.example.com:8080", "https://evil.example", false},
		{"atc.example.com", "://bad", false},
		{"atc.example.com", "http://", false},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "http://"+tc.host+"/ws/bmc/sol", nil)
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		if got := sameOrigin(req); got != tc.want {
			t.Fatalf("sameOrigin(%q, %q) = %v, want %v", tc.host, tc.origin, got, tc.want)
		}
	}
	for _, known := range publicErrors {
		got := publicError(known)
		if got != known.Error() || strings.Contains(got, testSecret) {
			t.Fatalf("publicError(%v) = %q", known, got)
		}
	}
	unknown := publicError(errors.New("driver failed for " + testSecret))
	if unknown != "could not start SOL session" || strings.Contains(unknown, testSecret) {
		t.Fatalf("publicError(unknown) = %q", unknown)
	}
}
