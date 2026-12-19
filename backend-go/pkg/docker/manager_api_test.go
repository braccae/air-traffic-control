package docker

import (
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/ssh"
)

func newTestManager(runner *fakeRunner) *Manager {
	return NewManager(runner, ssh.Config{})
}

func TestParseDockerContainersJSON(t *testing.T) {
	t.Run("empty and sentinel inputs", func(t *testing.T) {
		for _, in := range []string{"", "   ", "null", "NO_DOCKER"} {
			if got := ParseDockerContainersJSON(in, "root", 0); len(got) != 0 {
				t.Errorf("ParseDockerContainersJSON(%q) = %+v, want nil", in, got)
			}
		}
	})

	t.Run("api array variants", func(t *testing.T) {
		out := `[
			{
				"Id": "a1b2c3d4e5f6aabbccdd",
				"Names": ["/web"],
				"Image": "nginx:latest",
				"State": "running",
				"Ports": [
					{"IP": "0.0.0.0", "PrivatePort": 80, "PublicPort": 8080, "Type": "tcp"},
					{"IP": "::", "PrivatePort": 443, "PublicPort": 8443, "Type": "tcp"},
					{"PrivatePort": 9000}
				],
				"Labels": {
					"com.docker.compose.project": "shop",
					"com.docker.compose.service": "web",
					"com.docker.compose.project.config_files": "/srv/shop/compose.yml"
				}
			},
			{
				"ID": "ffeeddccbbaa99887766",
				"Names": "db",
				"Image": "postgres:15",
				"Status": "Exited (0) 2 hours ago",
				"Ports": "5432/tcp",
				"Labels": null
			},
			{
				"Id": "pause0000001",
				"Names": ["/k8s_POD_pause"],
				"Image": "registry.k8s.io/pause:3.9"
			},
			{
				"Id": "infra0000001",
				"Names": ["/worker-infra"],
				"Image": "busybox"
			},
			{
				"Id": "noport000001",
				"Image": "alpine",
				"Ports": null
			}
		]`

		containers := ParseDockerContainersJSON(out, "root", 0)
		if len(containers) != 3 {
			t.Fatalf("expected 3 containers (pause/infra filtered), got %d: %+v", len(containers), containers)
		}

		web := containers[0]
		if web.ID != "a1b2c3d4e5f6" || web.Name != "web" || web.Status != "running" {
			t.Errorf("unexpected web container: %+v", web)
		}
		if want := "0.0.0.0:8080->80/tcp, :::8443->443/tcp, 9000/tcp"; web.Ports != want {
			t.Errorf("web.Ports = %q, want %q", web.Ports, want)
		}
		if web.ComposeProject != "shop" || web.ComposeService != "web" || web.ComposeConfigFiles != "/srv/shop/compose.yml" {
			t.Errorf("expected compose labels extracted, got %+v", web)
		}
		if web.Rootless {
			t.Errorf("expected rootful container, got %+v", web)
		}

		db := containers[1]
		if db.ID != "ffeeddccbbaa" || db.Name != "db" || db.Status != "Exited (0) 2 hours ago" || db.Ports != "5432/tcp" {
			t.Errorf("unexpected db container: %+v", db)
		}

		fallback := containers[2]
		if fallback.ID != "noport000001" || fallback.Name != "noport000001" || fallback.Ports != "" {
			t.Errorf("expected name to fall back to the container ID, got %+v", fallback)
		}
	})

	t.Run("rootless flags", func(t *testing.T) {
		got := ParseDockerContainersJSON(`[{"Id":"abc1234567890","Names":["/x"],"Image":"i"}]`, "core", 1000)
		if len(got) != 1 || !got[0].Rootless || got[0].User != "core" || got[0].UID != 1000 {
			t.Fatalf("expected rootless container owned by core (1000), got %+v", got)
		}
	})

	t.Run("garbage array falls back to line parser", func(t *testing.T) {
		if got := ParseDockerContainersJSON(`[{"broken"`, "root", 0); len(got) != 0 {
			t.Fatalf("expected no containers from malformed array, got %+v", got)
		}
	})
}

