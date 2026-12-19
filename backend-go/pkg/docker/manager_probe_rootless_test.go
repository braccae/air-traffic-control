package docker

import "testing"

// TestProbeRootlessUsersSkipsNonDockerProcesses covers the ps scan skipping a
// non-zero uid whose command line mentions neither dockerd nor rootlesskit.
func TestProbeRootlessUsersSkipsNonDockerProcesses(t *testing.T) {
	runner := &fakeRunner{responses: []fakeResponse{
		{match: "cat /etc/passwd", output: "svc:x:1005:1005::/home/svc:/bin/sh\n"},
		{match: "ls -1 /run/user/*/docker.sock", output: ""},
		{match: "ps -eo uid,user:32,args", output: "1005 svc /usr/bin/nginx -g daemon off\n"},
	}}
	users, err := newTestManager(runner).ProbeRootlessUsers()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(users) != 0 {
		t.Fatalf("expected no rootless docker users, got %+v", users)
	}
}
