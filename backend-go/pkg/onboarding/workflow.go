package onboarding

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/plugin"
)

const (
	defaultOperationTimeout    = 30 * time.Second
	sshKeyAlreadyPresentMarker = "already-present"
)

type CommandRunner interface {
	Run(ctx context.Context, target Target, cmd string) (CommandResult, error)
}
type NodeRegistrar interface {
	Register(ctx context.Context, req RegisterNodeRequest) (RegisteredNode, error)
}
type WorkflowOptions struct {
	Runner    CommandRunner
	Registrar NodeRegistrar
	Timeout   time.Duration
}

// Workflow orchestrates zero-touch host onboarding with injected seams.
type Workflow struct {
	runner    CommandRunner
	registrar NodeRegistrar
	timeout   time.Duration
}

func NewWorkflow(opts WorkflowOptions) *Workflow {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultOperationTimeout
	}
	return &Workflow{runner: opts.Runner, registrar: opts.Registrar, timeout: timeout}
}
func (w *Workflow) operationTimeout() time.Duration {
	if w == nil || w.timeout <= 0 {
		return defaultOperationTimeout
	}
	return w.timeout
}

// Plan validates req and returns the deterministic ordered onboarding steps.
func (w *Workflow) Plan(req Request) (Plan, error) {
	norm, _, err := validateRequest(req)
	if err != nil {
		return Plan{}, err
	}
	return Plan{
		Target: norm.Target(),
		Steps: []Step{
			{ID: "validate", Title: "Validate request", Description: "Validate the target address, SSH user, port, and SSH public key."},
			{ID: "deploy_ssh_key", Title: "Deploy SSH key", Description: "Install the validated public key in authorized_keys on the target."},
			{ID: "check_prerequisites", Title: "Check prerequisites", Description: "Detect python3, elevation, and package manager; stage missing prerequisites."},
			{ID: "register_host", Title: "Register host", Description: "Register the target host with the inventory store."},
			{ID: "verify_visibility", Title: "Verify visibility", Description: "Confirm the registered host is visible with its connection details."},
		},
	}, nil
}

// DeploySSHKey installs the normalized public key through an idempotent command
// that only ever receives the base64-encoded canonical key line.
func (w *Workflow) DeploySSHKey(ctx context.Context, req Request) (SSHKeyResult, error) {
	norm, fingerprint, err := validateRequest(req)
	if err != nil {
		return SSHKeyResult{}, err
	}
	if w == nil || w.runner == nil {
		return SSHKeyResult{}, fmt.Errorf("%w: command runner is not configured", ErrUnavailable)
	}
	encoded := base64.StdEncoding.EncodeToString([]byte(norm.PublicKey))
	runCtx, cancel := context.WithTimeout(ctx, w.operationTimeout())
	defer cancel()
	res, err := w.runner.Run(runCtx, norm.Target(), buildSSHKeyCommand(encoded))
	if err != nil {
		return SSHKeyResult{}, fmt.Errorf("%w: %v", ErrCommandFailed, err)
	}
	if res.ExitCode != 0 {
		return SSHKeyResult{}, fmt.Errorf("%w: remote command exited with status %d", ErrCommandFailed, res.ExitCode)
	}
	alreadyPresent := strings.Contains(res.Stdout, sshKeyAlreadyPresentMarker)
	return SSHKeyResult{Target: norm.Target(), Fingerprint: fingerprint, Deployed: !alreadyPresent, AlreadyPresent: alreadyPresent}, nil
}
func buildSSHKeyCommand(encoded string) string {
	return `set -eu
umask 077
ssh_dir="$HOME/.ssh"
auth_file="$ssh_dir/authorized_keys"
mkdir -p "$ssh_dir"
chmod 700 "$ssh_dir"
touch "$auth_file"
chmod 600 "$auth_file"
key=$(printf '%s' '` + encoded + `' | base64 -d)
if grep -qxF -- "$key" "$auth_file"; then
  printf 'already-present\n'
else
  printf '%s\n' "$key" >> "$auth_file"
  printf 'appended\n'
fi`
}

