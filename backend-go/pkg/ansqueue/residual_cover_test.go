package ansqueue

// Residual coverage for pkg/ansqueue.
//
// The reachable arms left after the 2026-12-20 wave are pinned here; every
// other uncovered statement is a ceiling, listed with the condition that
// guards it and why no input can reach it. The ceilings are the same ones
// documented in the earlier coverage work (PR #150), re-derived from a fresh
// -race -count=1 profile rather than copied.
//
//	compiler.go:55  jsonQuote's marshal-error fallback. jsonQuote only ever
//	  receives a string, and encoding/json cannot fail on a string (invalid
//	  UTF-8 is replaced, not rejected).
//	compiler.go:103 resolveNodeConnection's empty-route fallback.
//	  resolveConnectionRoute ends in firstNonEmpty(..., "localhost"), so the
//	  primary it returns is never empty.
//	compiler.go:387 IsSystemTailscaledActive's false return. The probe stats
//	  real /run sockets; this host runs tailscaled, so only the true arm is
//	  hit. TestIsSystemTailscaledActiveMatchesSocketProbe covers whichever
//	  branch the host has, and the socket paths cannot be faked without
//	  touching the host.
//	compiler.go:554 GenerateTaskInventory's marshal error. The document is a
//	  struct of strings and ints, which encoding/json always encodes.
//	compiler.go:558 GenerateTaskInventory's json.Indent error. It re-indents
//	  the valid JSON just produced by the encoder.
//	forwarder.go:52 startLoopbackForwarder's non-TCP address assertion.
//	  net.Listen("tcp", ...) always returns a *net.TCPAddr on supported
//	  platforms.
//	runner.go:176 the post-validation traversal guard. validateQueuePlaybookName
//	  rejects separators and "..", so filepath.Join(absDir, name) always keeps
//	  the absDir prefix.
//	runner.go:226 GenerateTaskInventory error in the connection branch. Same
//	  always-encodable document as compiler.go:554.
//	runner.go:241 the same error in the shared-inventory fallback.
//	runner.go:347 the "Failed to parse Ansible JSON output" fallback. It is
//	  only used when both cleanAnsibleError and parseErr.Error() are empty,
//	  and ParseAnsibleJSONStdout always returns a non-empty message.
//	store.go:112 sql.Open's error. The only failure sql.Open reports is an
//	  unregistered driver name, and "sqlite" is registered by this package's
//	  own import.
//	store.go:570 nextRandomUint64's crypto/rand failure fallback. Since Go
//	  1.24 crypto/rand.Read never returns an error (it crashes the program if
//	  the OS source fails), so the arm is dead.
//	types.go:151 Task.UnmarshalJSON's second unmarshal. The same bytes already
//	  decoded into the alias struct, so they are a JSON value the raw-message
//	  map also accepts (objects, null).
//	types.go:178 Task.MarshalJSON's unmarshal of its own output. body is
//	  always the JSON object produced from taskAlias, which a map accepts.

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestResolveNodeConnectionDefaults pins the localhost/core/22 defaults. They
// are also the reason compiler.go:103 is a ceiling: resolveConnectionRoute
// already ends in "localhost", so the empty-host fallback cannot run.
func TestResolveNodeConnectionDefaults(t *testing.T) {
	host, user, port := resolveNodeConnection(Node{})
	if host != "localhost" || user != "core" || port != 22 {
		t.Fatalf("resolveNodeConnection(zero) = (%q, %q, %d), want (localhost, core, 22)", host, user, port)
	}

	host, user, port = resolveNodeConnection(Node{IP: "10.0.0.5", SSHUser: "ops", Port: 2222})
	if host != "10.0.0.5" || user != "ops" || port != 2222 {
		t.Fatalf("resolveNodeConnection(explicit) = (%q, %q, %d)", host, user, port)
	}
}

// TestJSONQuoteAlwaysEncodes pins the input domain behind the jsonQuote
// ceiling: every string encodes, including invalid UTF-8 (replaced) and
// YAML-significant characters (quoted).
func TestJSONQuoteAlwaysEncodes(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", `""`},
		{"plain", `"plain"`},
		{`a "quoted" \ value`, `"a \"quoted\" \\ value"`},
		{"<tag> & more", `"<tag> & more"`}, // no HTML escaping
		{"line\nbreak\ttab", `"line\nbreak\ttab"`},
		{"\xff", "\"\uFFFD\""}, // invalid UTF-8 is replaced, never an error
	}
	for _, tc := range cases {
		if got := jsonQuote(tc.in); got != tc.want {
			t.Errorf("jsonQuote(%q) = %s, want %s", tc.in, got, tc.want)
		}
	}
}

