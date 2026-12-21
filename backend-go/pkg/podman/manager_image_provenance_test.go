package podman

import (
	"testing"

	"air-traffic-control/backend/pkg/types"
)

func TestRegistryFromReference(t *testing.T) {
	cases := []struct {
		name string
		ref  string
		want string
	}{
		{"empty", "", ""},
		{"blank", "   ", ""},
		{"none", "<none>", ""},
		{"bare repository", "nginx", "docker.io"},
		{"bare repository with tag", "nginx:latest", "docker.io"},
		{"library namespace", "library/nginx:latest", "docker.io"},
		{"explicit docker.io", "docker.io/library/nginx:latest", "docker.io"},
		{"index.docker.io is normalized", "index.docker.io/library/nginx:latest", "docker.io"},
		{"ghcr with tag", "ghcr.io/braccae/postgresql:hard", "ghcr.io"},
		{"registry host is lowercased", "GHCR.IO/braccae/postgresql", "ghcr.io"},
		{"localhost with port", "localhost:5000/foo:latest", "localhost:5000"},
		{"localhost without port", "localhost/foo", "localhost"},
		{"registry host with port", "registry.example.com:8443/a/b:1", "registry.example.com:8443"},
		{"repo digest", "quay.io/a@sha256:abc", "quay.io"},
		{"digest without repository", "@sha256:abc", ""},
		{"surrounding spaces", "  docker.io/a/b  ", "docker.io"},
		{"multi component path", "a/b/c", "docker.io"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RegistryFromReference(tc.ref); got != tc.want {
				t.Errorf("RegistryFromReference(%q) = %q, want %q", tc.ref, got, tc.want)
			}
		})
	}
}

func parseSingleImage(t *testing.T, payload string) types.PodmanImage {
	t.Helper()
	images, err := parseImagesJSON(payload, "root", 0)
	if err != nil {
		t.Fatalf("parseImagesJSON(%s) returned an error: %v", payload, err)
	}
	if len(images) != 1 {
		t.Fatalf("parseImagesJSON(%s) returned %d images, want 1: %+v", payload, len(images), images)
	}
	return images[0]
}

func assertStringSlice(t *testing.T, label string, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s = %#v, want %#v", label, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s = %#v, want %#v", label, got, want)
		}
	}
}