// CheckAndStagePrerequisites probes python3, elevation, and package manager and
// compiles staging-only native Ansible TaskSteps for missing prerequisites.
func (w *Workflow) CheckAndStagePrerequisites(ctx context.Context, req Request) (PrerequisitesResult, error) {
	norm, _, err := validateRequest(req)
	if err != nil {
		return PrerequisitesResult{}, err
	}
	if w == nil || w.runner == nil {
		return PrerequisitesResult{}, fmt.Errorf("%w: command runner is not configured", ErrUnavailable)
	}
	runCtx, cancel := context.WithTimeout(ctx, w.operationTimeout())
	defer cancel()
	target := norm.Target()
	python3, err := w.probe(runCtx, target, "python3")
	if err != nil {
		return PrerequisitesResult{}, err
	}
	elevation, err := w.probeFirst(runCtx, target, []string{"run0", "sudo", "doas"})
	if err != nil {
		return PrerequisitesResult{}, err
	}
	if elevation == "" {
		elevation = "none"
	}
	packageManager, err := w.probeFirst(runCtx, target, []string{"bootc", "rpm-ostree", "dnf", "apt", "apk"})
	if err != nil {
		return PrerequisitesResult{}, err
	}
	result := PrerequisitesResult{
		Capabilities: Capabilities{Python3: python3, Elevation: elevation, PackageManager: packageManager},
	}
	if !python3 {
		result.Missing = append(result.Missing, "python3")
		result.Steps = append(result.Steps, packageInstallStep(packageManager, "python3"))
	}
	if elevation == "none" && norm.SSHUser != "root" {
		result.Missing = append(result.Missing, "elevation")
		result.Steps = append(result.Steps, packageInstallStep(packageManager, "sudo"))
	}
	return result, nil
}
func (w *Workflow) probe(ctx context.Context, target Target, binary string) (bool, error) {
	res, err := w.runner.Run(ctx, target, "command -v "+binary)
	if err != nil {
		return false, fmt.Errorf("%w: %s probe failed: %v", ErrCommandFailed, binary, err)
	}
	return res.ExitCode == 0, nil
}
func (w *Workflow) probeFirst(ctx context.Context, target Target, binaries []string) (string, error) {
	for _, binary := range binaries {
		ok, err := w.probe(ctx, target, binary)
		if err != nil {
			return "", err
		}
		if ok {
			return binary, nil
		}
	}
	return "", nil
}
func packageInstallStep(manager, pkg string) plugin.TaskStep {
	module := "ansible.builtin.package"
	params := map[string]any{"name": pkg, "state": "present"}
	switch manager {
	case "apt":
		module = "ansible.builtin.apt"
	case "dnf":
		module = "ansible.builtin.dnf"
	case "apk":
		module = "community.general.apk"
	case "rpm-ostree":
		module = "ansible.builtin.command"
		params = map[string]any{"cmd": "rpm-ostree install --idempotent " + pkg}
	}
	name := "Install prerequisite " + pkg + " via " + module
	if manager != "" {
		name = "Install prerequisite " + pkg + " via " + manager
	}
	return plugin.TaskStep{Name: name, Module: module, Params: params}
}

// RegisterHost registers the validated host through NodeRegistrar.
func (w *Workflow) RegisterHost(ctx context.Context, req Request) (RegisteredNode, error) {
	norm, fingerprint, err := validateRequest(req)
	if err != nil {
		return RegisteredNode{}, err
	}
	if w == nil || w.registrar == nil {
		return RegisteredNode{}, fmt.Errorf("%w: node registrar is not configured", ErrUnavailable)
	}
	runCtx, cancel := context.WithTimeout(ctx, w.operationTimeout())
	defer cancel()
	node, err := w.registrar.Register(runCtx, RegisterNodeRequest{
		Name: norm.Hostname, Address: norm.Address, Port: norm.Port,
		SSHUser: norm.SSHUser, PublicKeyFingerprint: fingerprint,
	})
	if err != nil {
		return RegisteredNode{}, fmt.Errorf("%w: %v", ErrRegistration, err)
	}
	if strings.TrimSpace(node.ID) == "" {
		return RegisteredNode{}, fmt.Errorf("%w: registrar returned an empty node id", ErrRegistration)
	}
	if node.Name == "" {
		node.Name = norm.Hostname
	}
	if node.Address == "" {
		node.Address = norm.Address
	}
	if node.Port == 0 {
		node.Port = norm.Port
	}
	if node.SSHUser == "" {
		node.SSHUser = norm.SSHUser
	}
	node.Registered = true
	return node, nil
}
