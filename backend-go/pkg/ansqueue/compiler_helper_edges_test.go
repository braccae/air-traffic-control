package ansqueue

import (
	"os"
	"testing"
)

// TestResolveBecomeMethodHonoursNode covers the explicit sudo/doas arm.
func TestResolveBecomeMethodHonoursNode(t *testing.T) {
	if got := resolveBecomeMethod(Node{PrivilegeMethod: "sudo"}); got != "sudo" {
		t.Fatalf("resolveBecomeMethod(sudo) = %q", got)
	}
	if got := resolveBecomeMethod(Node{PrivilegeMethod: "doas"}); got != "doas" {
		t.Fatalf("resolveBecomeMethod(doas) = %q", got)
	}
	if got := resolveBecomeMethod(Node{}); got != "run0" {
		t.Fatalf("resolveBecomeMethod(unset) = %q, want run0", got)
	}
}

// TestResolveConnectionRouteFallbacks covers each fallback arm of the route
// preference chain: explicit fallback host, fallback IP, then LAN IP.
func TestResolveConnectionRouteFallbacks(t *testing.T) {
	cases := []struct {
		name         string
		node         Node
		wantPrimary  string
		wantFallback string
	}{
		{
			name:         "fallback host",
			node:         Node{TailscaleHost: "ts.example", FallbackHost: "lan.example"},
			wantPrimary:  "ts.example",
			wantFallback: "lan.example",
		},
		{
			name:         "fallback ip",
			node:         Node{IP: "192.168.1.10", FallbackIP: "10.0.0.10"},
			wantPrimary:  "192.168.1.10",
			wantFallback: "10.0.0.10",
		},
		{
			name:         "lan ip",
			node:         Node{TailscaleHost: "ts.example", IP: "192.168.1.10"},
			wantPrimary:  "ts.example",
			wantFallback: "192.168.1.10",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			primary, fallback := resolveConnectionRoute(tc.node)
			if primary != tc.wantPrimary || fallback != tc.wantFallback {
				t.Fatalf("resolveConnectionRoute = (%q, %q), want (%q, %q)",
					primary, fallback, tc.wantPrimary, tc.wantFallback)
			}
		})
	}
}

func TestTitleCaseEmptyString(t *testing.T) {
	if got := titleCase(""); got != "" {
		t.Fatalf("titleCase(\"\") = %q, want empty", got)
	}
}

// TestCompileContainerTaskUnknownAction covers the default state mapping.
func TestCompileContainerTaskUnknownAction(t *testing.T) {
	task := CompileContainerTask(Node{ID: "n1"}, "web", "pause")
	step := task.Steps[0]
	if step.Parameters["state"] != "started" {
		t.Fatalf("state = %v, want started", step.Parameters["state"])
	}
	if task.BecomeEnabled() {
		t.Fatal("container tasks run unprivileged")
	}
}

// TestFormatYAMLParamValueEmptyStringList covers the empty []string arm.
func TestFormatYAMLParamValueEmptyStringList(t *testing.T) {
	if got := FormatYAMLParamValue([]string{}, 4); got != "[]" {
		t.Fatalf("FormatYAMLParamValue(empty []string) = %q, want []", got)
	}
	if got := FormatYAMLParamValue([]any{}, 4); got != "[]" {
		t.Fatalf("FormatYAMLParamValue(empty []any) = %q, want []", got)
	}
}

// TestIsSystemTailscaledActiveMatchesSocketProbe asserts the real probe agrees
// with a direct socket check, covering it whichever branch this host takes.
func TestIsSystemTailscaledActiveMatchesSocketProbe(t *testing.T) {
	want := false
	for _, sock := range []string{"/run/tailscale/tailscaled.sock", "/var/run/tailscale/tailscaled.sock"} {
		if _, err := os.Stat(sock); err == nil {
			want = true
		}
	}
	if got := IsSystemTailscaledActive(); got != want {
		t.Fatalf("IsSystemTailscaledActive() = %v, want %v", got, want)
	}
}
