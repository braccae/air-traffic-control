package podman

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/ssh"
)

const socketImageID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const cliImageID = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

func TestParseImagesJSON_SocketPayload(t *testing.T) {
	images, err := parseImagesJSON(
		`[{"Id":"`+socketImageID+`","RepoTags":["docker.io/library/alpine:3.20"],"Size":123}]`,
		"root", 0,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(images) != 1 {
		t.Fatalf("expected 1 image, got %d: %+v", len(images), images)
	}
	img := images[0]
	if img.ID != socketImageID || len(img.RepoTags) != 1 || img.RepoTags[0] != "docker.io/library/alpine:3.20" {
		t.Errorf("unexpected image identity/tags: %+v", img)
	}
	if img.Size != 123 || img.Dangling {
		t.Errorf("expected size 123 and non-dangling, got %+v", img)
	}
	if img.User != "root" || img.UID != 0 || img.Rootless {
		t.Errorf("expected rootful ownership metadata, got %+v", img)
	}
}

func TestParseImagesJSON_CLINullTagsAndNumericStringSize(t *testing.T) {
	images, err := parseImagesJSON(`[{"Id":"`+cliImageID+`","RepoTags":null,"Size":"456"}]`, "root", 0)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(images) != 1 {
		t.Fatalf("expected 1 image, got %d", len(images))
	}
	if images[0].Size != 456 {
		t.Errorf("expected numeric-string size 456, got %d", images[0].Size)
	}
	if !images[0].Dangling || len(images[0].RepoTags) != 0 {
		t.Errorf("expected null tags to mean dangling, got %+v", images[0])
	}
}

func TestParseImagesJSON_IDVariantsAndMalformedRows(t *testing.T) {
	images, err := parseImagesJSON(`[
		{"RepoTags":["no-id"],"Size":1},
		{"ID":"upper-id","Size":2},
		{"id":"lower-id","Size":3},
		{"Id":"mixed-id","RepoTags":["","  ","docker.io/library/alpine:3.20"],"Size":4}
	]`, "deployer", 1000)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(images) != 3 {
		t.Fatalf("expected the ID-less row to be skipped, got %d images: %+v", len(images), images)
	}
	if images[0].ID != "upper-id" || images[1].ID != "lower-id" || images[2].ID != "mixed-id" {
		t.Errorf("unexpected ID fallbacks: %+v", images)
	}
	if len(images[2].RepoTags) != 1 || images[2].RepoTags[0] != "docker.io/library/alpine:3.20" {
		t.Errorf("expected empty tags to be dropped, got %+v", images[2].RepoTags)
	}
	if images[2].Dangling {
		t.Errorf("image with a real tag must not be dangling")
	}
	if !images[0].Rootless || images[0].User != "deployer" || images[0].UID != 1000 {
		t.Errorf("expected rootless ownership metadata, got %+v", images[0])
	}
}

func TestParseImagesJSON_EmptyNullAndInvalid(t *testing.T) {
	for _, in := range []string{"", "  ", "null"} {
		images, err := parseImagesJSON(in, "root", 0)
		if err != nil || images != nil {
			t.Errorf("parseImagesJSON(%q) = (%v, %v), want (nil, nil)", in, images, err)
		}
	}
	if _, err := parseImagesJSON(`[{"Id":`, "alice", 1002); err == nil || !strings.Contains(err.Error(), "failed to parse images json for user alice") {
		t.Errorf("expected contextual parse error, got %v", err)
	}
}

func TestParseImageSize(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want int64
	}{
		{"missing", "", 0},
		{"null", "null", 0},
		{"number", "123", 123},
		{"fractional number", "123.9", 123},
		{"numeric string", `"456"`, 456},
		{"float string", `"789.5"`, 789},
		{"invalid string", `"huge"`, 0},
		{"bool", "true", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseImageSize(json.RawMessage(tc.raw)); got != tc.want {
				t.Errorf("parseImageSize(%q) = %d, want %d", tc.raw, got, tc.want)
			}
		})
	}
}

func TestListImages_RootStore(t *testing.T) {
	runner := &mockRunner{
		handler: func(cfg ssh.Config, cmd string) (string, error) {
			if strings.Contains(cmd, "/run/podman/podman.sock") && strings.Contains(cmd, "/v4.0.0/libpod/images/json") {
				return `[{"Id":"` + socketImageID + `","RepoTags":["docker.io/library/alpine:3.20"],"Size":123}]`, nil
			}
			return "", fmt.Errorf("unexpected command: %s", cmd)
		},
	}

	images, err := NewManager(runner, ssh.Config{}).ListImages()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(images) != 1 || images[0].ID != socketImageID || images[0].User != "root" || images[0].Rootless {
		t.Errorf("unexpected root images: %+v", images)
	}
}

func TestListImages_CommandError(t *testing.T) {
	runner := &mockRunner{
		handler: func(cfg ssh.Config, cmd string) (string, error) {
			return "", fmt.Errorf("ssh: connection refused")
		},
	}
	if _, err := NewManager(runner, ssh.Config{}).ListImages(); err == nil || !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("expected command error, got %v", err)
	}
}

