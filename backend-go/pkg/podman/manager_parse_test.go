package podman

import (
	"fmt"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/ssh"
)

func TestParseContainersJSON_FieldFallbacksAndFilters(t *testing.T) {
	out := `[
		{"Id":"mixed-id","Names":["/web"],"Image":"nginx","State":"running","Status":"healthy","Ports":[{"host_port":8080,"container_port":80}],"Pod":"p1"},
		{"ID":"upper-id","id":"ignored","Names":"/redis","ImageName":"redis:7","State":"running"},
		{"id":"lower-id","Names":[],"Image":"img"},
		{"Id":"podid-fallback","Pod":"","PodId":"pid-2","PodName":"pod-two","Labels":{"com.docker.compose.project":"stack","com.docker.compose.service":"svc","com.docker.compose.project.config_files":"/tmp/c.yml"}},
		{"Id":"podman-compose","Labels":{"io.podman.compose.project":"pstack"}},
		{"Id":"exited-ok","State":"exited","Status":"Exited (0) 2 hours ago"},
		{"Id":"up-status","State":"running","Status":"Up 2 hours"},
		{"Id":"combined","State":"configured","Status":"Created"},
		{"Id":"names-nonstring","Names":[123]},
		{"Id":"ports-string","Ports":"0.0.0.0:53->53/udp"},
		{"Id":"infra","IsInfra":true},
		{"Id":"pause-name","Names":["k8s_POD_pause"]},
		{"Id":"x-infra","Names":["foo-infra"]},
		{"Id":"pause-image","Image":"kube-pause:3.6"},
		{"Id":"podman-pause","Image":"podman-pause:4"}
	]`

	containers, err := parseContainersJSON(out, "deployer", 1000)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(containers) != 10 {
		t.Fatalf("expected 10 non-infra containers, got %d: %+v", len(containers), containers)
	}

	first := containers[0]
	if first.ID != "mixed-id" || first.Name != "web" || first.Image != "nginx" || first.Status != "running (healthy)" || first.Ports != "8080->80/tcp" || first.PodID != "p1" {
		t.Errorf("unexpected first container: %+v", first)
	}
	if !first.Rootless || first.User != "deployer" || first.UID != 1000 {
		t.Errorf("expected rootless ownership metadata, got %+v", first)
	}
	if containers[1].ID != "upper-id" || containers[1].Name != "redis" || containers[1].Image != "redis:7" || containers[1].Status != "running" {
		t.Errorf("unexpected uppercase/alt key container: %+v", containers[1])
	}
	if containers[2].ID != "lower-id" || containers[2].Name != "lower-id" {
		t.Errorf("expected name to default to id, got %+v", containers[2])
	}
	podC := containers[3]
	if podC.PodID != "pid-2" || podC.PodName != "pod-two" || podC.ComposeProject != "stack" || podC.ComposeService != "svc" || podC.ComposeConfigFiles != "/tmp/c.yml" {
		t.Errorf("unexpected pod/compose metadata: %+v", podC)
	}
	if containers[4].ComposeProject != "pstack" {
		t.Errorf("expected podman compose project fallback, got %+v", containers[4])
	}
	if containers[5].Status != "Exited (0) 2 hours ago" {
		t.Errorf("exited status must not be combined, got %q", containers[5].Status)
	}
	if containers[6].Status != "Up 2 hours" {
		t.Errorf("up status must not be combined, got %q", containers[6].Status)
	}
	if containers[7].Status != "configured (Created)" {
		t.Errorf("expected combined state/status, got %q", containers[7].Status)
	}
	if containers[8].Name != "names-nonstring" {
		t.Errorf("expected name fallback for non-string Names entry, got %+v", containers[8])
	}
	if containers[9].Ports != "0.0.0.0:53->53/udp" {
		t.Errorf("expected plain string ports, got %q", containers[9].Ports)
	}

	rootContainers, err := parseContainersJSON(`[{"Id":"root-c"}]`, "root", 0)
	if err != nil || len(rootContainers) != 1 {
		t.Fatalf("unexpected root parse result: %+v, %v", rootContainers, err)
	}
	if rootContainers[0].Rootless {
		t.Errorf("uid 0 container must not be marked rootless")
	}
}

func TestParseContainersJSON_EmptyNullAndInvalid(t *testing.T) {
	for _, in := range []string{"", "  ", "null"} {
		containers, err := parseContainersJSON(in, "root", 0)
		if err != nil || containers != nil {
			t.Errorf("parseContainersJSON(%q) = (%v, %v), want (nil, nil)", in, containers, err)
		}
	}
	if _, err := parseContainersJSON(`[{"Id":`, "alice", 1002); err == nil || !strings.Contains(err.Error(), "failed to parse containers json for user alice") {
		t.Errorf("expected contextual parse error, got %v", err)
	}
}