// TestTaskMarshalJSONReportsInvalidExtra covers the outer encode error: a
// hand-built Extra raw message that is not valid JSON fails the merged
// marshal instead of being written through.
func TestTaskMarshalJSONReportsInvalidExtra(t *testing.T) {
	task := Task{
		Title: "bad extra",
		Extra: map[string]json.RawMessage{"broken": json.RawMessage(`{bad`)},
	}
	if _, err := task.MarshalJSON(); err == nil {
		t.Fatal("MarshalJSON must report an invalid Extra raw message")
	}
}

// TestCompileOnTheFlyPlaybookWinRMCertValidation covers the playbook-side
// WinRM certificate override: an explicit TLSVerify=false must render
// ansible_winrm_server_cert_validation: "ignore", while the default (nil) and
// true leave the line out and Ansible keeps validating.
func TestCompileOnTheFlyPlaybookWinRMCertValidation(t *testing.T) {
	verify, skipVerify := true, false
	cases := []struct {
		name       string
		tlsVerify  *bool
		https      *bool
		port       int
		wantIgnore bool
		wantScheme string
	}{
		{name: "port 5986 implies https and validates", port: 5986, wantScheme: `"https"`},
		{name: "explicit https", https: &verify, port: 5986, wantScheme: `"https"`},
		{name: "http when disabled", https: &skipVerify, port: 5986, wantScheme: `"http"`},
		{name: "tls verify true keeps validation", https: &verify, tlsVerify: &verify, port: 5986, wantScheme: `"https"`},
		{name: "tls verify false ignores validation", tlsVerify: &skipVerify, port: 5986, wantIgnore: true, wantScheme: `"https"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task := Task{
				Title:           "Windows ping",
				TargetHostRoute: "10.20.0.4",
				Connection: &Connection{
					Plugin: "connection/winrm", Host: "10.20.0.4", Port: tc.port,
					User: "Administrator", Transport: "ntlm",
					HTTPS: tc.https, TLSVerify: tc.tlsVerify,
				},
				Steps: []Step{{Name: "Ping", Module: "ansible.windows.win_ping", Parameters: map[string]any{}}},
			}
			out := CompileOnTheFlyPlaybook(task)
			if got := strings.Contains(out, "ansible_winrm_server_cert_validation: \"ignore\""); got != tc.wantIgnore {
				t.Fatalf("cert-validation override present = %v, want %v:\n%s", got, tc.wantIgnore, out)
			}
			if want := "ansible_winrm_scheme: " + tc.wantScheme; !strings.Contains(out, want) {
				t.Fatalf("missing %q:\n%s", want, out)
			}
			if !strings.Contains(out, "ansible_connection: \"winrm\"") {
				t.Fatalf("winrm connection line missing:\n%s", out)
			}
			// A Windows host must never get a POSIX become method.
			if strings.Contains(out, "become_method: \"community.general.run0\"") {
				t.Fatalf("winrm task pinned a POSIX become method:\n%s", out)
			}
		})
	}
}

// TestStepBecomeDirectivesParsesStringBecome covers the legacy string form of
// a become parameter: "true"/"1" and "false"/"0" parse to a bool directive,
// anything else is left unset instead of guessed.
func TestStepBecomeDirectivesParsesStringBecome(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want bool
	}{
		{name: "true word", raw: "true", want: true},
		{name: "one digit", raw: "1", want: true},
		{name: "false word", raw: "false", want: false},
		{name: "zero digit", raw: "0", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			become, user, method := stepBecomeDirectives(Step{Parameters: map[string]any{
				"become": tc.raw, "become_user": "root", "become_method": "sudo",
			}})
			if become == nil || *become != tc.want {
				t.Fatalf("become = %v, want %v", become, tc.want)
			}
			if user != "root" || method != "sudo" {
				t.Fatalf("user/method = %q/%q, want root/sudo", user, method)
			}
		})
	}

	t.Run("not a boolean string", func(t *testing.T) {
		if become, _, _ := stepBecomeDirectives(Step{Parameters: map[string]any{"become": "sometimes"}}); become != nil {
			t.Fatalf("non-boolean become string parsed as %v", *become)
		}
	})

	t.Run("explicit field still wins", func(t *testing.T) {
		no := false
		become, _, _ := stepBecomeDirectives(Step{
			Become:     &no,
			Parameters: map[string]any{"become": "true"},
		})
		if become == nil || *become {
			t.Fatalf("explicit become=false was overridden: %v", become)
		}
	})
}
