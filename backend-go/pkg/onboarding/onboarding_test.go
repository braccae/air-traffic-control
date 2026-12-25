package onboarding

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func newEd25519Key(t *testing.T) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519: %v", err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatalf("ssh.NewPublicKey: %v", err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))
}

func newECDSAKey(t *testing.T) string {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate ecdsa: %v", err)
	}
	sshPub, err := ssh.NewPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatalf("ssh.NewPublicKey: %v", err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))
}

func fingerprintOf(t *testing.T, keyLine string) string {
	t.Helper()
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(keyLine))
	if err != nil {
		t.Fatalf("parse key: %v", err)
	}
	return ssh.FingerprintSHA256(pub)
}

func validRequest(t *testing.T) Request {
	t.Helper()
	return Request{
		Hostname:  "worker-1.example",
		Address:   "192.168.1.20",
		SSHUser:   "core",
		PublicKey: newEd25519Key(t),
	}
}

type runnerCall struct {
	target      Target
	cmd         string
	hasDeadline bool
	deadline    time.Time
}

type fakeRunner struct {
	mu    sync.Mutex
	calls []runnerCall
	fn    func(ctx context.Context, target Target, cmd string) (CommandResult, error)
}

func (f *fakeRunner) Run(ctx context.Context, target Target, cmd string) (CommandResult, error) {
	deadline, ok := ctx.Deadline()
	f.mu.Lock()
	f.calls = append(f.calls, runnerCall{target: target, cmd: cmd, hasDeadline: ok, deadline: deadline})
	f.mu.Unlock()
	if f.fn != nil {
		return f.fn(ctx, target, cmd)
	}
	return CommandResult{}, nil
}

func (f *fakeRunner) snapshot() []runnerCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]runnerCall(nil), f.calls...)
}

type fakeRegistrar struct {
	mu   sync.Mutex
	reqs []RegisterNodeRequest
	fn   func(ctx context.Context, req RegisterNodeRequest) (RegisteredNode, error)
}

func (r *fakeRegistrar) Register(ctx context.Context, req RegisterNodeRequest) (RegisteredNode, error) {
	r.mu.Lock()
	r.reqs = append(r.reqs, req)
	r.mu.Unlock()
	if r.fn != nil {
		return r.fn(ctx, req)
	}
	return RegisteredNode{}, nil
}

func TestValidateRequestAcceptsValidInputs(t *testing.T) {
	ed := newEd25519Key(t)
	ec := newECDSAKey(t)
	cases := []struct {
		name     string
		req      Request
		wantPort int
	}{
		{"ed25519 default port with comment", Request{Hostname: "host-1", Address: "192.168.1.10", SSHUser: "core", PublicKey: ed + " user@host"}, 22},
		{"ecdsa ipv6 custom port", Request{Hostname: "host.example", Address: "fd00::1", Port: 65535, SSHUser: "_admin", PublicKey: ec}, 65535},
		{"hostname address min port", Request{Hostname: "a", Address: "node-1.example", Port: 1, SSHUser: "a", PublicKey: ed}, 1},
		{"max hostname", Request{Hostname: strings.Repeat("a", 253), Address: "127.0.0.1", SSHUser: strings.Repeat("u", 32), PublicKey: ed}, 22},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			norm, err := ValidateRequest(tc.req)
			if err != nil {
				t.Fatalf("ValidateRequest: %v", err)
			}
			if norm.Port != tc.wantPort {
				t.Fatalf("Port = %d, want %d", norm.Port, tc.wantPort)
			}
			fields := strings.Fields(tc.req.PublicKey)
			wantKey := fields[0] + " " + fields[1]
			if norm.PublicKey != wantKey {
				t.Fatalf("canonical key = %q, want %q", norm.PublicKey, wantKey)
			}
			if strings.Contains(norm.PublicKey, "user@host") {
				t.Fatal("comment was not stripped from canonical key")
			}
			if got := norm.Target(); got.Hostname != tc.req.Hostname || got.Address != tc.req.Address || got.Port != tc.wantPort || got.SSHUser != tc.req.SSHUser {
				t.Fatalf("Target = %+v", got)
			}
		})
	}
}

