package docker_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	pkgdocker "air-traffic-control/backend/pkg/docker"
	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/types"
)

func TestDockerRead_NilRunner(t *testing.T) {
	_, err := dockerReader(t).Read(context.Background(), nil, plugin.HostFacts{OSFamily: "linux"})
	if err == nil || !strings.Contains(err.Error(), "runner is nil") {
		t.Fatalf("expected runner-is-nil error, got %v", err)
	}
}

func TestDockerRead_CollectsState(t *testing.T) {
	r := &fakeRunner{rules: []*fakeRule{
		{
			match: "/run/user/1000/docker.sock http://localhost/containers/json?all=1",
			out:   `[{"Id":"aaaaaaaaaaaaaaaaaaaa","Names":["/user-app"],"Image":"alpine:3.20","State":"running","Status":"Up 5m"}]`,
		},
		{
			match: "http://localhost/containers/json?all=1",
			out:   `[{"Id":"bbbbbbbbbbbbbbbbbbbb","Names":["/web"],"Image":"nginx:latest","State":"running","Status":"Up 2h"}]`,
		},
		{
			match: "http://localhost/images/json",
			out:   `[{"Id":"sha256:cccccccccccccccccccc","RepoTags":["nginx:latest"],"RepoDigests":["nginx@sha256:dddd"],"Size":1024,"Containers":1}]`,
		},
		{
			match: "http://localhost/volumes",
			out:   `{"Volumes":[{"Name":"data","Driver":"local","Mountpoint":"/var/lib/docker/volumes/data/_data","Scope":"local"}]}`,
		},
		{
			match: "http://localhost/networks",
			out:   `[{"Id":"n1","Name":"bridge","Driver":"bridge","Scope":"local"}]`,
		},
		{
			match: "cat /etc/passwd",
			out:   "root:x:0:0:root:/root:/bin/bash\napps:x:1000:1000:apps:/home/apps:/bin/sh\nmalformed-line\n",
		},
		{match: "/run/user/*/docker.sock", out: "/run/user/1000/docker.sock\n"},
		{match: "ps -eo uid,user:32,args", out: ""},
		{match: "(docker --version", out: "Docker version 27.3.1, build abc"},
		{match: "http://localhost/version", out: `{"Version":"27.3.1","ApiVersion":"1.47","Platform":{"Name":"Docker Engine"}}`},
		{match: "command -v docker", out: "/usr/bin/docker"},
	}}

	got, err := dockerReader(t).Read(context.Background(), r, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read failed: %v", err)
	}
	m, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any, got %T", got)
	}

	containers, ok := m["containers"].([]types.PodmanContainer)
	if !ok || len(containers) != 2 {
		t.Fatalf("expected 2 containers (rootful + rootless), got %#v", m["containers"])
	}
	if len(m["images"].([]pkgdocker.DockerImage)) != 1 {
		t.Fatalf("expected 1 image, got %#v", m["images"])
	}
	if len(m["volumes"].([]pkgdocker.DockerVolume)) != 1 {
		t.Fatalf("expected 1 volume, got %#v", m["volumes"])
	}
	if len(m["networks"].([]pkgdocker.DockerNetwork)) != 1 {
		t.Fatalf("expected 1 network, got %#v", m["networks"])
	}
	users, ok := m["probedUsers"].([]types.UnprivilegedPodmanUser)
	if !ok || len(users) != 1 || users[0].User != "apps" || users[0].UID != 1000 {
		t.Fatalf("expected one rootless user apps/1000, got %#v", m["probedUsers"])
	}
	if m["serverVersion"] != "27.3.1" || m["hasDocker"] != true {
		t.Fatalf("unexpected version/hasDocker: %#v", m)
	}
}

func TestDockerRead_ContainerErrorSurfaces(t *testing.T) {
	r := &fakeRunner{rules: []*fakeRule{
		{match: "http://localhost/containers/json?all=1", err: errors.New("docker daemon unreachable")},
	}}
	_, err := dockerReader(t).Read(context.Background(), r, plugin.HostFacts{OSFamily: "linux"})
	if err == nil || !strings.Contains(err.Error(), "failed to read docker state") {
		t.Fatalf("expected container listing error to surface, got %v", err)
	}
}

func TestDockerRead_RootlessContainersRescueRootfulError(t *testing.T) {
	r := &fakeRunner{rules: []*fakeRule{
		{
			match: "/run/user/1000/docker.sock http://localhost/containers/json?all=1",
			out:   `[{"Id":"aaaaaaaaaaaaaaaaaaaa","Names":["/user-app"],"Image":"alpine:3.20","State":"running"}]`,
		},
		{match: "http://localhost/containers/json?all=1", err: errors.New("rootful socket refused")},
		{match: "cat /etc/passwd", out: "apps:x:1000:1000:apps:/home/apps:/bin/sh\n"},
		{match: "/run/user/*/docker.sock", out: "/run/user/1000/docker.sock\n"},
	}}

	got, err := dockerReader(t).Read(context.Background(), r, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read should succeed when rootless containers are reachable: %v", err)
	}
	containers := got.(map[string]any)["containers"].([]types.PodmanContainer)
	if len(containers) != 1 || containers[0].Name != "user-app" {
		t.Fatalf("expected the rootless container, got %#v", containers)
	}
}
