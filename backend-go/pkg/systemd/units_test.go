package systemd_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/systemd"
)

// funcRunner answers commands from a function so a test can describe exactly
// the host behaviour it needs (including failures) without touching a real host.
type funcRunner func(cmd string) (string, error)

func (f funcRunner) RunCommand(_ context.Context, cmd string) (string, error) { return f(cmd) }

// errSSHRefused stands in for an unreachable node: the package must surface it
// instead of pretending the host has no units.
var errSSHRefused = errors.New("ssh: connect to host 100.64.0.9 port 22: connection refused")

func TestValidateUnitName(t *testing.T) {
	for _, good := range []string{"sshd", "sshd.service", "getty@tty1.service", "nginx.socket"} {
		if err := systemd.ValidateUnitName(good); err != nil {
			t.Errorf("ValidateUnitName(%q) = %v, want nil", good, err)
		}
	}
	for _, bad := range []string{"", "   ", "sshd.service; reboot", "../etc/passwd", "sshd service"} {
		if err := systemd.ValidateUnitName(bad); err == nil {
			t.Errorf("ValidateUnitName(%q) = nil, want error", bad)
		}
	}
}

func TestListUnitsRequiresRunner(t *testing.T) {
	if _, err := systemd.ListUnits(context.Background(), nil, systemd.ScopeSystem); err == nil {
		t.Fatal("expected error for nil runner")
	}
}

func TestListUnitsPropagatesCommandFailure(t *testing.T) {
	r := funcRunner(func(string) (string, error) {
		return "Failed to connect to bus: No medium found", errSSHRefused
	})
	_, err := systemd.ListUnits(context.Background(), r, systemd.ScopeSystem)
	if err == nil {
		t.Fatal("expected error when systemctl cannot be reached")
	}
	if !strings.Contains(err.Error(), "systemctl list-units failed") || !strings.Contains(err.Error(), "No medium found") {
		t.Fatalf("error must carry the command output, got: %v", err)
	}
}

func TestListUnitsRejectsMalformedJSON(t *testing.T) {
	r := funcRunner(func(string) (string, error) { return `[{"unit": "sshd.service"`, nil })
	_, err := systemd.ListUnits(context.Background(), r, systemd.ScopeSystem)
	if err == nil || !strings.Contains(err.Error(), "failed to parse systemctl list-units JSON") {
		t.Fatalf("expected JSON parse error, got: %v", err)
	}
}

func TestListUnitsTruncatesLongNonJSONOutput(t *testing.T) {
	long := strings.Repeat("sshd.service loaded active running\n", 20)
	r := funcRunner(func(string) (string, error) { return long, nil })
	_, err := systemd.ListUnits(context.Background(), r, systemd.ScopeSystem)
	if err == nil || !strings.Contains(err.Error(), "…") {
		t.Fatalf("expected truncated non-JSON error, got: %v", err)
	}
}

func TestListUnitsToleratesBrokenUnitFileList(t *testing.T) {
	cases := map[string]func(cmd string) (string, error){
		"command fails": func(cmd string) (string, error) {
			if strings.Contains(cmd, "list-unit-files") {
				return "", errSSHRefused
			}
			return sampleListUnits, nil
		},
		"non-JSON output": func(cmd string) (string, error) {
			if strings.Contains(cmd, "list-unit-files") {
				return "sshd.service enabled", nil
			}
			return sampleListUnits, nil
		},
		"malformed JSON": func(cmd string) (string, error) {
			if strings.Contains(cmd, "list-unit-files") {
				return `[{"unit_file":`, nil
			}
			return sampleListUnits, nil
		},
	}
	for name, run := range cases {
		t.Run(name, func(t *testing.T) {
			units, err := systemd.ListUnits(context.Background(), funcRunner(run), systemd.ScopeSystem)
			if err != nil {
				t.Fatalf("ListUnits: %v", err)
			}
			if len(units) != 3 {
				t.Fatalf("expected all 3 units to survive, got %d", len(units))
			}
			for _, u := range units {
				if u.UnitFileState != "" || u.Enabled {
					t.Errorf("%s: unit-file state must be unknown, got %+v", u.Unit, u)
				}
			}
		})
	}
}

