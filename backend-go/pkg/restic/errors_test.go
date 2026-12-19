package restic

import (
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/ssh"
)

func TestListSnapshots_RunnerErrorIsWrapped(t *testing.T) {
	sentinel := errors.New("ssh: connection refused")
	mgr := NewManager(&mockSSHRunner{err: sentinel}, ssh.Config{Host: "192.168.1.150", Port: 22, User: "root"}, "/tank0/restic")

	snaps, err := mgr.ListSnapshots("secret")
	if err == nil {
		t.Fatal("expected an error")
	}
	if snaps != nil {
		t.Errorf("snapshots = %+v, want nil on runner error", snaps)
	}
	if !errors.Is(err, sentinel) {
		t.Errorf("error = %v, want it to wrap %v", err, sentinel)
	}
	if want := "failed to list restic snapshots"; !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q, want it to contain %q", err, want)
	}
}

func TestCreateSnapshot_RunnerErrorIsReturned(t *testing.T) {
	sentinel := errors.New("restic exited with status 1")
	runner := &mockSSHRunner{output: `{"message_type":"error"}`, err: sentinel}
	mgr := NewManager(runner, ssh.Config{Host: "host", Port: 22, User: "root"}, "/srv/restic")

	out, err := mgr.CreateSnapshot("secret", []string{"/etc"}, []string{"gold"})
	if !errors.Is(err, sentinel) {
		t.Errorf("error = %v, want %v", err, sentinel)
	}
	if out != `{"message_type":"error"}` {
		t.Errorf("output = %q, want the runner output preserved", out)
	}
}

func TestIntegrityCheck_RunnerErrorIsReturned(t *testing.T) {
	sentinel := errors.New("repository is damaged")
	mgr := NewManager(&mockSSHRunner{output: "pack file missing", err: sentinel}, ssh.Config{Host: "host", Port: 22, User: "root"}, "/srv/restic")

	out, err := mgr.IntegrityCheck("secret")
	if !errors.Is(err, sentinel) {
		t.Errorf("error = %v, want %v", err, sentinel)
	}
	if out != "pack file missing" {
		t.Errorf("output = %q, want the runner output preserved", out)
	}
}