func TestExtractContainersFromProcesses(t *testing.T) {
	procs := []string{
		"/usr/bin/conmon --api-version 1 -c abc123 -n web",
		"/usr/bin/conmon --cid=def456 --name=db",
		"/usr/bin/conmon -cghi789",
		"/usr/bin/conmon -njkl012",
		"/usr/bin/conmon --cid mno345 --name api",
		"/usr/bin/conmon -c abc123 -n web",
		"nginx: worker process",
		"/usr/bin/conmon --api-version 1",
	}

	containers := extractContainersFromProcesses(procs, "deployer", 1000)
	if len(containers) != 5 {
		t.Fatalf("expected 5 deduplicated containers, got %d: %+v", len(containers), containers)
	}

	want := map[string]string{
		"abc123": "web",
		"def456": "db",
		"ghi789": "ghi789",
		"jkl012": "jkl012",
		"mno345": "api",
	}
	for _, c := range containers {
		if want[c.ID] != c.Name {
			t.Errorf("container %q has name %q, want %q", c.ID, c.Name, want[c.ID])
		}
		if c.Image != c.Name+":latest" || c.Status != "Running" || !c.Rootless || c.User != "deployer" || c.UID != 1000 {
			t.Errorf("unexpected container metadata: %+v", c)
		}
	}

	if got := extractContainersFromProcesses(nil, "root", 0); got != nil {
		t.Errorf("expected nil for no processes, got %+v", got)
	}
}

func TestListUserPods_FallbacksAndParsing(t *testing.T) {
	t.Run("empty output", func(t *testing.T) {
		runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) { return "", nil }}
		pods, err := NewManager(runner, ssh.Config{}).listUserPods("alice", 1000)
		if err != nil || pods != nil {
			t.Fatalf("expected (nil, nil), got (%+v, %v)", pods, err)
		}
	})

	t.Run("null output", func(t *testing.T) {
		runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) { return "null", nil }}
		pods, err := NewManager(runner, ssh.Config{}).listUserPods("alice", 1000)
		if err != nil || pods != nil {
			t.Fatalf("expected (nil, nil), got (%+v, %v)", pods, err)
		}
	})

	t.Run("invalid json", func(t *testing.T) {
		runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) { return `[`, nil }}
		_, err := NewManager(runner, ssh.Config{}).listUserPods("alice", 1000)
		if err == nil || !strings.Contains(err.Error(), "failed to parse pods json for user alice") {
			t.Fatalf("expected parse error, got %v", err)
		}
	})

	t.Run("su fallback", func(t *testing.T) {
		runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) {
			if strings.HasPrefix(cmd, "su - alice") {
				return `[{"Id":"p1","Name":"one","Status":"Running"}]`, nil
			}
			return "", fmt.Errorf("socket unavailable")
		}}
		pods, err := NewManager(runner, ssh.Config{}).listUserPods("alice", 1000)
		if err != nil || len(pods) != 1 || pods[0].ID != "p1" || pods[0].Name != "one" || !pods[0].Rootless {
			t.Fatalf("unexpected su fallback result: %+v, %v", pods, err)
		}
	})

	t.Run("direct fallback with id variants", func(t *testing.T) {
		runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) {
			if strings.HasPrefix(cmd, "XDG_RUNTIME_DIR=/run/user/1000 podman pod ps") {
				return `[{"ID":"p2"},{"id":"p3"},{"Id":"p4"}]`, nil
			}
			return "", fmt.Errorf("unavailable")
		}}
		pods, err := NewManager(runner, ssh.Config{}).listUserPods("alice", 1000)
		if err != nil || len(pods) != 3 {
			t.Fatalf("unexpected direct fallback result: %+v, %v", pods, err)
		}
		if pods[0].ID != "p2" || pods[1].ID != "p3" || pods[2].ID != "p4" {
			t.Errorf("unexpected id fallbacks: %+v", pods)
		}
	})

	t.Run("all commands fail", func(t *testing.T) {
		runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) {
			return "", fmt.Errorf("no podman")
		}}
		_, err := NewManager(runner, ssh.Config{}).listUserPods("alice", 1000)
		if err == nil || !strings.Contains(err.Error(), "no podman") {
			t.Fatalf("expected final runner error, got %v", err)
		}
	})
}

func TestListUserContainers_FallbacksAndParsing(t *testing.T) {
	t.Run("su fallback", func(t *testing.T) {
		runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) {
			if strings.HasPrefix(cmd, "su - alice") {
				return `[{"Id":"c1","Names":["web"]}]`, nil
			}
			return "", fmt.Errorf("socket unavailable")
		}}
		containers, err := NewManager(runner, ssh.Config{}).listUserContainers("alice", 1000)
		if err != nil || len(containers) != 1 || containers[0].ID != "c1" || containers[0].Name != "web" {
			t.Fatalf("unexpected su fallback result: %+v, %v", containers, err)
		}
	})

	t.Run("direct fallback", func(t *testing.T) {
		runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) {
			if strings.HasPrefix(cmd, "XDG_RUNTIME_DIR=/run/user/1000 podman ps") {
				return `[{"Id":"c2","Names":["db"]}]`, nil
			}
			return "", fmt.Errorf("unavailable")
		}}
		containers, err := NewManager(runner, ssh.Config{}).listUserContainers("alice", 1000)
		if err != nil || len(containers) != 1 || containers[0].ID != "c2" {
			t.Fatalf("unexpected direct fallback result: %+v, %v", containers, err)
		}
	})

	t.Run("all commands fail", func(t *testing.T) {
		runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) {
			return "", fmt.Errorf("no podman")
		}}
		_, err := NewManager(runner, ssh.Config{}).listUserContainers("alice", 1000)
		if err == nil || !strings.Contains(err.Error(), "no podman") {
			t.Fatalf("expected final runner error, got %v", err)
		}
	})

	t.Run("parse error propagates", func(t *testing.T) {
		runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) {
			return `{not-json`, nil
		}}
		_, err := NewManager(runner, ssh.Config{}).listUserContainers("alice", 1000)
		if err == nil || !strings.Contains(err.Error(), "failed to parse containers json") {
			t.Fatalf("expected parse error, got %v", err)
		}
	})
}