func TestListAllScopesSystemFailureIsFatal(t *testing.T) {
	r := funcRunner(func(string) (string, error) { return "", errSSHRefused })
	units, warnings, err := systemd.ListAllScopes(context.Background(), r)
	if err == nil {
		t.Fatal("a failing system manager must fail the whole read")
	}
	if units != nil || warnings != nil {
		t.Fatalf("expected no partial result, got units=%v warnings=%v", units, warnings)
	}
}

func TestListAllScopesAppendsUserUnits(t *testing.T) {
	r := funcRunner(func(cmd string) (string, error) {
		switch {
		case strings.Contains(cmd, "systemctl --user list-units"):
			return `[{"unit":"gpg-agent.service","load":"loaded","active":"active","sub":"running","description":"GnuPG agent"}]`, nil
		case strings.Contains(cmd, "list-units"):
			return `[{"unit":"sshd.service","load":"loaded","active":"active","sub":"running","description":"OpenSSH Daemon"}]`, nil
		default:
			return "[]", nil
		}
	})
	units, warnings, err := systemd.ListAllScopes(context.Background(), r)
	if err != nil {
		t.Fatalf("ListAllScopes: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("expected no warnings, got %v", warnings)
	}
	if len(units) != 2 {
		t.Fatalf("expected system+user units, got %+v", units)
	}
	if units[0].Scope != "system" || units[1].Scope != "user" {
		t.Fatalf("unexpected scopes: %+v", units)
	}
}

func TestShowUnitRequiresRunner(t *testing.T) {
	if _, err := systemd.ShowUnit(context.Background(), nil, systemd.ScopeSystem, "sshd"); err == nil {
		t.Fatal("expected error for nil runner")
	}
}

func TestShowUnitPropagatesCommandFailure(t *testing.T) {
	r := funcRunner(func(string) (string, error) {
		return "Unit sshd.service could not be found.", errSSHRefused
	})
	_, err := systemd.ShowUnit(context.Background(), r, systemd.ScopeSystem, "sshd")
	if err == nil || !strings.Contains(err.Error(), "systemctl show sshd.service failed") || !strings.Contains(err.Error(), "could not be found") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestShowUnitRejectsPropertylessOutput(t *testing.T) {
	for name, out := range map[string]string{
		"empty":     "",
		"blank ids": "Id=\nLoadState=\n",
	} {
		t.Run(name, func(t *testing.T) {
			r := funcRunner(func(string) (string, error) { return out, nil })
			if _, err := systemd.ShowUnit(context.Background(), r, systemd.ScopeSystem, "sshd"); err == nil {
				t.Fatal("expected error when systemd returns no state")
			}
		})
	}
}

func TestShowUnitFallsBackAndSkipsUnparsableNumbers(t *testing.T) {
	out := "Description=no id\n" +
		"LoadState=loaded\n" +
		"ActiveState=inactive\n" +
		"SubState=dead\n" +
		"DropInPaths=   \n" +
		"MainPID=not-a-pid\n" +
		"NRestarts=also-not-a-number\n" +
		"line without an equals sign\n"
	r := funcRunner(func(string) (string, error) { return out, nil })

	state, err := systemd.ShowUnit(context.Background(), r, systemd.ScopeSystem, "sshd")
	if err != nil {
		t.Fatalf("ShowUnit: %v", err)
	}
	if state.Unit != "sshd.service" {
		t.Errorf("Unit should fall back to the requested name, got %q", state.Unit)
	}
	if state.MainPID != 0 || state.NRestarts != 0 {
		t.Errorf("unparsable numbers must stay zero: %+v", state)
	}
	if state.DropInPaths != nil {
		t.Errorf("blank DropInPaths must not produce entries: %v", state.DropInPaths)
	}
}
