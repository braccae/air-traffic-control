package readonlyapi

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestPodmanLogsRejectsInjectionPayloads(t *testing.T) {
	badTargets := []string{
		"web; id",
		"$(whoami)",
		"`id`",
		"web|cat /etc/passwd",
		"../etc/passwd",
		"foo..bar",
		"-flag",
		"web'quote",
		`web"quote`,
		"dir/sub",
		"has space",
		strings.Repeat("a", 129),
	}
	badUsers := []string{
		"core; id",
		"$(whoami)",
		"`id`",
		"core|cat /etc/passwd",
		"../etc/passwd",
		"-flag",
		"bad user",
		strings.Repeat("u", 65),
	}
	badUIDs := []string{
		"-1",
		"4294967295",
		"abc",
		"1000; id",
		"$(id)",
	}

	type testCase struct {
		name      string
		query     url.Values
		wantError string
	}
	var cases []testCase
	for _, target := range badTargets {
		cases = append(cases, testCase{
			name:      "target/" + target,
			query:     url.Values{"target": {target}},
			wantError: "invalid log target",
		})
	}
	for _, user := range badUsers {
		cases = append(cases, testCase{
			name:      "user/" + user,
			query:     url.Values{"target": {"web"}, "user": {user}},
			wantError: "invalid user",
		})
	}
	for _, uid := range badUIDs {
		cases = append(cases, testCase{
			name:      "uid/" + uid,
			query:     url.Values{"target": {"web"}, "user": {"core"}, "uid": {uid}},
			wantError: "invalid uid",
		})
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{fn: func(cmd string) (string, error) {
				t.Fatalf("runner must not be called for invalid input, got cmd %q", cmd)
				return "", nil
			}}
			api, _ := newHandlerAPI(t, runner)

			rr := doRequest(t, api, http.MethodGet, "/api/podman/logs?"+tc.query.Encode())
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body = %s", rr.Code, rr.Body.String())
			}
			body := decodeBody(t, rr)
			if body["success"] != false || body["error"] != tc.wantError || body["host"] != "" {
				t.Fatalf("unexpected body = %v, want error %q", body, tc.wantError)
			}
			if lines, ok := body["lines"].([]any); !ok || len(lines) != 0 {
				t.Fatalf("lines = %#v, want empty array", body["lines"])
			}
			if cmds := runner.commands(); len(cmds) != 0 {
				t.Fatalf("runner invoked %d times: %v", len(cmds), cmds)
			}
		})
	}
}