func TestManagerProbe(t *testing.T) {
	t.Run("socket success", func(t *testing.T) {
		runner := &fakeRunner{responses: []fakeResponse{
			{match: "docker --version", output: "Docker version 27.3.1, build abc\n/var/run/docker.sock"},
			{match: "/version", output: `{"Platform":{"Name":"Docker Engine - Community"},"Version":"27.3.1"}`},
		}}
		ok, ver := newTestManager(runner).Probe()
		if !ok || ver != "27.3.1" {
			t.Fatalf("expected Probe() = (true, 27.3.1), got (%v, %q)", ok, ver)
		}
	})

	t.Run("podman emulation in version preamble", func(t *testing.T) {
		runner := &fakeRunner{responses: []fakeResponse{
			{match: "docker --version", output: "podman version 5.2.0\n/var/run/docker.sock -> /run/podman/podman.sock"},
		}}
		if ok, ver := newTestManager(runner).Probe(); ok || ver != "" {
			t.Fatalf("expected Podman emulation to be rejected, got (%v, %q)", ok, ver)
		}
	})

	t.Run("podman emulation on socket", func(t *testing.T) {
		runner := &fakeRunner{responses: []fakeResponse{
			{match: "docker --version", output: "Docker version 27"},
			{match: "/version", output: `{"Platform":{"Name":"Podman Engine"},"Version":"5.2.0"}`},
		}}
		if ok, ver := newTestManager(runner).Probe(); ok || ver != "" {
			t.Fatalf("expected Podman socket to be rejected, got (%v, %q)", ok, ver)
		}
	})

	t.Run("cli fallback when socket unavailable", func(t *testing.T) {
		runner := &fakeRunner{responses: []fakeResponse{
			{match: "docker --version", output: "Docker version 27"},
			{match: "/version", err: errors.New("no socket")},
			{match: "command -v docker", output: "/usr/bin/docker"},
		}}
		if ok, ver := newTestManager(runner).Probe(); !ok || ver != "" {
			t.Fatalf("expected CLI fallback to report available, got (%v, %q)", ok, ver)
		}
	})

	t.Run("plain text version", func(t *testing.T) {
		runner := &fakeRunner{responses: []fakeResponse{
			{match: "/version", output: "27.3.1\n"},
		}}
		if ok, ver := newTestManager(runner).Probe(); !ok || ver != "27.3.1" {
			t.Fatalf("expected plain-text version to parse, got (%v, %q)", ok, ver)
		}
	})

	t.Run("docker absent", func(t *testing.T) {
		runner := &fakeRunner{responses: []fakeResponse{
			{match: "/version", err: errors.New("no socket")},
			{match: "command -v docker", err: errors.New("not found")},
		}}
		if ok, ver := newTestManager(runner).Probe(); ok || ver != "" {
			t.Fatalf("expected absent docker to report unavailable, got (%v, %q)", ok, ver)
		}
	})
}