// imagesAndProbeRunner answers the root/user image commands and the
// ProbeUnprivilegedUsers discovery commands for one rootless user.
func imagesAndProbeRunner(rootImages func() (string, error), userImages func() (string, error)) *mockRunner {
	return &mockRunner{
		handler: func(cfg ssh.Config, cmd string) (string, error) {
			switch {
			case strings.Contains(cmd, "/run/podman/podman.sock") && strings.Contains(cmd, "/v4.0.0/libpod/images/json"):
				return rootImages()
			case strings.Contains(cmd, "podman images") && !strings.Contains(cmd, "/run/podman/podman.sock"):
				return userImages()
			case strings.Contains(cmd, "ps -eo"):
				return "1000 deployer /usr/bin/conmon -c c1\n", nil
			case strings.Contains(cmd, "/etc/passwd"):
				return "deployer:x:1000:1000::/home/deployer:/bin/bash\n", nil
			case strings.Contains(cmd, "/run/user/1000/podman/podman.sock") && strings.Contains(cmd, "containers/json"):
				return `[{"Id":"c1","Names":["web"],"Image":"alpine:3.20"}]`, nil
			default:
				return `[]`, nil
			}
		},
	}
}

func TestListAllImages_IncludesPerUserStore(t *testing.T) {
	runner := imagesAndProbeRunner(
		func() (string, error) {
			return `[{"Id":"` + socketImageID + `","RepoTags":["docker.io/library/alpine:3.20"],"Size":123}]`, nil
		},
		func() (string, error) {
			return `[{"Id":"` + cliImageID + `","RepoTags":["docker.io/qolors/feedcord:latest"],"Size":456}]`, nil
		},
	)

	images, err := NewManager(runner, ssh.Config{}).ListAllImages()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(images) != 2 {
		t.Fatalf("expected root + user image, got %d: %+v", len(images), images)
	}
	if images[0].User != "root" || images[0].Rootless {
		t.Errorf("expected first image to be rootful, got %+v", images[0])
	}
	if images[1].User != "deployer" || images[1].UID != 1000 || !images[1].Rootless {
		t.Errorf("expected second image to belong to deployer (rootless), got %+v", images[1])
	}
}

func TestListAllImages_SkipsFailingUserStore(t *testing.T) {
	runner := imagesAndProbeRunner(
		func() (string, error) {
			return `[{"Id":"` + socketImageID + `","Size":123}]`, nil
		},
		func() (string, error) {
			return "", fmt.Errorf("user podman unavailable")
		},
	)

	images, err := NewManager(runner, ssh.Config{}).ListAllImages()
	if err != nil {
		t.Fatalf("a failing user store must be skipped, got error: %v", err)
	}
	if len(images) != 1 || images[0].User != "root" {
		t.Errorf("expected only the rootful image, got %+v", images)
	}
}

func TestListAllImages_RootFailureWithNoParsedImages(t *testing.T) {
	runner := &mockRunner{
		handler: func(cfg ssh.Config, cmd string) (string, error) {
			if strings.Contains(cmd, "/v4.0.0/libpod/images/json") {
				return "", fmt.Errorf("root podman socket not active")
			}
			return "", nil
		},
	}

	if _, err := NewManager(runner, ssh.Config{}).ListAllImages(); err == nil || !strings.Contains(err.Error(), "root podman socket not active") {
		t.Fatalf("expected root failure to surface when nothing was parsed, got %v", err)
	}
}

func TestListAllImages_RootFailureButUserStoreParsed(t *testing.T) {
	runner := imagesAndProbeRunner(
		func() (string, error) {
			return "", fmt.Errorf("root podman socket not active")
		},
		func() (string, error) {
			return `[{"Id":"` + cliImageID + `","Size":456}]`, nil
		},
	)

	images, err := NewManager(runner, ssh.Config{}).ListAllImages()
	if err != nil {
		t.Fatalf("root failure must be tolerated when a user store parsed images, got: %v", err)
	}
	if len(images) != 1 || images[0].User != "deployer" {
		t.Errorf("expected the user image, got %+v", images)
	}
}

func TestListUserImages_Fallbacks(t *testing.T) {
	t.Run("su fallback", func(t *testing.T) {
		runner := &mockRunner{
			handler: func(cfg ssh.Config, cmd string) (string, error) {
				if strings.HasPrefix(cmd, "su - alice") {
					return `[{"Id":"` + cliImageID + `","Size":10}]`, nil
				}
				return "", fmt.Errorf("socket unavailable")
			},
		}
		images, err := NewManager(runner, ssh.Config{}).listUserImages("alice", 1000)
		if err != nil || len(images) != 1 || images[0].ID != cliImageID || !images[0].Rootless || images[0].User != "alice" {
			t.Fatalf("unexpected su fallback result: %+v, %v", images, err)
		}
	})
	t.Run("direct fallback", func(t *testing.T) {
		runner := &mockRunner{
			handler: func(cfg ssh.Config, cmd string) (string, error) {
				if strings.HasPrefix(cmd, "XDG_RUNTIME_DIR=/run/user/1000 podman images") {
					return `[{"Id":"` + cliImageID + `","Size":10}]`, nil
				}
				return "", fmt.Errorf("unavailable")
			},
		}
		images, err := NewManager(runner, ssh.Config{}).listUserImages("alice", 1000)
		if err != nil || len(images) != 1 || images[0].ID != cliImageID {
			t.Fatalf("unexpected direct fallback result: %+v, %v", images, err)
		}
	})
	t.Run("all commands fail", func(t *testing.T) {
		runner := &mockRunner{
			handler: func(cfg ssh.Config, cmd string) (string, error) {
				return "", fmt.Errorf("no podman")
			},
		}
		if _, err := NewManager(runner, ssh.Config{}).listUserImages("alice", 1000); err == nil || !strings.Contains(err.Error(), "no podman") {
			t.Fatalf("expected final runner error, got %v", err)
		}
	})
}
