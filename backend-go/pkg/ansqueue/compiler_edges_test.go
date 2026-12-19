package ansqueue

import (
	"strings"
	"testing"
)

func TestCompileOnTheFlyPlaybookWinrmConnection(t *testing.T) {
	force := true
	task := Task{
		Title:           "Windows ping",
		TargetHostRoute: "10.20.0.4",
		Connection:      &Connection{Plugin: "connection/winrm", Host: "10.20.0.4", Port: 5986, Transport: "ntlm", HTTPS: &force},
		Steps:           []Step{{Name: "Ping", Module: "ansible.windows.win_ping", Parameters: map[string]any{}}},
	}
	out := CompileOnTheFlyPlaybook(task)
	for _, want := range []string{
		`ansible_connection: "winrm"`,
		`ansible_winrm_transport: "ntlm"`,
		`ansible_winrm_scheme: "https"`,
		`become: false`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("%q missing:\n%s", want, out)
		}
	}
}

// TestCompileOnTheFlyPlaybookDelegateNoLog verifies controller-side,
// secret-bearing steps render the delegate_to and no_log task keywords before
// the module block instead of leaking them as module arguments.
func TestCompileOnTheFlyPlaybookDelegateNoLog(t *testing.T) {
	task := Task{
		Title:           "Cloudflare route",
		TargetHostRoute: "10.20.0.4",
		Connection:      &Connection{Plugin: "connection/ssh", Host: "10.20.0.4"},
		Steps: []Step{{
			Name:         "Create route",
			Module:       "ansible.builtin.uri",
			DelegateTo:   "localhost",
			NoLog:        true,
			IgnoreErrors: true,
			Parameters: map[string]any{
				"url":    "https://api.cloudflare.com/client/v4/accounts/abc/teamnet/routes",
				"method": "POST",
			},
		}},
	}
	out := CompileOnTheFlyPlaybook(task)
	for _, want := range []string{
		"      ignore_errors: true",
		"      delegate_to: \"localhost\"",
		"      become: false",
		"      no_log: true",
		"      ansible.builtin.uri:",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("playbook missing %q:\n%s", want, out)
		}
	}
	// The keywords must precede the module block, not sit inside its args.
	if strings.Index(out, "delegate_to:") > strings.Index(out, "ansible.builtin.uri:") {
		t.Fatalf("delegate_to rendered as a module argument:\n%s", out)
	}
}

// TestJSONHelpersReportEncodeErrors covers the marshal failure branches: a
// channel is not JSON-encodable.
func TestJSONHelpersReportEncodeErrors(t *testing.T) {
	if _, err := marshalNoEscape(make(chan int)); err == nil {
		t.Fatal("marshalNoEscape must fail for a channel")
	}
}

// TestFormatYAMLParamValueExtraTypes covers the container/numeric types the
// primary table test does not reach, plus the fmt.Sprint fallback.
func TestFormatYAMLParamValueExtraTypes(t *testing.T) {
	cases := []struct {
		value any
		want  string
	}{
		{[]string{"a", "b"}, "\n        - a\n        - b"},
		{map[string]string{"k": "v"}, "\n        k: v"},
		{int64(7), "7"},
		{int32(7), "7"},
		{uint64(7), "7"},
		{uint32(7), "7"},
		{float32(1.5), "1.5"},
		{struct{ A int }{A: 1}, "{1}"},
	}
	for _, tc := range cases {
		if got := FormatYAMLParamValue(tc.value, 8); got != tc.want {
			t.Errorf("FormatYAMLParamValue(%#v) = %q, want %q", tc.value, got, tc.want)
		}
	}
}