func TestManagerListImages(t *testing.T) {
	t.Run("api response variants", func(t *testing.T) {
		runner := &fakeRunner{responses: []fakeResponse{{match: "/images/json", output: `[
			{"Id":"sha256:abcdef0123456789aa","RepoTags":["alpine:3.19"],"RepoDigests":["alpine@sha256:deadbeef"],"Size":7300000,"Containers":2},
			{"Id":"sha256:0011223344556677","RepoTags":[],"RepoDigests":["onlydigest"],"Size":0,"Containers":-1},
			{"Id":"nodigest","RepoTags":["untagged"],"Size":500}
		]`}}}
		images, err := newTestManager(runner).ListImages()
		if err != nil || len(images) != 3 {
			t.Fatalf("unexpected images: %+v err: %v", images, err)
		}
		if images[0].ID != "abcdef012345" || images[0].Repository != "alpine" || images[0].Tag != "3.19" ||
			images[0].Digest != "sha256:deadbeef" || images[0].Size != "7.3MB" || images[0].Containers != "2" {
			t.Errorf("unexpected first image: %+v", images[0])
		}
		if images[1].Repository != "<none>" || images[1].Tag != "<none>" || images[1].Digest != "onlydigest" ||
			images[1].Size != "" || images[1].Containers != "" {
			t.Errorf("unexpected second image: %+v", images[1])
		}
		if images[2].Repository != "untagged" || images[2].Tag != "<none>" || images[2].Digest != "" ||
			images[2].Size != "500B" || images[2].Containers != "0" {
			t.Errorf("unexpected third image: %+v", images[2])
		}
	})

	t.Run("cli fallback skips malformed lines", func(t *testing.T) {
		runner := &fakeRunner{responses: []fakeResponse{{match: "/images/json", output: strings.Join([]string{
			`{"ID":"img1","Repository":"redis","Tag":"7","Digest":"<none>","Size":"100MB","CreatedSince":"2 days ago","Containers":"1"}`,
			`not json`,
			`{"ID":"broken`,
			``,
		}, "\n")}}}
		images, err := newTestManager(runner).ListImages()
		if err != nil || len(images) != 1 {
			t.Fatalf("unexpected images: %+v err: %v", images, err)
		}
		if images[0].ID != "img1" || images[0].Repository != "redis" || images[0].CreatedSince != "2 days ago" {
			t.Errorf("unexpected CLI image: %+v", images[0])
		}
	})

	t.Run("runner error", func(t *testing.T) {
		runner := &fakeRunner{responses: []fakeResponse{{match: "/images/json", err: errors.New("ssh: connection refused")}}}
		if _, err := newTestManager(runner).ListImages(); err == nil || !strings.Contains(err.Error(), "connection refused") {
			t.Fatalf("expected runner error to propagate, got %v", err)
		}
	})
}

func TestManagerListVolumes(t *testing.T) {
	t.Run("api response", func(t *testing.T) {
		runner := &fakeRunner{responses: []fakeResponse{{match: "/volumes", output: `{"Volumes":[
			{"Name":"vol1","Driver":"local","Mountpoint":"/var/lib/docker/volumes/vol1/_data","Scope":"local","Labels":{"z":"last","a":"first"}},
			{"Name":"vol2","Driver":"nfs","Scope":"global"}
		],"Warnings":null}`}}}
		volumes, err := newTestManager(runner).ListVolumes()
		if err != nil || len(volumes) != 2 {
			t.Fatalf("unexpected volumes: %+v err: %v", volumes, err)
		}
		if volumes[0].Name != "vol1" || volumes[0].Labels != "a=first,z=last" || volumes[0].Mountpoint != "/var/lib/docker/volumes/vol1/_data" {
			t.Errorf("unexpected first volume: %+v", volumes[0])
		}
		if volumes[1].Name != "vol2" || volumes[1].Driver != "nfs" || volumes[1].Labels != "" {
			t.Errorf("unexpected second volume: %+v", volumes[1])
		}
	})

	t.Run("cli fallback after malformed api envelope", func(t *testing.T) {
		runner := &fakeRunner{responses: []fakeResponse{{match: "/volumes", output: strings.Join([]string{
			`{"Volumes": [`,
			`{"Name":"vol-a","Driver":"local","Mountpoint":"/mnt/a","Scope":"local","Labels":"env=prod"}`,
			`{"Name":"vol-b","Driver":"nfs","Scope":"global"}`,
			`oops`,
			`{"Name":"vol-c",`,
		}, "\n")}}}
		volumes, err := newTestManager(runner).ListVolumes()
		if err != nil || len(volumes) != 2 {
			t.Fatalf("unexpected volumes: %+v err: %v", volumes, err)
		}
		if volumes[0].Name != "vol-a" || volumes[0].Labels != "env=prod" || volumes[1].Name != "vol-b" {
			t.Errorf("unexpected CLI volumes: %+v", volumes)
		}
	})

	t.Run("runner error", func(t *testing.T) {
		runner := &fakeRunner{responses: []fakeResponse{{match: "/volumes", err: errors.New("boom")}}}
		if _, err := newTestManager(runner).ListVolumes(); err == nil {
			t.Fatal("expected runner error to propagate")
		}
	})
}

