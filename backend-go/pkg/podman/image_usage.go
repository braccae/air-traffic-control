package podman

import (
	"sort"
	"strings"

	"air-traffic-control/backend/pkg/types"
)

// ImageUsage describes one Podman image and whether any container in the same
// image store references it.
type ImageUsage struct {
	Image  types.PodmanImage `json:"image"`
	InUse  bool              `json:"inUse"`
	UsedBy []string          `json:"usedBy,omitempty"`
}

// ImageSummary aggregates image counts and bytes for one host.
type ImageSummary struct {
	Total      int   `json:"total"`
	InUse      int   `json:"inUse"`
	Unused     int   `json:"unused"`
	Dangling   int   `json:"dangling"`
	TotalBytes int64 `json:"totalBytes"`
	// ReclaimableBytes is an upper bound on the space that removing every
	// unused image could free: image layers are shared between images (and
	// with running containers), so the real saving is usually smaller.
	ReclaimableBytes int64 `json:"reclaimableBytes"`
}

// ClassifyImages matches images against containers of the same Podman store
// and summarizes which images are unused. The result is ordered by size
// descending, then ID ascending, so listings are deterministic.
func ClassifyImages(images []types.PodmanImage, containers []types.PodmanContainer) ([]ImageUsage, ImageSummary) {
	usages := make([]ImageUsage, 0, len(images))
	var summary ImageSummary

	for _, img := range images {
		tags := nonEmptyTags(img.RepoTags)
		usage := ImageUsage{Image: img}
		seenNames := make(map[string]bool)
		for _, c := range containers {
			if !sameImageStore(img, c) || !containerReferencesImage(c.Image, img.ID, tags) {
				continue
			}
			usage.InUse = true
			if c.Name != "" && !seenNames[c.Name] {
				seenNames[c.Name] = true
				usage.UsedBy = append(usage.UsedBy, c.Name)
			}
		}
		sort.Strings(usage.UsedBy)

		summary.Total++
		summary.TotalBytes += img.Size
		if usage.InUse {
			summary.InUse++
		} else {
			summary.Unused++
			summary.ReclaimableBytes += img.Size
		}
		if len(tags) == 0 {
			summary.Dangling++
		}
		usages = append(usages, usage)
	}

	sort.SliceStable(usages, func(i, j int) bool {
		if usages[i].Image.Size != usages[j].Image.Size {
			return usages[i].Image.Size > usages[j].Image.Size
		}
		return usages[i].Image.ID < usages[j].Image.ID
	})

	return usages, summary
}

// sameImageStore reports whether an image and a container belong to the same
// Podman store. The rootful store never matches rootless containers, and one
// user's store never matches another user's containers, even when tag or ID
// are identical.
func sameImageStore(img types.PodmanImage, c types.PodmanContainer) bool {
	return img.Rootless == c.Rootless && img.User == c.User && img.UID == c.UID
}

// containerReferencesImage reports whether a container's image reference
// points at the given image: by tag, full image ID, 12-char short ID, or by a
// normalized tag (leading docker.io/ and then library/ stripped).
func containerReferencesImage(ref string, imageID string, tags []string) bool {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return false
	}
	if ref == imageID {
		return true
	}
	if len(imageID) >= 12 && ref == imageID[:12] {
		return true
	}
	normalizedRef := normalizeImageTag(ref)
	for _, tag := range tags {
		if ref == tag || normalizedRef == normalizeImageTag(tag) {
			return true
		}
	}
	return false
}

func normalizeImageTag(tag string) string {
	tag = strings.TrimPrefix(strings.TrimSpace(tag), "docker.io/")
	return strings.TrimPrefix(tag, "library/")
}

func nonEmptyTags(tags []string) []string {
	var out []string
	for _, tag := range tags {
		if trimmed := strings.TrimSpace(tag); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