func TestValidateRequestRejectsInvalidInputsWithoutEcho(t *testing.T) {
	ed := newEd25519Key(t)
	ec := newECDSAKey(t)
	secret := strings.Fields(ed)[1]
	base := func() Request {
		return Request{Hostname: "host-1", Address: "10.0.0.1", SSHUser: "core", PublicKey: ed}
	}
	cases := []struct {
		name   string
		mutate func(*Request)
		marker string
	}{
		{"empty hostname", func(r *Request) { r.Hostname = "" }, ""},
		{"hostname leading dash", func(r *Request) { r.Hostname = "-badhost" }, "-badhost"},
		{"hostname bad char", func(r *Request) { r.Hostname = "SECRET_HOST!" }, "SECRET_HOST!"},
		{"hostname too long", func(r *Request) { r.Hostname = strings.Repeat("a", 254) }, ""},
		{"empty address", func(r *Request) { r.Address = "" }, ""},
		{"address invalid", func(r *Request) { r.Address = "SECRET ADDRESS" }, "SECRET ADDRESS"},
		{"address too long", func(r *Request) { r.Address = strings.Repeat("b", 254) }, ""},
		{"port negative", func(r *Request) { r.Port = -1 }, ""},
		{"port too high", func(r *Request) { r.Port = 65536 }, ""},
		{"empty ssh user", func(r *Request) { r.SSHUser = "" }, ""},
		{"uppercase ssh user", func(r *Request) { r.SSHUser = "SECRETUSER" }, "SECRETUSER"},
		{"ssh user too long", func(r *Request) { r.SSHUser = strings.Repeat("u", 33) }, ""},
		{"ssh user starts with digit", func(r *Request) { r.SSHUser = "0user" }, "0user"},
		{"empty public key", func(r *Request) { r.PublicKey = "" }, ""},
		{"garbage public key", func(r *Request) { r.PublicKey = "not-a-key SECRET_MARKER" }, "SECRET_MARKER"},
		{"key options rejected", func(r *Request) { r.PublicKey = `from="1.2.3.4",no-pty ` + ed }, `from="1.2.3.4"`},
		{"trailing extra key rejected", func(r *Request) { r.PublicKey = ed + "\n" + ec }, secret},
		{"trailing command rejected", func(r *Request) { r.PublicKey = ed + "\nrm -rf /" }, "rm -rf /"},
		{"trailing newline rejected", func(r *Request) { r.PublicKey = ed + "\n" }, ""},
		{"carriage return rejected", func(r *Request) { r.PublicKey = ed + "\r" }, ""},
		{"nul rejected", func(r *Request) { r.PublicKey = ed + "\x00" }, ""},
		{"tab rejected", func(r *Request) { r.PublicKey = strings.Replace(ed, " ", "\t", 1) }, ""},
		{"del rejected", func(r *Request) { r.PublicKey = ed + "\x7f" }, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := base()
			tc.mutate(&req)
			_, err := ValidateRequest(req)
			if !errors.Is(err, ErrValidation) {
				t.Fatalf("error = %v, want ErrValidation", err)
			}
			msg := err.Error()
			if strings.Contains(msg, secret) || strings.Contains(msg, "SECRET") || strings.Contains(msg, "rm -rf") {
				t.Fatalf("validation error echoed sensitive input: %q", msg)
			}
			if tc.marker != "" && strings.Contains(msg, tc.marker) {
				t.Fatalf("validation error echoed marker %q: %q", tc.marker, msg)
			}
		})
	}
}

func TestPlanReturnsDeterministicOrderedSteps(t *testing.T) {
	req := validRequest(t)
	wf := NewWorkflow(WorkflowOptions{})
	plan, err := wf.Plan(req)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	wantIDs := []string{"validate", "deploy_ssh_key", "check_prerequisites", "register_host", "verify_visibility"}
	if len(plan.Steps) != len(wantIDs) {
		t.Fatalf("steps = %d, want %d", len(plan.Steps), len(wantIDs))
	}
	for i, id := range wantIDs {
		if plan.Steps[i].ID != id {
			t.Fatalf("step[%d].ID = %q, want %q", i, plan.Steps[i].ID, id)
		}
		if plan.Steps[i].Title == "" || plan.Steps[i].Description == "" {
			t.Fatalf("step %q missing title/description", id)
		}
	}
	if plan.Target.Port != DefaultSSHPort || plan.Target.Address != req.Address {
		t.Fatalf("target = %+v", plan.Target)
	}
	plan2, err := wf.Plan(req)
	if err != nil {
		t.Fatalf("Plan second call: %v", err)
	}
	if !reflect.DeepEqual(plan, plan2) {
		t.Fatalf("Plan is not deterministic:\n%+v\n%+v", plan, plan2)
	}
	if _, err := wf.Plan(Request{}); !errors.Is(err, ErrValidation) {
		t.Fatalf("invalid Plan error = %v, want ErrValidation", err)
	}
}