func TestManagerListNetworks(t *testing.T) {
	t.Run("api response", func(t *testing.T) {
		runner := &fakeRunner{responses: []fakeResponse{{match: "/networks", output: `[
			{"Id":"net1234567890abcdef","Name":"bridge","Driver":"bridge","Scope":"local","Internal":false,"EnableIPv6":false,"Labels":{}},
			{"Id":"net9988776655443322","Name":"internal6","Driver":"bridge","Scope":"local","Internal":true,"EnableIPv6":true,"Labels":{"b":"2","a":"1"}}
		]`}}}
		networks, err := newTestManager(runner).ListNetworks()
		if err != nil || len(networks) != 2 {
			t.Fatalf("unexpected networks: %+v err: %v", networks, err)
		}
		if networks[0].ID != "net123456789" || networks[0].Internal != "false" || networks[0].IPv6 != "false" {
			t.Errorf("unexpected first network: %+v", networks[0])
		}
		if networks[1].Internal != "true" || networks[1].IPv6 != "true" || networks[1].Labels != "a=1,b=2" {
			t.Errorf("unexpected second network: %+v", networks[1])
		}
	})

	t.Run("cli fallback", func(t *testing.T) {
		runner := &fakeRunner{responses: []fakeResponse{{match: "/networks", output: strings.Join([]string{
			`{"ID":"cli-net-1","Name":"host","Driver":"host","Scope":"local","Internal":"false","IPv6":"false","Labels":"a=1"}`,
			`garbage`,
			`{"ID":"cli-net-2",`,
		}, "\n")}}}
		networks, err := newTestManager(runner).ListNetworks()
		if err != nil || len(networks) != 1 {
			t.Fatalf("unexpected networks: %+v err: %v", networks, err)
		}
		if networks[0].ID != "cli-net-1" || networks[0].Name != "host" || networks[0].Labels != "a=1" {
			t.Errorf("unexpected CLI network: %+v", networks[0])
		}
	})

	t.Run("runner error", func(t *testing.T) {
		runner := &fakeRunner{responses: []fakeResponse{{match: "/networks", err: errors.New("boom")}}}
		if _, err := newTestManager(runner).ListNetworks(); err == nil {
			t.Fatal("expected runner error to propagate")
		}
	})
}

func TestManagerProbeRootlessUsers(t *testing.T) {
	runner := &fakeRunner{responses: []fakeResponse{
		{match: "cat /etc/passwd", output: "root:x:0:0::/root:/bin/sh\ncore:x:1000:1000::/home/core:/bin/bash\nbad:x:notanumber:0::/:/bin/sh\nnode:x:1001:1001::/home/node:/bin/sh\n"},
		{match: "ls -1 /run/user/*/docker.sock", output: "/run/user/1000/docker.sock\n/run/user/0/docker.sock\n/run/user/notauid/docker.sock\n"},
		{match: "ps -eo uid,user:32,args", output: strings.Join([]string{
			"1001 node dockerd-rootless",
			"0 root /usr/bin/dockerd",
			"1002 ghost /usr/bin/dockerd",
			"1003 svc /usr/bin/rootlesskit --net",
			"bad user cmd",
		}, "\n")},
		{match: "/run/user/1000/docker.sock http://localhost/containers/json?all=1", output: `[{"Id":"aaaabbbbccccdddd","Names":["/web"],"Image":"nginx"}]`},
		{match: "/run/user/1001/docker.sock http://localhost/containers/json?all=1", output: `[]`},
		{match: "/run/user/1003/docker.sock http://localhost/containers/json?all=1", err: errors.New("permission denied")},
	}}

	users, err := newTestManager(runner).ProbeRootlessUsers()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(users) != 1 {
		t.Fatalf("expected only core (1000) with containers, got %+v", users)
	}
	if users[0].User != "core" || users[0].UID != 1000 || len(users[0].Containers) != 1 {
		t.Fatalf("unexpected rootless user: %+v", users[0])
	}
	if !users[0].Containers[0].Rootless {
		t.Errorf("expected rootless container, got %+v", users[0].Containers[0])
	}
}

