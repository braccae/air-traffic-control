package podman

import (
	"testing"

	"air-traffic-control/backend/pkg/types"
)

const (
	usageImageID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	otherImageID = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
)

func rootImage(id string, size int64, tags ...string) types.PodmanImage {
	return types.PodmanImage{ID: id, RepoTags: tags, Size: size, Dangling: len(tags) == 0, User: "root", UID: 0, Rootless: false}
}

func rootContainer(name, image string) types.PodmanContainer {
	return types.PodmanContainer{ID: "c-" + name, Name: name, Image: image, User: "root", UID: 0, Rootless: false}
}

func TestClassifyImages_MatchingForms(t *testing.T) {
	tags := []string{"docker.io/library/alpine:3.20"}
	cases := []struct {
		name         string
		containerRef string
		imageID      string
		imageTags    []string
		wantInUse    bool
	}{
		{"tag match", "docker.io/library/alpine:3.20", usageImageID, tags, true},
		{"full ID match", usageImageID, usageImageID, tags, true},
		{"short ID match", usageImageID[:12], usageImageID, tags, true},
		{"normalized container ref matches full tag", "alpine:3.20", usageImageID, tags, true},
		{"normalized tag matches short container ref", "docker.io/library/alpine:3.20", usageImageID, []string{"alpine:3.20"}, true},
		{"unrelated ref does not match", "redis:7", usageImageID, tags, false},
		{"short image ID never matches on substring only", "0123456789", "shortid", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			usages, summary := ClassifyImages(
				[]types.PodmanImage{rootImage(tc.imageID, 100, tc.imageTags...)},
				[]types.PodmanContainer{rootContainer("web", tc.containerRef)},
			)
			if len(usages) != 1 {
				t.Fatalf("expected 1 usage, got %d", len(usages))
			}
			if usages[0].InUse != tc.wantInUse {
				t.Errorf("InUse = %v, want %v (usedBy=%v)", usages[0].InUse, tc.wantInUse, usages[0].UsedBy)
			}
			if tc.wantInUse && summary.InUse != 1 {
				t.Errorf("expected summary.InUse 1, got %+v", summary)
			}
			if !tc.wantInUse && summary.Unused != 1 {
				t.Errorf("expected summary.Unused 1, got %+v", summary)
			}
		})
	}
}

func TestClassifyImages_CrossStoreDoesNotMatch(t *testing.T) {
	rootfulImage := rootImage(usageImageID, 100, "alpine:3.20")
	deployerContainer := types.PodmanContainer{
		ID: "c1", Name: "web", Image: "alpine:3.20",
		User: "deployer", UID: 1000, Rootless: true,
	}
	deployerImage := types.PodmanImage{
		ID: otherImageID, RepoTags: []string{"alpine:3.20"}, Size: 100,
		User: "deployer", UID: 1000, Rootless: true,
	}
	aliceContainer := types.PodmanContainer{
		ID: "c2", Name: "db", Image: "alpine:3.20",
		User: "alice", UID: 1001, Rootless: true,
	}
	usages, summary := ClassifyImages(
		[]types.PodmanImage{rootfulImage, deployerImage},
		[]types.PodmanContainer{deployerContainer, aliceContainer},
	)
	if len(usages) != 2 {
		t.Fatalf("expected 2 usages, got %d", len(usages))
	}
	if usages[0].InUse {
		t.Errorf("rootful image must not be marked used by a rootless container with the same tag: %+v", usages[0])
	}
	if !usages[1].InUse || len(usages[1].UsedBy) != 1 || usages[1].UsedBy[0] != "web" {
		t.Errorf("deployer image must only be used by deployer's container, got %+v", usages[1])
	}
	if summary.InUse != 1 || summary.Unused != 1 || summary.ReclaimableBytes != 100 {
		t.Errorf("unexpected summary: %+v", summary)
	}
}

func TestClassifyImages_DanglingImages(t *testing.T) {
	usages, summary := ClassifyImages(
		[]types.PodmanImage{
			{ID: usageImageID, Size: 50, Dangling: true, User: "root"},
			{ID: otherImageID, RepoTags: []string{"", "  "}, Size: 25, User: "root"},
		},
		nil,
	)
	if len(usages) != 2 {
		t.Fatalf("expected 2 usages, got %d", len(usages))
	}
	if summary.Dangling != 2 {
		t.Errorf("expected 2 dangling images (no usable tags), got %+v", summary)
	}
	if summary.Unused != 2 || summary.ReclaimableBytes != 75 {
		t.Errorf("dangling images are unused and reclaimable, got %+v", summary)
	}
}

func TestClassifyImages_SharedImageListsEachContainerOnce(t *testing.T) {
	containerA := rootContainer("web", "alpine:3.20")
	containerB := rootContainer("worker", "alpine:3.20")
	duplicateA := containerA
	duplicateA.ID = "c-web-2"

	usages, _ := ClassifyImages(
		[]types.PodmanImage{rootImage(usageImageID, 100, "alpine:3.20")},
		[]types.PodmanContainer{containerB, containerA, duplicateA},
	)
	if len(usages) != 1 {
		t.Fatalf("expected one usage entry for the shared image, got %d", len(usages))
	}
	usedBy := usages[0].UsedBy
	if len(usedBy) != 2 || usedBy[0] != "web" || usedBy[1] != "worker" {
		t.Errorf("expected sorted deduped UsedBy [web worker], got %v", usedBy)
	}
}

func TestClassifyImages_SummaryTotals(t *testing.T) {
	images := []types.PodmanImage{
		rootImage(usageImageID, 300, "alpine:3.20"),
		rootImage(otherImageID, 200, "redis:7"),
		{ID: "dangling1", Size: 100, Dangling: true, User: "root"},
	}
	containers := []types.PodmanContainer{
		rootContainer("web", "alpine:3.20"),
		{ID: "c-noname", Image: "redis:7", User: "root"},
		rootContainer("empty-ref", ""),
	}

	usages, summary := ClassifyImages(images, containers)
	if len(usages) != 3 {
		t.Fatalf("expected 3 usages, got %d", len(usages))
	}
	if summary.Total != 3 || summary.InUse != 2 || summary.Unused != 1 || summary.Dangling != 1 {
		t.Errorf("unexpected counts: %+v", summary)
	}
	if summary.TotalBytes != 600 {
		t.Errorf("expected TotalBytes 600, got %d", summary.TotalBytes)
	}
	if summary.ReclaimableBytes != 100 {
		t.Errorf("expected ReclaimableBytes 100 (upper bound), got %d", summary.ReclaimableBytes)
	}
}

func TestClassifyImages_OrderingBySizeThenID(t *testing.T) {
	images := []types.PodmanImage{
		{ID: "bbb", Size: 10, User: "root"},
		{ID: "aaa", Size: 10, User: "root"},
		{ID: "ccc", Size: 99, User: "root"},
	}
	usages, _ := ClassifyImages(images, nil)
	got := []string{usages[0].Image.ID, usages[1].Image.ID, usages[2].Image.ID}
	want := []string{"ccc", "aaa", "bbb"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ordering = %v, want %v", got, want)
		}
	}
}

func TestClassifyImages_EmptyInputs(t *testing.T) {
	usages, summary := ClassifyImages(nil, nil)
	if len(usages) != 0 {
		t.Errorf("expected no usages, got %+v", usages)
	}
	if summary != (ImageSummary{}) {
		t.Errorf("expected zero summary, got %+v", summary)
	}
}
