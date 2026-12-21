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

type orderedRunner struct {
	rules []imageRule
	calls []string
}

func (o *orderedRunner) RunCommand(ctx context.Context, cmd string) (string, error) {
	o.calls = append(o.calls, cmd)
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

func TestPodmanPlugin_ReadIncludesImagePrunePlan(t *testing.T) {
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
	plan, ok := raw.(map[string]any)["imagePrunePlan"].(pkgpodman.PrunePlan)
	if !ok {
		t.Fatalf("expected a PrunePlan payload, got %T", raw.(map[string]any)["imagePrunePlan"])
	}
	if plan.Policy != "dangling-only" {
		t.Errorf("Policy = %q, want dangling-only", plan.Policy)
	}
	if plan.PlanHash == "" {
		t.Error("expected a non-empty PlanHash")
	}
}

// twelveImagesJSON returns 12 distinct images with increasing sizes.
func twelveImagesJSON() string {
	rows := make([]string, 0, 12)
	for i := 1; i <= 12; i++ {
		rows = append(rows, fmt.Sprintf(`{"Id":"%064x","RepoTags":["img%d:latest"],"Size":%d}`, i, i, i*10))
	}
	return "[" + strings.Join(rows, ",") + "]"
}

func countImageHistoryCalls(calls []string) int {
	count := 0
	for _, cmd := range calls {
		if strings.Contains(cmd, "image history") {
			count++
		}
	}
	return count
}

func TestPodmanPlugin_ReadImageHistoryIsBounded(t *testing.T) {
	runner := &orderedRunner{rules: []imageRule{
		{cmdMatches("/run/podman/podman.sock", "/v4.0.0/libpod/images/json"), twelveImagesJSON(), nil},
		{cmdMatches("/v4.0.0/libpod/images/", "/history"), `[{"Id":"layer","Size":1}]`, nil},
		{cmdMatches("/v4.0.0/libpod/containers/json?all=true"), `[]`, nil},
		{cmdMatches("/v4.0.0/libpod/pods/json"), `[]`, nil},
		{cmdMatches("ps -eo"), "", nil},
	}}

	raw, err := podmanReader(t).Read(context.Background(), runner, plugin.HostFacts{NodeID: "node-1", OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read failed: %v", err)
	}
	data := raw.(map[string]any)
	layers, ok := data["imageLayers"].(map[string][]types.PodmanImageLayer)
	if !ok || len(layers) != 10 {
		t.Fatalf("expected history for 10 images, got %T with %d entries", data["imageLayers"], len(layers))
	}
	if got := countImageHistoryCalls(runner.calls); got != 10 {
		t.Errorf("expected exactly 10 history commands for 12 images, got %d", got)
	}
}

func TestPodmanPlugin_ReadImageHistoryFailureIsSkipped(t *testing.T) {
	runner := &orderedRunner{rules: []imageRule{
		{cmdMatches("/run/podman/podman.sock", "/v4.0.0/libpod/images/json"), twelveImagesJSON(), nil},
		{cmdMatches("/v4.0.0/libpod/images/", "/history"), "", fmt.Errorf("history unavailable")},
		{cmdMatches("/v4.0.0/libpod/containers/json?all=true"), `[]`, nil},
		{cmdMatches("/v4.0.0/libpod/pods/json"), `[]`, nil},
		{cmdMatches("ps -eo"), "", nil},
	}}

	raw, err := podmanReader(t).Read(context.Background(), runner, plugin.HostFacts{NodeID: "node-1", OSFamily: "linux"})
	if err != nil {
		t.Fatalf("failing layer history must not fail Read, got: %v", err)
	}
	data := raw.(map[string]any)
	layers, ok := data["imageLayers"].(map[string][]types.PodmanImageLayer)
	if !ok || layers == nil {
		t.Fatalf("expected an empty (non-nil) imageLayers map, got %T", data["imageLayers"])
	}
	if len(layers) != 0 {
		t.Errorf("expected no layer entry, got %+v", layers)
	}
}

func TestPodmanPlugin_ReadIncludesImageLayers(t *testing.T) {
	runner := &orderedRunner{rules: []imageRule{
		{cmdMatches("/run/podman/podman.sock", "/v4.0.0/libpod/images/json"), pluginImage, nil},
		{cmdMatches("/v4.0.0/libpod/images/", "/history"), `[{"Id":"layer-1","CreatedBy":"RUN x","Size":10},{"ID":"layer-2","Size":"20"}]`, nil},
		{cmdMatches("/v4.0.0/libpod/containers/json?all=true"), pluginCont, nil},
		{cmdMatches("/v4.0.0/libpod/pods/json"), `[]`, nil},
		{cmdMatches("ps -eo"), "", nil},
	}}

	raw, err := podmanReader(t).Read(context.Background(), runner, plugin.HostFacts{NodeID: "node-1", OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read failed: %v", err)
	}
	data := raw.(map[string]any)
	layers, ok := data["imageLayers"].(map[string][]types.PodmanImageLayer)
	if !ok {
		t.Fatalf("expected imageLayers map, got %T", data["imageLayers"])
	}
	history := layers[pluginImageID]
	if len(history) != 2 || history[0].ID != "layer-1" || history[1].Size != 20 {
		t.Errorf("unexpected layer history: %+v", history)
	}
}

func TestPodmanPlugin_ReadEmptyImageHistoryIsSkipped(t *testing.T) {
	runner := &orderedRunner{rules: []imageRule{
		{cmdMatches("/run/podman/podman.sock", "/v4.0.0/libpod/images/json"), pluginImage, nil},
		{cmdMatches("/v4.0.0/libpod/images/", "/history"), `[]`, nil},
		{cmdMatches("/v4.0.0/libpod/containers/json?all=true"), pluginCont, nil},
		{cmdMatches("/v4.0.0/libpod/pods/json"), `[]`, nil},
		{cmdMatches("ps -eo"), "", nil},
	}}

	raw, err := podmanReader(t).Read(context.Background(), runner, plugin.HostFacts{NodeID: "node-1", OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read failed: %v", err)
	}
	layers := raw.(map[string]any)["imageLayers"].(map[string][]types.PodmanImageLayer)
	if _, exists := layers[pluginImageID]; exists {
		t.Errorf("empty history must not add an entry, got %+v", layers)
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