func TestManagerContainerAction(t *testing.T) {
	t.Run("invalid action", func(t *testing.T) {
		runner := &fakeRunner{}
		err := newTestManager(runner).ContainerAction("web", "explode")
		if err == nil || !strings.Contains(err.Error(), "unsupported container action") {
			t.Fatalf("expected unsupported action error, got %v", err)
		}
		if len(runner.calls) != 0 {
			t.Errorf("expected no commands for an invalid action, got %v", runner.calls)
		}
	})

	t.Run("rootful success", func(t *testing.T) {
		runner := &fakeRunner{}
		if err := newTestManager(runner).ContainerAction("web", "start"); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		cmd := runner.calls[0]
		if !strings.Contains(cmd, "curl -sf -X POST --unix-socket /var/run/docker.sock 'http://localhost/containers/web/start'") {
			t.Errorf("expected POST to the rootful socket, got: %s", cmd)
		}
		if !strings.Contains(cmd, "docker start 'web'") {
			t.Errorf("expected quoted CLI fallback, got: %s", cmd)
		}
	})

	t.Run("remove uses delete with force", func(t *testing.T) {
		runner := &fakeRunner{}
		if err := newTestManager(runner).ContainerAction("web", "remove"); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		cmd := runner.calls[0]
		if !strings.Contains(cmd, "curl -sf -X DELETE --unix-socket /var/run/docker.sock 'http://localhost/containers/web?force=true'") {
			t.Errorf("expected DELETE with force, got: %s", cmd)
		}
		if !strings.Contains(cmd, "docker rm 'web'") {
			t.Errorf("expected rm CLI fallback, got: %s", cmd)
		}
	})

	t.Run("name is shell quoted", func(t *testing.T) {
		runner := &fakeRunner{}
		if err := newTestManager(runner).ContainerAction("it's web", "restart"); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !strings.Contains(runner.calls[0], `'it'\''s web'`) {
			t.Errorf("expected shell-quoted name, got: %s", runner.calls[0])
		}
	})

	t.Run("rootless fallback by id prefix", func(t *testing.T) {
		runner := &fakeRunner{responses: []fakeResponse{
			{match: "curl -sf -X POST --unix-socket /var/run/docker.sock", err: errors.New("rootful unavailable")},
			{match: "cat /etc/passwd", output: "core:x:1000:1000::/home/core:/bin/bash\n"},
			{match: "ls -1 /run/user/*/docker.sock", output: "/run/user/1000/docker.sock\n"},
			{match: "ps -eo uid,user:32,args", output: ""},
			{match: "/run/user/1000/docker.sock http://localhost/containers/json?all=1", output: `[{"Id":"deadbeefcafe12345678","Names":["/redis"],"Image":"redis"}]`},
			{match: "curl -sf -X POST --unix-socket /run/user/1000/docker.sock"},
		}}
		if err := newTestManager(runner).ContainerAction("deadbeef", "restart"); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		last := runner.calls[len(runner.calls)-1]
		if !strings.Contains(last, "curl -sf -X POST --unix-socket /run/user/1000/docker.sock 'http://localhost/containers/deadbeef/restart'") {
			t.Errorf("expected user socket POST, got: %s", last)
		}
		if !strings.Contains(last, "run0 --background=no --user core docker restart 'deadbeef'") {
			t.Errorf("expected rootless user CLI fallback, got: %s", last)
		}
	})

	t.Run("not found anywhere", func(t *testing.T) {
		runner := &fakeRunner{responses: []fakeResponse{
			{match: "curl -sf -X POST --unix-socket /var/run/docker.sock", err: errors.New("rootful unavailable")},
			{match: "cat /etc/passwd"},
			{match: "ls -1 /run/user/*/docker.sock"},
			{match: "ps -eo uid,user:32,args"},
		}}
		err := newTestManager(runner).ContainerAction("ghost", "stop")
		if err == nil || !strings.Contains(err.Error(), "not found on rootful or rootless daemons") {
			t.Fatalf("expected not-found error, got %v", err)
		}
	})
}