func TestDeploySSHKeyBase64OnlyAndIdempotent(t *testing.T) {
	req := validRequest(t)
	key := req.PublicKey
	keyBlob := strings.Fields(key)[1]
	var appendedCalls int
	runner := &fakeRunner{fn: func(ctx context.Context, target Target, cmd string) (CommandResult, error) {
		appendedCalls++
		if appendedCalls == 1 {
			return CommandResult{Stdout: "appended\n"}, nil
		}
		return CommandResult{Stdout: "already-present\n"}, nil
	}}
	wf := NewWorkflow(WorkflowOptions{Runner: runner, Timeout: 5 * time.Second})

	res, err := wf.DeploySSHKey(context.Background(), req)
	if err != nil {
		t.Fatalf("DeploySSHKey: %v", err)
	}
	if !res.Deployed || res.AlreadyPresent {
		t.Fatalf("first deploy result = %+v", res)
	}
	if res.Fingerprint != fingerprintOf(t, key) {
		t.Fatalf("fingerprint = %q, want %q", res.Fingerprint, fingerprintOf(t, key))
	}
	calls := runner.snapshot()
	if len(calls) != 1 {
		t.Fatalf("runner calls = %d, want 1", len(calls))
	}
	call := calls[0]
	if call.target != res.Target || call.target.Port != 22 || call.target.SSHUser != "core" {
		t.Fatalf("runner target = %+v, result target = %+v", call.target, res.Target)
	}
	if !call.hasDeadline || call.deadline.After(time.Now().Add(6*time.Second)) {
		t.Fatalf("bounded deadline missing or too far: %v", call.deadline)
	}
	cmd := call.cmd
	if strings.Contains(cmd, key) || strings.Contains(cmd, keyBlob) {
		t.Fatalf("raw SSH key leaked into command: %q", cmd)
	}
	for _, want := range []string{"mkdir -p \"$ssh_dir\"", "chmod 700 \"$ssh_dir\"", "chmod 600 \"$auth_file\"", "authorized_keys", "base64 -d", "grep -qxF -- \"$key\" \"$auth_file\"", ">> \"$auth_file\""} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("command missing %q:\n%s", want, cmd)
		}
	}
	start := strings.Index(cmd, "printf '%s' '")
	end := strings.Index(cmd, "' | base64 -d)")
	if start < 0 || end < 0 || end <= start {
		t.Fatalf("could not find base64 payload in command:\n%s", cmd)
	}
	encoded := cmd[start+len("printf '%s' '") : end]
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("payload is not base64: %v", err)
	}
	if string(decoded) != key {
		t.Fatalf("decoded payload = %q, want %q", string(decoded), key)
	}

	second, err := wf.DeploySSHKey(context.Background(), req)
	if err != nil {
		t.Fatalf("second DeploySSHKey: %v", err)
	}
	if second.Deployed || !second.AlreadyPresent {
		t.Fatalf("second deploy result = %+v", second)
	}
}

func TestDeploySSHKeyErrors(t *testing.T) {
	req := validRequest(t)
	if _, err := NewWorkflow(WorkflowOptions{}).DeploySSHKey(context.Background(), Request{}); !errors.Is(err, ErrValidation) {
		t.Fatalf("invalid error = %v, want ErrValidation", err)
	}
	if _, err := NewWorkflow(WorkflowOptions{}).DeploySSHKey(context.Background(), req); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("nil runner error = %v, want ErrUnavailable", err)
	}
	runner := &fakeRunner{fn: func(ctx context.Context, target Target, cmd string) (CommandResult, error) {
		return CommandResult{}, errors.New("transport SECRET_RUNNER")
	}}
	if _, err := NewWorkflow(WorkflowOptions{Runner: runner}).DeploySSHKey(context.Background(), req); !errors.Is(err, ErrCommandFailed) {
		t.Fatalf("runner error = %v, want ErrCommandFailed", err)
	}
	runner.fn = func(ctx context.Context, target Target, cmd string) (CommandResult, error) {
		return CommandResult{ExitCode: 7, Stderr: "boom"}, nil
	}
	if _, err := NewWorkflow(WorkflowOptions{Runner: runner}).DeploySSHKey(context.Background(), req); !errors.Is(err, ErrCommandFailed) {
		t.Fatalf("nonzero exit error = %v, want ErrCommandFailed", err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	runner.fn = func(ctx context.Context, target Target, cmd string) (CommandResult, error) {
		return CommandResult{}, ctx.Err()
	}
	if _, err := NewWorkflow(WorkflowOptions{Runner: runner, Timeout: time.Second}).DeploySSHKey(canceled, req); !errors.Is(err, ErrCommandFailed) {
		t.Fatalf("canceled ctx error = %v, want ErrCommandFailed", err)
	}
	var nilWF *Workflow
	if _, err := nilWF.DeploySSHKey(context.Background(), req); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("nil workflow error = %v, want ErrUnavailable", err)
	}
}

