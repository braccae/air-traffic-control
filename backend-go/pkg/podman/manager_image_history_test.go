package podman

import (
	"fmt"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/ssh"
	"air-traffic-control/backend/pkg/types"
)

const historyImageID = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"

func TestParseImageHistoryJSON_EmptyNullAndInvalid(t *testing.T) {
	for _, in := range []string{"", "   ", "\n\t", "null", " null "} {
		layers, err := parseImageHistoryJSON(in)
		if err != nil || layers != nil {
			t.Errorf("parseImageHistoryJSON(%q) = (%v, %v), want (nil, nil)", in, layers, err)
		}
	}

	if _, err := parseImageHistoryJSON("not json"); err == nil || !strings.Contains(err.Error(), "failed to parse image history json") {
		t.Errorf("expected contextual parse error, got %v", err)
	}
}

func TestParseImageHistoryJSON_RowVariantsAndOrder(t *testing.T) {
	layers, err := parseImageHistoryJSON(
		`[{"Id":"abc","CreatedBy":"RUN x","Size":10},{"ID":"def","Size":"20"},{"id":"ghi"},{"Created":"x"}]`,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(layers) != 3 {
		t.Fatalf("expected 3 layers (ID-less row skipped), got %d: %+v", len(layers), layers)
	}
	if layers[0].ID != "abc" || layers[1].ID != "def" || layers[2].ID != "ghi" {
		t.Errorf("unexpected IDs or order: %+v", layers)
	}
	if layers[0].CreatedBy != "RUN x" || layers[0].Size != 10 {
		t.Errorf("unexpected first layer: %+v", layers[0])
	}
	if layers[1].Size != 20 {
		t.Errorf("expected numeric-string size 20, got %+v", layers[1])
	}
	if layers[2].Size != 0 {
		t.Errorf("expected missing size to be 0, got %+v", layers[2])
	}
}

func TestParseImageHistoryJSON_TrimsStringsAndNullSize(t *testing.T) {
	layers, err := parseImageHistoryJSON(
		`[{"id":" a ","Created":" 2024-01-02 ","CreatedBy":" RUN y ","Size":null,"Comment":" note "},{"id":" b ","Created":1700000000},{"id":" c ","Created":null},{"id":" d ","Created":true}]`,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(layers) != 4 {
		t.Fatalf("expected 4 layers, got %+v", layers)
	}
	layer := layers[0]
	if layer.ID != "a" || layer.Created != "2024-01-02" || layer.CreatedBy != "RUN y" || layer.Comment != "note" || layer.Size != 0 {
		t.Errorf("expected trimmed strings and zero size, got %+v", layer)
	}
	if layers[1].Created != "1700000000" {
		t.Errorf("expected a numeric Created to be kept as text, got %+v", layers[1])
	}
	if layers[2].Created != "" || layers[3].Created != "" {
		t.Errorf("expected null and boolean Created to be empty, got %+v", layers[2:])
	}
}

func TestListImageHistory_RejectsInvalidRefsWithoutRunningACommand(t *testing.T) {
	for _, ref := range []string{"", "   ", "bad ref; rm -rf /", "-rf", "image$(id)", "a`b`"} {
		t.Run(fmt.Sprintf("ref_%q", ref), func(t *testing.T) {
			runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) {
				return "", nil
			}}
			if _, err := NewManager(runner, ssh.Config{}).ListImageHistory(ref); err == nil {
				t.Errorf("expected an error for ref %q", ref)
			}
			if len(runner.calls) != 0 {
				t.Errorf("expected no command for ref %q, got %v", ref, runner.calls)
			}
		})
	}
}

func TestListImageHistory_RootStoreSocket(t *testing.T) {
	runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) {
		if strings.Contains(cmd, "/run/podman/podman.sock") && strings.Contains(cmd, "/v4.0.0/libpod/images/"+historyImageID+"/history") {
			return `[{"Id":"layer1","CreatedBy":"RUN x","Size":10}]`, nil
		}
		return "", fmt.Errorf("unexpected command: %s", cmd)
	}}

	layers, err := NewManager(runner, ssh.Config{}).ListImageHistory(historyImageID)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(layers) != 1 || layers[0].ID != "layer1" || layers[0].Size != 10 {
		t.Errorf("unexpected layers: %+v", layers)
	}
}

func TestListImageHistory_CommandError(t *testing.T) {
	runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) {
		return "", fmt.Errorf("ssh: connection refused")
	}}
	if _, err := NewManager(runner, ssh.Config{}).ListImageHistory(historyImageID); err == nil || !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("expected command error, got %v", err)
	}
}

func TestListImageHistory_ParseError(t *testing.T) {
	runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) {
		return "not json", nil
	}}
	if _, err := NewManager(runner, ssh.Config{}).ListImageHistory(historyImageID); err == nil {
		t.Fatal("expected a parse error")
	}
}

