package restic

import (
	"testing"

	"air-traffic-control/backend/pkg/ssh"
)

func TestListSnapshots_BuildsQuotedCommand(t *testing.T) {
	runner := &mockSSHRunner{output: `[]`}
	mgr := NewManager(runner, ssh.Config{Host: "192.168.1.150", Port: 22, User: "root"}, "/tank0/it's here")

	if _, err := mgr.ListSnapshots("pa'ss"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	want := `env RESTIC_PASSWORD='pa'\''ss' restic -r '/tank0/it'\''s here' snapshots --json`
	if runner.lastCmd != want {
		t.Errorf("command = %q, want %q", runner.lastCmd, want)
	}
}

func TestCreateSnapshot_BuildsQuotedCommand(t *testing.T) {
	runner := &mockSSHRunner{output: `{"snapshot_id":"abc"}`}
	mgr := NewManager(runner, ssh.Config{Host: "192.168.1.150", Port: 22, User: "root"}, "/tank0/restic")

	if _, err := mgr.CreateSnapshot("sec'ret", []string{"/etc", "/tank0/app data"}, []string{"gold", "daily"}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	want := `env RESTIC_PASSWORD='sec'\''ret' restic -r '/tank0/restic' backup --tag 'gold' --tag 'daily' '/etc' '/tank0/app data' --json`
	if runner.lastCmd != want {
		t.Errorf("command = %q, want %q", runner.lastCmd, want)
	}
}

func TestCreateSnapshot_QuotesTagMetacharactersAndSingleQuotes(t *testing.T) {
	runner := &mockSSHRunner{output: `{"snapshot_id":"def"}`}
	mgr := NewManager(runner, ssh.Config{Host: "host", Port: 22, User: "root"}, "/srv/restic")

	tags := []string{"gold; id", "$(whoami)", "`id`", "| cat /etc/passwd", "o'clock"}
	if _, err := mgr.CreateSnapshot("secret", []string{"/etc"}, tags); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	want := `env RESTIC_PASSWORD='secret' restic -r '/srv/restic' backup --tag 'gold; id' --tag '$(whoami)' --tag '` + "`id`" + `' --tag '| cat /etc/passwd' --tag 'o'\''clock' '/etc' --json`
	if runner.lastCmd != want {
		t.Errorf("command = %q, want %q", runner.lastCmd, want)
	}
}

func TestCreateSnapshot_OmitsEmptyTagAndPathArguments(t *testing.T) {
	runner := &mockSSHRunner{output: `{}`}
	mgr := NewManager(runner, ssh.Config{Host: "host", Port: 22, User: "root"}, "/srv/restic")

	if _, err := mgr.CreateSnapshot("secret", nil, nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	want := `env RESTIC_PASSWORD='secret' restic -r '/srv/restic' backup --json`
	if runner.lastCmd != want {
		t.Errorf("command = %q, want %q", runner.lastCmd, want)
	}
}

func TestIntegrityCheck_BuildsQuotedCommand(t *testing.T) {
	runner := &mockSSHRunner{output: "no errors were found"}
	mgr := NewManager(runner, ssh.Config{Host: "host", Port: 22, User: "root"}, "/srv/rest'ic")

	if _, err := mgr.IntegrityCheck("secret"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	want := `env RESTIC_PASSWORD='secret' restic -r '/srv/rest'\''ic' check`
	if runner.lastCmd != want {
		t.Errorf("command = %q, want %q", runner.lastCmd, want)
	}
}

func TestEscapeSingleQuotes(t *testing.T) {
	cases := map[string]string{
		"plain":      "plain",
		"":           "",
		"it's":       `it'\''s`,
		"'quoted'":   `'\''quoted'\''`,
		"a'b'c":      `a'\''b'\''c`,
		"no quotes!": "no quotes!",
	}
	for in, want := range cases {
		if got := EscapeSingleQuotes(in); got != want {
			t.Errorf("EscapeSingleQuotes(%q) = %q, want %q", in, got, want)
		}
	}
}