type stepWant struct {
	module string
	name   string
	cmd    string
}

func TestCheckAndStagePrerequisitesDetectionAndStaging(t *testing.T) {
	type testCase struct {
		name        string
		python3     bool
		have        map[string]bool
		sshUser     string
		wantCaps    Capabilities
		wantMissing []string
		wantSteps   []stepWant
	}
	cases := []testCase{
		{
			name:        "dnf sudo python3 missing",
			have:        map[string]bool{"sudo": true, "dnf": true},
			wantCaps:    Capabilities{Python3: false, Elevation: "sudo", PackageManager: "dnf"},
			wantMissing: []string{"python3"},
			wantSteps:   []stepWant{{module: "ansible.builtin.dnf", name: "python3"}},
		},
		{
			name:        "apt no elevation python3 present",
			python3:     true,
			have:        map[string]bool{"apt": true},
			wantCaps:    Capabilities{Python3: true, Elevation: "none", PackageManager: "apt"},
			wantMissing: []string{"elevation"},
			wantSteps:   []stepWant{{module: "ansible.builtin.apt", name: "sudo"}},
		},
		{
			name:        "apk no elevation both missing",
			have:        map[string]bool{"apk": true},
			wantCaps:    Capabilities{Python3: false, Elevation: "none", PackageManager: "apk"},
			wantMissing: []string{"python3", "elevation"},
			wantSteps: []stepWant{
				{module: "community.general.apk", name: "python3"},
				{module: "community.general.apk", name: "sudo"},
			},
		},
		{
			name:        "rpm-ostree run0",
			have:        map[string]bool{"run0": true, "rpm-ostree": true},
			wantCaps:    Capabilities{Python3: false, Elevation: "run0", PackageManager: "rpm-ostree"},
			wantMissing: []string{"python3"},
			wantSteps:   []stepWant{{module: "ansible.builtin.command", cmd: "rpm-ostree install --idempotent python3"}},
		},
		{
			name:        "bootc root skips elevation fallback package",
			have:        map[string]bool{"bootc": true},
			sshUser:     "root",
			wantCaps:    Capabilities{Python3: false, Elevation: "none", PackageManager: "bootc"},
			wantMissing: []string{"python3"},
			wantSteps:   []stepWant{{module: "ansible.builtin.package", name: "python3"}},
		},
		{
			name:        "no package manager fallback",
			have:        map[string]bool{"sudo": true},
			wantCaps:    Capabilities{Python3: false, Elevation: "sudo", PackageManager: ""},
			wantMissing: []string{"python3"},
			wantSteps:   []stepWant{{module: "ansible.builtin.package", name: "python3"}},
		},
		{
			name:    "all present precedence run0 bootc",
			python3: true,
			have: map[string]bool{
				"run0": true, "sudo": true, "doas": true,
				"bootc": true, "rpm-ostree": true, "dnf": true, "apt": true, "apk": true,
			},
			wantCaps:    Capabilities{Python3: true, Elevation: "run0", PackageManager: "bootc"},
			wantMissing: nil,
			wantSteps:   nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{fn: func(ctx context.Context, target Target, cmd string) (CommandResult, error) {
				if _, ok := ctx.Deadline(); !ok {
					t.Errorf("probe %q has no deadline", cmd)
				}
				if !strings.HasPrefix(cmd, "command -v ") {
					t.Errorf("unexpected non-probe command executed: %q", cmd)
				}
				binary := strings.TrimPrefix(cmd, "command -v ")
				if binary == "python3" && tc.python3 {
					return CommandResult{ExitCode: 0}, nil
				}
				if tc.have[binary] {
					return CommandResult{ExitCode: 0}, nil
				}
				return CommandResult{ExitCode: 1}, nil
			}}
			req := validRequest(t)
			if tc.sshUser != "" {
				req.SSHUser = tc.sshUser
			}
			res, err := NewWorkflow(WorkflowOptions{Runner: runner}).CheckAndStagePrerequisites(context.Background(), req)
			if err != nil {
				t.Fatalf("CheckAndStagePrerequisites: %v", err)
			}
			if res.Capabilities != tc.wantCaps {
				t.Fatalf("capabilities = %+v, want %+v", res.Capabilities, tc.wantCaps)
			}
			if !reflect.DeepEqual(res.Missing, tc.wantMissing) {
				t.Fatalf("missing = %#v, want %#v", res.Missing, tc.wantMissing)
			}
			if len(res.Steps) != len(tc.wantSteps) {
				t.Fatalf("steps = %#v, want %#v", res.Steps, tc.wantSteps)
			}
			for i, want := range tc.wantSteps {
				step := res.Steps[i]
				if step.Module != want.module {
					t.Fatalf("step[%d].Module = %q, want %q", i, step.Module, want.module)
				}
				if step.Module == "ansible.builtin.shell" {
					t.Fatalf("step[%d] uses shell module", i)
				}
				if strings.Contains(strings.ToLower(step.Name), "sh -c") {
					t.Fatalf("step[%d] name contains sh -c: %q", i, step.Name)
				}
				if want.cmd != "" {
					if step.Params["cmd"] != want.cmd {
						t.Fatalf("step[%d].Params[cmd] = %v, want %q", i, step.Params["cmd"], want.cmd)
					}
					if strings.Contains(step.Params["cmd"].(string), "sh -c") {
						t.Fatalf("step[%d] cmd contains sh -c", i)
					}
				} else {
					if step.Params["name"] != want.name || step.Params["state"] != "present" {
						t.Fatalf("step[%d].Params = %#v", i, step.Params)
					}
				}
			}
			for _, call := range runner.snapshot() {
				if !strings.HasPrefix(call.cmd, "command -v ") {
					t.Fatalf("non-probe runner command: %q", call.cmd)
				}
			}
		})
	}
}

