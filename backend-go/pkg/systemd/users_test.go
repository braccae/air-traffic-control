package systemd_test

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/systemd"
)

func TestListUserManagersRequiresRunner(t *testing.T) {
	if _, err := systemd.ListUserManagers(context.Background(), nil); err == nil {
		t.Fatal("expected error for nil runner")
	}
}

func TestListUserManagersParsesRunUserEntries(t *testing.T) {
	out := "1000 developer\n" +
		"1001\n" +
		"1000 duplicate\n" +
		"not-a-uid root\n" +
		"0 root\n" +
		"\n"
	var got string
	r := funcRunner(func(cmd string) (string, error) { got = cmd; return out, nil })

	managers, err := systemd.ListUserManagers(context.Background(), r)
	if err != nil {
		t.Fatalf("ListUserManagers: %v", err)
	}
	if !strings.Contains(got, "/run/user") {
		t.Errorf("command does not scan /run/user: %q", got)
	}
	want := []systemd.UserManager{
		{UID: "0", Name: "root"},
		{UID: "1000", Name: "developer"},
		{UID: "1001", Name: "1001"},
	}
	if len(managers) != len(want) {
		t.Fatalf("got %+v, want %+v", managers, want)
	}
	for i := range want {
		if managers[i] != want[i] {
			t.Errorf("manager[%d] = %+v, want %+v", i, managers[i], want[i])
		}
	}
}

func TestListUserManagersNoSessions(t *testing.T) {
	// A host without /run/user entries prints nothing: that is an empty result,
	// not an error.
	r := funcRunner(func(string) (string, error) { return "", nil })
	managers, err := systemd.ListUserManagers(context.Background(), r)
	if err != nil {
		t.Fatalf("ListUserManagers: %v", err)
	}
	if len(managers) != 0 {
		t.Fatalf("expected no managers, got %+v", managers)
	}
}

func TestListUserManagersPropagatesCommandFailure(t *testing.T) {
	r := funcRunner(func(string) (string, error) { return "permission denied", errSSHRefused })
	_, err := systemd.ListUserManagers(context.Background(), r)
	if err == nil || !strings.Contains(err.Error(), "failed to enumerate user managers") || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestUserRunnerWithoutUIDDelegates(t *testing.T) {
	var got string
	base := funcRunner(func(cmd string) (string, error) { got = cmd; return "same", nil })
	out, err := systemd.UserRunner{Base: base}.RunCommand(context.Background(), "systemctl --user list-units")
	if err != nil || out != "same" {
		t.Fatalf("RunCommand = (%q, %v), want (same, nil)", out, err)
	}
	if got != "systemctl --user list-units" {
		t.Errorf("command was rewritten without a UID: %q", got)
	}
}

func TestUserRunnerPrefixesSelectedUser(t *testing.T) {
	for _, uid := range []string{"1000", " 1000 "} {
		var got string
		base := funcRunner(func(cmd string) (string, error) { got = cmd; return "", nil })
		runner := systemd.UserRunner{Base: base, UID: uid}
		if _, err := runner.RunCommand(context.Background(), "systemctl --user list-units"); err != nil {
			t.Fatalf("RunCommand: %v", err)
		}
		for _, want := range []string{
			`runuser -u "$(id -nu 1000)"`,
			"XDG_RUNTIME_DIR=/run/user/1000",
			"DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("UID %q: command %q missing %q", uid, got, want)
			}
		}
		if !strings.HasSuffix(got, "systemctl --user list-units") {
			t.Errorf("UID %q: original command lost: %q", uid, got)
		}
	}
}

func TestUserRunnerPropagatesBaseError(t *testing.T) {
	base := funcRunner(func(string) (string, error) { return "", errSSHRefused })
	runner := systemd.UserRunner{Base: base, UID: "1000"}
	if _, err := runner.RunCommand(context.Background(), "systemctl --user list-units"); err == nil {
		t.Fatal("expected the base runner error to surface")
	}
}
