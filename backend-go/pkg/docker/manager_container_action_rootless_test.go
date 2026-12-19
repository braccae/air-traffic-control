package docker

import (
	"errors"
	"strings"
	"testing"
)

// TestContainerActionRootlessRemoveFallback covers the rm verb on the rootless
// fallback: the rootful DELETE fails, ProbeRootlessUsers finds the owning user,
// and the user-socket action is built as DELETE ...?force=true.
func TestContainerActionRootlessRemoveFallback(t *testing.T) {
	runner := &fakeRunner{responses: []fakeResponse{
		{match: "curl -sf -X DELETE --unix-socket /var/run/docker.sock", err: errors.New("rootful unavailable")},
		{match: "cat /etc/passwd", output: "core:x:1000:1000::/home/core:/bin/bash\n"},
		{match: "ls -1 /run/user/*/docker.sock", output: "/run/user/1000/docker.sock\n"},
		{match: "ps -eo uid,user:32,args", output: ""},
		{match: "/run/user/1000/docker.sock http://localhost/containers/json?all=1", output: `[{"Id":"deadbeefcafe12345678","Names":["/web"],"Image":"nginx"}]`},
		{match: "curl -sf -X DELETE --unix-socket /run/user/1000/docker.sock"},
	}}
	if err := newTestManager(runner).ContainerAction("web", "rm"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	last := runner.calls[len(runner.calls)-1]
	if !strings.Contains(last, "curl -sf -X DELETE --unix-socket /run/user/1000/docker.sock 'http://localhost/containers/web?force=true'") {
		t.Errorf("expected user-socket DELETE with force, got: %s", last)
	}
	if !strings.Contains(last, "docker rm 'web'") {
		t.Errorf("expected rm CLI fallback, got: %s", last)
	}
}
