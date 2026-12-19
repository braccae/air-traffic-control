package docker_test

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

// fakeRule scripts one response for every command containing match.
type fakeRule struct {
	match string
	out   string
	err   error
	hits  int
}

// fakeRunner is a scripted plugin.Runner: the first rule whose match is a
// substring of the command wins. It never touches a real host or daemon.
type fakeRunner struct {
	rules []*fakeRule
	calls []string
}

func (f *fakeRunner) RunCommand(_ context.Context, cmd string) (string, error) {
	f.calls = append(f.calls, cmd)
	for _, rule := range f.rules {
		if strings.Contains(cmd, rule.match) {
			rule.hits++
			return rule.out, rule.err
		}
	}
	return "", nil
}

// hits returns how many commands matched the given rule pattern.
func (f *fakeRunner) hits(match string) int {
	for _, rule := range f.rules {
		if rule.match == match {
			return rule.hits
		}
	}
	return 0
}

func dockerPlugin(t *testing.T) plugin.Plugin {
	t.Helper()
	p, ok := plugin.Get("container/docker")
	if !ok {
		t.Fatal("container/docker plugin not registered")
	}
	return p
}

func dockerReader(t *testing.T) plugin.Reader {
	t.Helper()
	r, ok := dockerPlugin(t).(plugin.Reader)
	if !ok {
		t.Fatal("container/docker plugin does not implement plugin.Reader")
	}
	return r
}

func dockerActor(t *testing.T) plugin.Actor {
	t.Helper()
	a, ok := dockerPlugin(t).(plugin.Actor)
	if !ok {
		t.Fatal("container/docker plugin does not implement plugin.Actor")
	}
	return a
}