func TestManagerPullImage(t *testing.T) {
	t.Run("empty image", func(t *testing.T) {
		runner := &fakeRunner{}
		err := newTestManager(runner).PullImage("   ")
		if err == nil || !strings.Contains(err.Error(), "image reference is required") {
			t.Fatalf("expected required-image error, got %v", err)
		}
		if len(runner.calls) != 0 {
			t.Errorf("expected no commands for an empty image, got %v", runner.calls)
		}
	})

	t.Run("success", func(t *testing.T) {
		runner := &fakeRunner{}
		if err := newTestManager(runner).PullImage("alpine:3.19"); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !strings.Contains(runner.calls[0], "docker pull 'alpine:3.19'") {
			t.Errorf("expected quoted pull command, got: %s", runner.calls[0])
		}
	})

	t.Run("runner error", func(t *testing.T) {
		runner := &fakeRunner{responses: []fakeResponse{{match: "docker pull", err: errors.New("pull denied")}}}
		if err := newTestManager(runner).PullImage("alpine:3.19"); err == nil || !strings.Contains(err.Error(), "pull denied") {
			t.Fatalf("expected runner error to propagate, got %v", err)
		}
	})
}

func TestManagerListAllContainers(t *testing.T) {
	t.Run("root error but rootless containers exist", func(t *testing.T) {
		runner := &fakeRunner{responses: []fakeResponse{
			{match: "--unix-socket /var/run/docker.sock http://localhost/containers/json", err: errors.New("rootful down")},
			{match: "cat /etc/passwd", output: "core:x:1000:1000::/home/core:/bin/bash\n"},
			{match: "ls -1 /run/user/*/docker.sock", output: "/run/user/1000/docker.sock\n"},
			{match: "ps -eo uid,user:32,args", output: ""},
			{match: "/run/user/1000/docker.sock http://localhost/containers/json?all=1", output: `[{"Id":"aaaabbbbccccdddd","Names":["/web"],"Image":"nginx"}]`},
		}}
		containers, err := newTestManager(runner).ListAllContainers()
		if err != nil || len(containers) != 1 || containers[0].Name != "web" {
			t.Fatalf("expected rootless container despite root error, got %+v err: %v", containers, err)
		}
	})

	t.Run("root error and no rootless containers", func(t *testing.T) {
		runner := &fakeRunner{responses: []fakeResponse{
			{match: "--unix-socket /var/run/docker.sock http://localhost/containers/json", err: errors.New("rootful down")},
			{match: "cat /etc/passwd"},
			{match: "ls -1 /run/user/*/docker.sock"},
			{match: "ps -eo uid,user:32,args"},
		}}
		if _, err := newTestManager(runner).ListAllContainers(); err == nil || !strings.Contains(err.Error(), "failed to list docker containers") {
			t.Fatalf("expected aggregated error, got %v", err)
		}
	})
}

func TestManagerNilRunner(t *testing.T) {
	mgr := NewManager(nil, ssh.Config{})
	if _, err := mgr.ListImages(); err == nil || !strings.Contains(err.Error(), "command runner is nil") {
		t.Fatalf("expected nil-runner error, got %v", err)
	}
}