func TestCheckAndStagePrerequisitesErrors(t *testing.T) {
	req := validRequest(t)
	if _, err := NewWorkflow(WorkflowOptions{}).CheckAndStagePrerequisites(context.Background(), Request{}); !errors.Is(err, ErrValidation) {
		t.Fatalf("invalid error = %v, want ErrValidation", err)
	}
	if _, err := NewWorkflow(WorkflowOptions{}).CheckAndStagePrerequisites(context.Background(), req); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("nil runner error = %v, want ErrUnavailable", err)
	}
	runner := &fakeRunner{fn: func(ctx context.Context, target Target, cmd string) (CommandResult, error) {
		return CommandResult{}, errors.New("probe failed")
	}}
	if _, err := NewWorkflow(WorkflowOptions{Runner: runner}).CheckAndStagePrerequisites(context.Background(), req); !errors.Is(err, ErrCommandFailed) {
		t.Fatalf("python probe error = %v, want ErrCommandFailed", err)
	}
	runner.fn = func(ctx context.Context, target Target, cmd string) (CommandResult, error) {
		if strings.HasSuffix(cmd, "python3") {
			return CommandResult{ExitCode: 0}, nil
		}
		return CommandResult{}, errors.New("probe failed")
	}
	if _, err := NewWorkflow(WorkflowOptions{Runner: runner}).CheckAndStagePrerequisites(context.Background(), req); !errors.Is(err, ErrCommandFailed) {
		t.Fatalf("elevation probe error = %v, want ErrCommandFailed", err)
	}
	runner.fn = func(ctx context.Context, target Target, cmd string) (CommandResult, error) {
		if strings.HasSuffix(cmd, "python3") || strings.HasSuffix(cmd, "run0") {
			return CommandResult{ExitCode: 0}, nil
		}
		return CommandResult{}, errors.New("probe failed")
	}
	if _, err := NewWorkflow(WorkflowOptions{Runner: runner}).CheckAndStagePrerequisites(context.Background(), req); !errors.Is(err, ErrCommandFailed) {
		t.Fatalf("package probe error = %v, want ErrCommandFailed", err)
	}
}

