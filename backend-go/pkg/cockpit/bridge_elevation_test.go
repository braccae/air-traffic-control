package cockpit

import (
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/ssh"
)

func TestStripLeadingPrivilege(t *testing.T) {
	tests := []struct {
		name string
		cmd  string
		want string
	}{
		{"empty", "", ""},
		{"whitespace only", "   ", ""},
		{"plain", "systemctl status nginx", "systemctl status nginx"},
		{"sudo -n", "sudo -n systemctl restart nginx", "systemctl restart nginx"},
		{"sudo", "sudo systemctl restart nginx", "systemctl restart nginx"},
		{"run0 background", "run0 --background=no systemctl restart nginx", "systemctl restart nginx"},
		{"run0", "run0 systemctl restart nginx", "systemctl restart nginx"},
		{"doas -n", "doas -n systemctl restart nginx", "systemctl restart nginx"},
		{"doas", "doas systemctl restart nginx", "systemctl restart nginx"},
		{"surrounding whitespace", "  sudo -n id -u  ", "id -u"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := StripLeadingPrivilege(tt.cmd); got != tt.want {
				t.Errorf("StripLeadingPrivilege(%q) = %q, want %q", tt.cmd, got, tt.want)
			}
		})
	}
}

func TestWrapElevatedCommand_EmptyCommand(t *testing.T) {
	for _, cmd := range []string{"", "   ", "\n\t"} {
		if got := WrapElevatedCommand(cmd, ElevationSudo, "core"); got != "" {
			t.Errorf("WrapElevatedCommand(%q) = %q, want empty", cmd, got)
		}
	}
}

func TestWrapElevatedCommand_NoneMethodStripsPrivilege(t *testing.T) {
	got := WrapElevatedCommand("sudo -n systemctl restart nginx", ElevationNone, "core")
	want := "systemctl restart nginx"
	if got != want {
		t.Errorf("expected %q, got %q", want, got)
	}
}

func TestWrapElevatedCommand_UnknownMethodReturnsCleanCommand(t *testing.T) {
	got := WrapElevatedCommand("sudo systemctl restart nginx", ElevationMethod("polkit"), "core")
	want := "systemctl restart nginx"
	if got != want {
		t.Errorf("expected %q, got %q", want, got)
	}
}

func TestDetectElevation_RootUserShortCircuits(t *testing.T) {
	runner := &mockSSHRunner{err: errors.New("runner must not be called for root")}
	session := NewBridgeSession(runner, ssh.Config{Host: "192.168.1.150", Port: 22, User: "root"})

	status, err := session.DetectElevation()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if runner.lastCmd != "" {
		t.Errorf("expected no probe commands for root, got %q", runner.lastCmd)
	}
	if status.Method != ElevationNone || !status.Active || !status.CanElevate {
		t.Errorf("expected active root status with ElevationNone, got %+v", status)
	}
	if status.User != "root" || status.Error != "" {
		t.Errorf("unexpected status fields: %+v", status)
	}
	if session.GetElevationMethod() != ElevationNone {
		t.Errorf("expected ElevationNone, got %s", session.GetElevationMethod())
	}
}

func TestDetectElevation_NonZeroProbeOutputFallsThrough(t *testing.T) {
	runner := &mockSSHRunner{
		cmdFunc: func(cmd string) (string, error) {
			switch {
			case strings.Contains(cmd, "run0"):
				return "1000\n", nil
			case strings.Contains(cmd, "sudo"):
				return " 0 \n", nil
			default:
				return "", errors.New("not found")
			}
		},
	}
	session := NewBridgeSession(runner, ssh.Config{Host: "192.168.1.150", Port: 22, User: "core"})

	status, err := session.DetectElevation()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if status.Method != ElevationSudo || !status.Active || !status.CanElevate {
		t.Errorf("expected ElevationSudo active, got %+v", status)
	}
	if status.User != "core" {
		t.Errorf("expected user core, got %q", status.User)
	}
}

func TestDetectElevation_AllProbesNonZero(t *testing.T) {
	runner := &mockSSHRunner{
		cmdFunc: func(cmd string) (string, error) {
			return "1000\n", nil
		},
	}
	session := NewBridgeSession(runner, ssh.Config{Host: "192.168.1.150", Port: 22, User: "guest"})

	status, err := session.DetectElevation()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if status.Method != ElevationNone || status.Active || status.CanElevate {
		t.Errorf("expected inactive ElevationNone, got %+v", status)
	}
	if session.GetElevationMethod() != ElevationNone {
		t.Errorf("expected ElevationNone, got %s", session.GetElevationMethod())
	}
}
