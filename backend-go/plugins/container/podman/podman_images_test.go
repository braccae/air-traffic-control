package podman_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	pkgpodman "air-traffic-control/backend/pkg/podman"
	"air-traffic-control/backend/pkg/types"
)

const (
	pluginImageID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	pluginImage   = `[{"Id":"` + pluginImageID + `","RepoTags":["docker.io/library/alpine:3.20"],"Size":123}]`
	pluginCont    = `[{"Id":"c1","Names":["web"],"Image":"alpine:3.20","State":"running","Status":"Up 1h"}]`
)

type imageRule struct {
	match func(cmd string) bool
	out   string
	err   error
}

type orderedRunner struct{ rules []imageRule }

func (o *orderedRunner) RunCommand(ctx context.Context, cmd string) (string, error) {
	for _, rule := range o.rules {
		if rule.match(cmd) {
			return rule.out, rule.err
		}
	}
	return "", nil
}

// cmdMatches reports whether the command contains every given fragment.
func cmdMatches(parts ...string) func(string) bool {
	return func(cmd string) bool {
		for _, part := range parts {
			if !strings.Contains(cmd, part) {
				return false
			}
		}
		return true
	}
}

func podmanReader(t *testing.T) plugin.Reader {
	t.Helper()
	p, ok := plugin.Get("container/podman")
	if !ok {
		t.Fatalf("container/podman not registered")
	}
	reader, ok := p.(plugin.Reader)
	if !ok {
		t.Fatalf("container/podman does not implement plugin.Reader")
	}
	return reader
}

func TestPodmanPlugin_ReadIncludesImagesAndSummary(t *testing.T) {
	runner := &orderedRunner{rules: []imageRule{
		{cmdMatches("/run/podman/podman.sock", "/v4.0.0/libpod/images/json"), pluginImage, nil},
		{cmdMatches("/v4.0.0/libpod/containers/json?all=true"), pluginCont, nil},
		{cmdMatches("/v4.0.0/libpod/pods/json"), `[]`, nil},
		{cmdMatches("ps -eo"), "", nil},
	}}

	raw, err := podmanReader(t).Read(context.Background(), runner, plugin.HostFacts{NodeID: "node-1", OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read failed: %v", err)
	}
	data, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any from Read, got %T", raw)
	}

	images, ok := data["images"].([]types.PodmanImage)
	if !ok || len(images) != 1 {
		t.Fatalf("expected one image in Read output, got %T %+v", data["images"], data["images"])
	}
	if images[0].ID != pluginImageID || images[0].User != "root" || images[0].Rootless {
		t.Errorf("unexpected image metadata: %+v", images[0])
	}

	usages, ok := data["imageUsages"].([]pkgpodman.ImageUsage)
	if !ok || len(usages) != 1 {
		t.Fatalf("expected one image usage, got %T %+v", data["imageUsages"], data["imageUsages"])
	}
	if !usages[0].InUse || len(usages[0].UsedBy) != 1 || usages[0].UsedBy[0] != "web" {
		t.Errorf("expected the image to be used by web, got %+v", usages[0])
	}

	summary, ok := data["imageSummary"].(pkgpodman.ImageSummary)
	if !ok {
		t.Fatalf("expected ImageSummary, got %T", data["imageSummary"])
	}
	if summary.Total != 1 || summary.InUse != 1 || summary.Unused != 0 || summary.TotalBytes != 123 || summary.ReclaimableBytes != 0 {
		t.Errorf("unexpected image summary: %+v", summary)
	}
}

func TestPodmanPlugin_ReadImageCollectionFailureIsNonFatal(t *testing.T) {
	runner := &orderedRunner{rules: []imageRule{
		{cmdMatches("/v4.0.0/libpod/images/json"), "", fmt.Errorf("podman images unavailable")},
		{cmdMatches("ps -eo"), "", nil},
	}}

	raw, err := podmanReader(t).Read(context.Background(), runner, plugin.HostFacts{NodeID: "node-1", OSFamily: "linux"})
	if err != nil {
		t.Fatalf("image collection errors must not fail Read, got: %v", err)
	}
	data, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any from Read, got %T", raw)
	}

	images, ok := data["images"].([]types.PodmanImage)
	if !ok || len(images) != 0 {
		t.Errorf("expected empty images, got %T %+v", data["images"], data["images"])
	}
	usages, ok := data["imageUsages"].([]pkgpodman.ImageUsage)
	if !ok || len(usages) != 0 {
		t.Errorf("expected empty image usages, got %T %+v", data["imageUsages"], data["imageUsages"])
	}
	summary, ok := data["imageSummary"].(pkgpodman.ImageSummary)
	if !ok || summary != (pkgpodman.ImageSummary{}) {
		t.Errorf("expected zero image summary, got %T %+v", data["imageSummary"], data["imageSummary"])
	}
}