func TestRegisterHost(t *testing.T) {
	req := validRequest(t)
	reg := &fakeRegistrar{fn: func(ctx context.Context, in RegisterNodeRequest) (RegisteredNode, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("registrar context has no deadline")
		}
		if in.Name != req.Hostname || in.Address != req.Address || in.Port != 22 || in.SSHUser != req.SSHUser {
			t.Errorf("registrar request = %+v", in)
		}
		if in.PublicKeyFingerprint != fingerprintOf(t, req.PublicKey) {
			t.Errorf("fingerprint = %q", in.PublicKeyFingerprint)
		}
		return RegisteredNode{ID: "node-1"}, nil
	}}
	node, err := NewWorkflow(WorkflowOptions{Registrar: reg, Timeout: time.Second}).RegisterHost(context.Background(), req)
	if err != nil {
		t.Fatalf("RegisterHost: %v", err)
	}
	if node.ID != "node-1" || node.Name != req.Hostname || node.Address != req.Address || node.Port != 22 || node.SSHUser != req.SSHUser || !node.Registered {
		t.Fatalf("visibility summary = %+v", node)
	}
	if len(reg.reqs) != 1 {
		t.Fatalf("registrar calls = %d, want 1", len(reg.reqs))
	}

	reg.fn = func(ctx context.Context, in RegisterNodeRequest) (RegisteredNode, error) {
		return RegisteredNode{ID: "node-2", Name: "custom", Address: "10.1.1.1", Port: 2222, SSHUser: "root", Registered: false}, nil
	}
	node2, err := NewWorkflow(WorkflowOptions{Registrar: reg}).RegisterHost(context.Background(), req)
	if err != nil {
		t.Fatalf("RegisterHost second: %v", err)
	}
	if node2.ID != "node-2" || node2.Name != "custom" || node2.Address != "10.1.1.1" || node2.Port != 2222 || node2.SSHUser != "root" || !node2.Registered {
		t.Fatalf("second visibility summary = %+v", node2)
	}
}

func TestRegisterHostErrors(t *testing.T) {
	req := validRequest(t)
	if _, err := NewWorkflow(WorkflowOptions{}).RegisterHost(context.Background(), Request{}); !errors.Is(err, ErrValidation) {
		t.Fatalf("invalid error = %v, want ErrValidation", err)
	}
	if _, err := NewWorkflow(WorkflowOptions{}).RegisterHost(context.Background(), req); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("nil registrar error = %v, want ErrUnavailable", err)
	}
	reg := &fakeRegistrar{fn: func(ctx context.Context, in RegisterNodeRequest) (RegisteredNode, error) {
		return RegisteredNode{}, errors.New("store down")
	}}
	if _, err := NewWorkflow(WorkflowOptions{Registrar: reg}).RegisterHost(context.Background(), req); !errors.Is(err, ErrRegistration) {
		t.Fatalf("registrar error = %v, want ErrRegistration", err)
	}
	reg.fn = func(ctx context.Context, in RegisterNodeRequest) (RegisteredNode, error) {
		return RegisteredNode{ID: "   "}, nil
	}
	if _, err := NewWorkflow(WorkflowOptions{Registrar: reg}).RegisterHost(context.Background(), req); !errors.Is(err, ErrRegistration) {
		t.Fatalf("empty id error = %v, want ErrRegistration", err)
	}
	var nilWF *Workflow
	if _, err := nilWF.RegisterHost(context.Background(), req); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("nil workflow error = %v, want ErrUnavailable", err)
	}
}

func newAPIMux(wf *Workflow) *http.ServeMux {
	mux := http.NewServeMux()
	NewAPI(wf).Register(mux)
	return mux
}