func TestListImageHistoryFor_RoutesRootfulStore(t *testing.T) {
	runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) {
		if strings.Contains(cmd, "/run/podman/podman.sock") {
			return `[{"id":"root-layer"}]`, nil
		}
		return "", fmt.Errorf("unexpected command: %s", cmd)
	}}
	img := types.PodmanImage{ID: historyImageID, User: "root", UID: 0, Rootless: false}
	layers, err := NewManager(runner, ssh.Config{}).ListImageHistoryFor(img)
	if err != nil || len(layers) != 1 || layers[0].ID != "root-layer" {
		t.Fatalf("unexpected rootful history: %+v, %v", layers, err)
	}
}

func TestListImageHistoryFor_RoutesUserStore(t *testing.T) {
	runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) {
		if strings.Contains(cmd, "/run/user/1000/podman/podman.sock") {
			return `[{"id":"user-layer"}]`, nil
		}
		return "", fmt.Errorf("unexpected command: %s", cmd)
	}}
	img := types.PodmanImage{ID: historyImageID, User: "deployer", UID: 1000, Rootless: true}
	layers, err := NewManager(runner, ssh.Config{}).ListImageHistoryFor(img)
	if err != nil || len(layers) != 1 || layers[0].ID != "user-layer" {
		t.Fatalf("unexpected user history: %+v, %v", layers, err)
	}
}

func TestListUserImageHistory_RejectsInvalidRefWithoutRunningACommand(t *testing.T) {
	runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) {
		return "", nil
	}}
	if _, err := NewManager(runner, ssh.Config{}).listUserImageHistory("alice", 1000, "bad ref; rm -rf /"); err == nil {
		t.Fatal("expected an invalid ref error")
	}
	if len(runner.calls) != 0 {
		t.Errorf("expected no command, got %v", runner.calls)
	}
}

func TestListUserImageHistory_Fallbacks(t *testing.T) {
	t.Run("su fallback", func(t *testing.T) {
		runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) {
			if strings.HasPrefix(cmd, "su - alice") {
				return `[{"Id":"su-layer"}]`, nil
			}
			return "", fmt.Errorf("socket unavailable")
		}}
		layers, err := NewManager(runner, ssh.Config{}).listUserImageHistory("alice", 1000, historyImageID)
		if err != nil || len(layers) != 1 || layers[0].ID != "su-layer" {
			t.Fatalf("unexpected su fallback result: %+v, %v", layers, err)
		}
	})
	t.Run("direct fallback", func(t *testing.T) {
		runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) {
			if strings.HasPrefix(cmd, "XDG_RUNTIME_DIR=/run/user/1000 podman image history") {
				return `[{"Id":"direct-layer"}]`, nil
			}
			return "", fmt.Errorf("unavailable")
		}}
		layers, err := NewManager(runner, ssh.Config{}).listUserImageHistory("alice", 1000, historyImageID)
		if err != nil || len(layers) != 1 || layers[0].ID != "direct-layer" {
			t.Fatalf("unexpected direct fallback result: %+v, %v", layers, err)
		}
	})
	t.Run("all commands fail", func(t *testing.T) {
		runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) {
			return "", fmt.Errorf("no podman")
		}}
		if _, err := NewManager(runner, ssh.Config{}).listUserImageHistory("alice", 1000, historyImageID); err == nil || !strings.Contains(err.Error(), "no podman") {
			t.Fatalf("expected final runner error, got %v", err)
		}
	})
}

func TestSelectImagesForHistory_OrdersBySizeThenID(t *testing.T) {
	images := []types.PodmanImage{
		{ID: "b", Size: 5},
		{ID: "z", Size: 9},
		{ID: "a", Size: 9},
		{ID: "c", Size: 1},
	}
	selected := SelectImagesForHistory(images, 3)
	if len(selected) != 3 {
		t.Fatalf("expected 3 images, got %+v", selected)
	}
	if selected[0].ID != "a" || selected[1].ID != "z" || selected[2].ID != "b" {
		t.Errorf("expected the two 9s in ID order then 5, got %+v", selected)
	}
}

func TestSelectImagesForHistory_Limits(t *testing.T) {
	images := []types.PodmanImage{{ID: "a", Size: 1}, {ID: "b", Size: 2}}
	if got := SelectImagesForHistory(images, 0); got != nil {
		t.Errorf("max 0 must return nil, got %+v", got)
	}
	if got := SelectImagesForHistory(images, -3); got != nil {
		t.Errorf("negative max must return nil, got %+v", got)
	}
	if got := SelectImagesForHistory(nil, 5); got != nil {
		t.Errorf("no images must return nil, got %+v", got)
	}
	if got := SelectImagesForHistory(images, 5); len(got) != 2 || got[0].ID != "b" {
		t.Errorf("max larger than the list must keep every image sorted, got %+v", got)
	}
}

func TestSelectImagesForHistory_DoesNotMutateInput(t *testing.T) {
	images := []types.PodmanImage{{ID: "b", Size: 1}, {ID: "a", Size: 2}}
	_ = SelectImagesForHistory(images, 2)
	if images[0].ID != "b" || images[1].ID != "a" {
		t.Errorf("input order changed: %+v", images)
	}
}