func TestParseImagesJSONProvenance(t *testing.T) {
	t.Run("RepoTags are kept first and Names are appended", func(t *testing.T) {
		img := parseSingleImage(t, `[{"Id":"img-1","RepoTags":["docker.io/library/nginx:1.27"],"Names":["ghcr.io/other:latest"],"Size":1}]`)
		assertStringSlice(t, "RepoTags", img.RepoTags, []string{"docker.io/library/nginx:1.27", "ghcr.io/other:latest"})
		if img.Registry != "docker.io" {
			t.Errorf("Registry = %q, want docker.io (from the first tag)", img.Registry)
		}
		if img.Dangling {
			t.Errorf("image with tags must not be dangling: %+v", img)
		}
	})

	t.Run("Names are the CLI fallback and are not dangling", func(t *testing.T) {
		img := parseSingleImage(t, `[{"Id":"img-2","Names":["ghcr.io/braccae/postgresql:hard"],"Size":2}]`)
		assertStringSlice(t, "RepoTags", img.RepoTags, []string{"ghcr.io/braccae/postgresql:hard"})
		if img.Dangling {
			t.Errorf("an image known only through Names must not be dangling: %+v", img)
		}
		if img.Registry != "ghcr.io" {
			t.Errorf("Registry = %q, want ghcr.io", img.Registry)
		}
	})

	t.Run("Repository and Tag are a tag source when both are present", func(t *testing.T) {
		img := parseSingleImage(t, `[{"Id":"img-3","Repository":"quay.io/a","Tag":"1","Size":3}]`)
		assertStringSlice(t, "RepoTags", img.RepoTags, []string{"quay.io/a:1"})
		if img.Dangling || img.Registry != "quay.io" {
			t.Errorf("unexpected provenance: %+v", img)
		}
	})

	t.Run("Repository without Tag adds no tag", func(t *testing.T) {
		img := parseSingleImage(t, `[{"Id":"img-3b","Repository":"quay.io/a","Size":3}]`)
		assertStringSlice(t, "RepoTags", img.RepoTags, nil)
		if !img.Dangling {
			t.Errorf("image without tags must be dangling: %+v", img)
		}
	})

	t.Run("<none> is dropped from tags, names, repo digests and digest", func(t *testing.T) {
		img := parseSingleImage(t, `[{"Id":"img-4","RepoTags":["<none>"],"Names":["<none>"],"Repository":"<none>","Tag":"<none>","RepoDigests":["<none>"],"Digest":"<none>","Size":4}]`)
		assertStringSlice(t, "RepoTags", img.RepoTags, nil)
		assertStringSlice(t, "RepoDigests", img.RepoDigests, nil)
		if img.Digest != "" || img.Registry != "" {
			t.Errorf("expected empty digest and registry, got %+v", img)
		}
		if !img.Dangling {
			t.Errorf("image with only <none> references must be dangling: %+v", img)
		}
	})

	t.Run("duplicates are removed preserving first-seen order", func(t *testing.T) {
		img := parseSingleImage(t, `[{"Id":"img-5","RepoTags":["a:1","a:1"],"Names":["a:1","b:2"],"RepoDigests":["r.io/a@sha256:x","r.io/a@sha256:x"],"Size":5}]`)
		assertStringSlice(t, "RepoTags", img.RepoTags, []string{"a:1", "b:2"})
		assertStringSlice(t, "RepoDigests", img.RepoDigests, []string{"r.io/a@sha256:x"})
		if img.Registry != "r.io" {
			t.Errorf("Registry = %q, want r.io", img.Registry)
		}
	})

	t.Run("repo digest order is preserved and the first one wins", func(t *testing.T) {
		img := parseSingleImage(t, `[{"Id":"img-6","RepoDigests":["b.io/x@sha256:2","a.io/y@sha256:1"],"Size":6}]`)
		assertStringSlice(t, "RepoDigests", img.RepoDigests, []string{"b.io/x@sha256:2", "a.io/y@sha256:1"})
		if img.Registry != "b.io" {
			t.Errorf("Registry = %q, want b.io from the first repo digest", img.Registry)
		}
	})

	t.Run("the first repo digest outranks the first tag", func(t *testing.T) {
		img := parseSingleImage(t, `[{"Id":"img-7","RepoTags":["docker.io/a:1"],"RepoDigests":["ghcr.io/b@sha256:x"],"Size":7}]`)
		if img.Registry != "ghcr.io" {
			t.Errorf("Registry = %q, want ghcr.io", img.Registry)
		}
	})

	t.Run("the first tag is used when there is no repo digest", func(t *testing.T) {
		img := parseSingleImage(t, `[{"Id":"img-8","RepoTags":["quay.io/a:1","ghcr.io/b:2"],"Size":8}]`)
		if img.Registry != "quay.io" {
			t.Errorf("Registry = %q, want quay.io", img.Registry)
		}
	})

	t.Run("no references leaves the registry empty", func(t *testing.T) {
		img := parseSingleImage(t, `[{"Id":"img-9","Size":9}]`)
		if img.Registry != "" || img.Digest != "" || !img.Dangling {
			t.Errorf("unexpected provenance for a bare image: %+v", img)
		}
	})

	t.Run("a bare Digest never sets the registry", func(t *testing.T) {
		img := parseSingleImage(t, `[{"Id":"img-10","Digest":"sha256:deadbeef","Size":10}]`)
		if img.Digest != "sha256:deadbeef" {
			t.Errorf("Digest = %q, want sha256:deadbeef", img.Digest)
		}
		if img.Registry != "" {
			t.Errorf("Registry = %q, want empty: a bare digest has no repository", img.Registry)
		}
	})

	t.Run("references are trimmed", func(t *testing.T) {
		img := parseSingleImage(t, `[{"Id":"img-11","RepoTags":["  docker.io/a:1  "],"RepoDigests":[" ghcr.io/a@sha256:x "],"Size":11}]`)
		assertStringSlice(t, "RepoTags", img.RepoTags, []string{"docker.io/a:1"})
		assertStringSlice(t, "RepoDigests", img.RepoDigests, []string{"ghcr.io/a@sha256:x"})
		if img.Registry != "ghcr.io" {
			t.Errorf("Registry = %q, want ghcr.io", img.Registry)
		}
	})
}
