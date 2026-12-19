package docker_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func TestDockerProbe_NilRunnerIsOffline(t *testing.T) {
	det, err := dockerPlugin(t).Probe(context.Background(), nil, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if det.Detected || det.Status != "OFFLINE" || det.Error == "" {
		t.Fatalf("expected explicit OFFLINE detection, got %+v", det)
	}
}

func TestDockerProbe_RejectsPodmanVersionOutput(t *testing.T) {
	r := &fakeRunner{rules: []*fakeRule{
		{match: "(docker --version", out: "podman version 5.2.0"},
	}}
	det, err := dockerPlugin(t).Probe(context.Background(), r, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if det.Detected || det.Status != "UNAVAILABLE" || !strings.Contains(det.Details, "podman") {
		t.Fatalf("expected podman-docker emulation to be rejected, got %+v", det)
	}
}

func TestDockerProbe_RejectsPodmanSocket(t *testing.T) {
	r := &fakeRunner{rules: []*fakeRule{
		{match: "http://localhost/version", out: `{"Platform":{"Name":"Podman Engine"},"Version":"5.2.0"}`},
	}}
	det, err := dockerPlugin(t).Probe(context.Background(), r, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if det.Detected || det.Status != "UNAVAILABLE" || !strings.Contains(det.Details, "/var/run/docker.sock") {
		t.Fatalf("expected podman socket emulation to be rejected, got %+v", det)
	}
}

func TestDockerProbe_MissingSocketAndBinary(t *testing.T) {
	r := &fakeRunner{rules: []*fakeRule{
		{match: "command -v docker", err: errors.New("exit status 1")},
	}}
	det, err := dockerPlugin(t).Probe(context.Background(), r, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if det.Detected || det.Status != "UNAVAILABLE" || !strings.Contains(det.Error, "not found") {
		t.Fatalf("expected UNAVAILABLE when socket and docker binary are missing, got %+v", det)
	}
}

func TestDockerProbe_EmptyDockerBinaryPath(t *testing.T) {
	r := &fakeRunner{rules: []*fakeRule{
		{match: "command -v docker", out: "  \n"},
	}}
	det, err := dockerPlugin(t).Probe(context.Background(), r, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if det.Detected || det.Status != "UNAVAILABLE" {
		t.Fatalf("expected UNAVAILABLE for blank docker path, got %+v", det)
	}
}

func TestDockerProbe_PlainTextVersionAndNonNumericCount(t *testing.T) {
	r := &fakeRunner{rules: []*fakeRule{
		{match: "http://localhost/version", out: "27.3.1\n"},
		{match: "http://localhost/containers/json?all=1", out: "alpha beta\n"},
	}}
	det, err := dockerPlugin(t).Probe(context.Background(), r, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !det.Detected || det.Status != "2 container(s)" {
		t.Fatalf("expected container count from whitespace-separated CLI output, got %+v", det)
	}
}

func TestDockerProbe_NumericContainerCount(t *testing.T) {
	r := &fakeRunner{rules: []*fakeRule{
		{match: "http://localhost/version", out: "27.3.1"},
		{match: "http://localhost/containers/json?all=1", out: "3\n"},
	}}
	det, err := dockerPlugin(t).Probe(context.Background(), r, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !det.Detected || det.Status != "3 container(s)" {
		t.Fatalf("expected numeric container count, got %+v", det)
	}
	if r.hits("| wc -l") != 0 {
		t.Fatalf("fallback wc -l should not run when the socket count is non-zero")
	}
}

func TestDockerProbe_ZeroCountFallsBackToCLI(t *testing.T) {
	r := &fakeRunner{rules: []*fakeRule{
		{match: "http://localhost/version", out: "27.3.1"},
		{match: "http://localhost/containers/json?all=1", out: "0\n"},
		{match: "| wc -l", out: "4\n"},
	}}
	det, err := dockerPlugin(t).Probe(context.Background(), r, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !det.Detected || det.Status != "4 container(s)" {
		t.Fatalf("expected fallback CLI count, got %+v", det)
	}
}

func TestDockerProbe_CountCommandsFail(t *testing.T) {
	r := &fakeRunner{rules: []*fakeRule{
		{match: "http://localhost/version", out: "27.3.1"},
		{match: "http://localhost/containers/json?all=1", err: errors.New("socket refused")},
		{match: "| wc -l", err: errors.New("docker unavailable")},
	}}
	det, err := dockerPlugin(t).Probe(context.Background(), r, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !det.Detected || det.Status != "0 container(s)" {
		t.Fatalf("expected detected engine with zero containers when counts fail, got %+v", det)
	}
}

func TestDockerProbe_JSONObjectCountFallsBack(t *testing.T) {
	r := &fakeRunner{rules: []*fakeRule{
		{match: "http://localhost/version", out: "27.3.1"},
		{match: "http://localhost/containers/json?all=1", out: `{"message":"no containers"}`},
		{match: "| wc -l", out: "1\n"},
	}}
	det, err := dockerPlugin(t).Probe(context.Background(), r, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !det.Detected || det.Status != "1 container(s)" {
		t.Fatalf("expected fallback count for empty JSON object, got %+v", det)
	}
}