func doRequest(mux http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func requestJSON(t *testing.T, req Request) string {
	t.Helper()
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	return string(raw)
}

func decodeJSON(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return out
}

func TestAPIPlanStatusesAndStrictDecoding(t *testing.T) {
	req := validRequest(t)
	mux := newAPIMux(nil)

	rec := doRequest(mux, http.MethodGet, "/api/onboarding/plan", "")
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET status=%d Allow=%q", rec.Code, rec.Header().Get("Allow"))
	}
	if body := decodeJSON(t, rec); body["success"] != false || body["error"] == "" {
		t.Fatalf("GET body = %v", body)
	}

	rec = doRequest(mux, http.MethodPost, "/api/onboarding/plan", requestJSON(t, req))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST plan status = %d body = %s", rec.Code, rec.Body.String())
	}
	body := decodeJSON(t, rec)
	if body["success"] != true {
		t.Fatalf("plan success = %v", body["success"])
	}
	steps, ok := body["steps"].([]any)
	if !ok || len(steps) != 5 {
		t.Fatalf("plan steps = %#v", body["steps"])
	}

	for _, tc := range []struct {
		name string
		body string
	}{
		{"malformed json", "{"},
		{"unknown field", `{"hostname":"h","address":"10.0.0.1","sshUser":"core","publicKey":"x","extra":true}`},
		{"trailing junk", requestJSON(t, req) + `{"trailing":true}`},
		{"oversized body", `{"hostname":"h","address":"10.0.0.1","sshUser":"core","publicKey":"` + strings.Repeat("A", 17<<10) + `"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := doRequest(mux, http.MethodPost, "/api/onboarding/plan", tc.body)
			want := http.StatusBadRequest
			if tc.name == "oversized body" {
				want = http.StatusRequestEntityTooLarge
			}
			if rec.Code != want {
				t.Fatalf("status = %d, want %d body=%s", rec.Code, want, rec.Body.String())
			}
			body := decodeJSON(t, rec)
			if body["success"] != false {
				t.Fatalf("body = %v", body)
			}
		})
	}

	bad := req
	bad.PublicKey = "SECRET_PUBLIC_KEY_MARKER"
	rec = doRequest(mux, http.MethodPost, "/api/onboarding/plan", requestJSON(t, bad))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid key status = %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "SECRET_PUBLIC_KEY_MARKER") {
		t.Fatalf("error echoed public key: %s", rec.Body.String())
	}
	bad = req
	bad.SSHUser = "BAD_USER_MARKER"
	rec = doRequest(mux, http.MethodPost, "/api/onboarding/plan", requestJSON(t, bad))
	if rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), "BAD_USER_MARKER") {
		t.Fatalf("invalid sshUser status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAPISSHKeyStatuses(t *testing.T) {
	req := validRequest(t)

	mux := newAPIMux(nil)
	rec := doRequest(mux, http.MethodPost, "/api/onboarding/ssh-key", requestJSON(t, req))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil runner status = %d body=%s", rec.Code, rec.Body.String())
	}

	runner := &fakeRunner{fn: func(ctx context.Context, target Target, cmd string) (CommandResult, error) {
		return CommandResult{Stdout: "appended\n"}, nil
	}}
	mux = newAPIMux(NewWorkflow(WorkflowOptions{Runner: runner}))
	rec = doRequest(mux, http.MethodPost, "/api/onboarding/ssh-key", requestJSON(t, req))
	if rec.Code != http.StatusOK {
		t.Fatalf("ssh-key status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeJSON(t, rec)
	if body["success"] != true || body["deployed"] != true || body["alreadyPresent"] != false || body["fingerprint"] == "" || body["registered"] != nil {
		t.Fatalf("ssh-key body = %v", body)
	}
	target, ok := body["target"].(map[string]any)
	if !ok || target["address"] != req.Address || target["port"] != float64(22) || target["sshUser"] != req.SSHUser {
		t.Fatalf("ssh-key target = %#v", body["target"])
	}

	runner.fn = func(ctx context.Context, target Target, cmd string) (CommandResult, error) {
		return CommandResult{}, errors.New("SECRET_RUNNER_MARKER")
	}
	rec = doRequest(mux, http.MethodPost, "/api/onboarding/ssh-key", requestJSON(t, req))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("runner error status = %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "SECRET_RUNNER_MARKER") {
		t.Fatalf("error echoed runner error: %s", rec.Body.String())
	}

	bad := req
	bad.PublicKey = "SECRET_KEY_MARKER"
	rec = doRequest(mux, http.MethodPost, "/api/onboarding/ssh-key", requestJSON(t, bad))
	if rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), "SECRET_KEY_MARKER") {
		t.Fatalf("bad key status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAPIPrerequisitesStatuses(t *testing.T) {
	req := validRequest(t)

	mux := newAPIMux(nil)
	rec := doRequest(mux, http.MethodPost, "/api/onboarding/prerequisites", requestJSON(t, req))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil runner status = %d body=%s", rec.Code, rec.Body.String())
	}

	runner := &fakeRunner{fn: func(ctx context.Context, target Target, cmd string) (CommandResult, error) {
		return CommandResult{ExitCode: 1}, nil
	}}
	mux = newAPIMux(NewWorkflow(WorkflowOptions{Runner: runner}))
	rec = doRequest(mux, http.MethodPost, "/api/onboarding/prerequisites", requestJSON(t, req))
	if rec.Code != http.StatusOK {
		t.Fatalf("prerequisites status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeJSON(t, rec)
	if body["success"] != true {
		t.Fatalf("prerequisites body = %v", body)
	}
	caps, ok := body["capabilities"].(map[string]any)
	if !ok || caps["python3"] != false || caps["elevation"] != "none" || caps["packageManager"] != "" {
		t.Fatalf("capabilities = %#v", body["capabilities"])
	}
	steps, ok := body["steps"].([]any)
	if !ok || len(steps) != 2 {
		t.Fatalf("steps = %#v", body["steps"])
	}
	missing, ok := body["missing"].([]any)
	if !ok || len(missing) != 2 || missing[0] != "python3" || missing[1] != "elevation" {
		t.Fatalf("missing = %#v", body["missing"])
	}

	runner.fn = func(ctx context.Context, target Target, cmd string) (CommandResult, error) {
		return CommandResult{}, errors.New("probe down")
	}
	rec = doRequest(mux, http.MethodPost, "/api/onboarding/prerequisites", requestJSON(t, req))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("runner error status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAPIRegisterStatuses(t *testing.T) {
	req := validRequest(t)

	mux := newAPIMux(nil)
	rec := doRequest(mux, http.MethodPost, "/api/onboarding/register", requestJSON(t, req))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil registrar status = %d body=%s", rec.Code, rec.Body.String())
	}

	reg := &fakeRegistrar{fn: func(ctx context.Context, in RegisterNodeRequest) (RegisteredNode, error) {
		return RegisteredNode{ID: "node-9"}, nil
	}}
	mux = newAPIMux(NewWorkflow(WorkflowOptions{Registrar: reg}))
	rec = doRequest(mux, http.MethodPost, "/api/onboarding/register", requestJSON(t, req))
	if rec.Code != http.StatusOK {
		t.Fatalf("register status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeJSON(t, rec)
	if body["success"] != true || body["id"] != "node-9" || body["name"] != req.Hostname || body["address"] != req.Address || body["port"] != float64(22) || body["sshUser"] != req.SSHUser || body["registered"] != true {
		t.Fatalf("register body = %v", body)
	}

	reg.fn = func(ctx context.Context, in RegisterNodeRequest) (RegisteredNode, error) {
		return RegisteredNode{}, errors.New("SECRET_REGISTRAR_MARKER")
	}
	rec = doRequest(mux, http.MethodPost, "/api/onboarding/register", requestJSON(t, req))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("registrar error status = %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "SECRET_REGISTRAR_MARKER") {
		t.Fatalf("error echoed registrar error: %s", rec.Body.String())
	}

	rec = doRequest(mux, http.MethodPost, "/api/onboarding/register", `{"unknown":true}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field status = %d", rec.Code)
	}

	rec = doRequest(mux, http.MethodPost, "/api/onboarding/unknown", requestJSON(t, req))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown route status = %d", rec.Code)
	}
}

func TestAPIZeroValueAndNilSafety(t *testing.T) {
	req := validRequest(t)
	var nilAPI *API
	nilAPI.Register(http.NewServeMux())
	var nilMux *http.ServeMux
	NewAPI(nil).Register(nilMux)

	mux := http.NewServeMux()
	(&API{}).Register(mux)
	rec := doRequest(mux, http.MethodPost, "/api/onboarding/plan", requestJSON(t, req))
	if rec.Code != http.StatusOK {
		t.Fatalf("zero API plan status = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = doRequest(mux, http.MethodPost, "/api/onboarding/ssh-key", requestJSON(t, req))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("zero API ssh-key status = %d", rec.Code)
	}
	rec = doRequest(mux, http.MethodPost, "/api/onboarding/register", requestJSON(t, req))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("zero API register status = %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	writeWorkflowError(rec, errors.New("unexpected"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("default workflow error status = %d", rec.Code)
	}

	var nilWF *Workflow
	if _, err := nilWF.Plan(req); err != nil {
		t.Fatalf("nil Workflow Plan: %v", err)
	}
	if got := nilWF.operationTimeout(); got != defaultOperationTimeout {
		t.Fatalf("nil operationTimeout = %v", got)
	}
}
