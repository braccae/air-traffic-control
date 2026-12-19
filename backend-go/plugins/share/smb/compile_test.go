package smb_test

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/plugins/share/smb"
)

var linuxFacts = plugin.HostFacts{NodeID: "node1", OSFamily: "linux"}

func TestCompileShareDefaults(t *testing.T) {
	task, err := smb.New().Compile(linuxFacts, "share", nil)
	if err != nil {
		t.Fatalf("Compile returned error: %v", err)
	}
	if task.Name != "Configure share share" || len(task.Steps) != 1 {
		t.Fatalf("unexpected task: %+v", task)
	}
	step := task.Steps[0]
	if step.Module != "ansible.builtin.template" {
		t.Errorf("unexpected module: %q", step.Module)
	}
	params := step.Params
	if params["dest"] != "/etc/samba/smb.conf.d/share.conf" {
		t.Errorf("unexpected dest: %v", params["dest"])
	}
	if params["share_path"] != "/srv/share" {
		t.Errorf("unexpected share_path: %v", params["share_path"])
	}
	if params["valid_users"] != smb.DefaultValidUsers {
		t.Errorf("unexpected valid_users: %v", params["valid_users"])
	}
	for _, key := range []string{"read_only", "guest_ok", "comment"} {
		if _, ok := params[key]; ok {
			t.Errorf("expected %q to be omitted when unset", key)
		}
	}
	if task.SecretsMasked != nil {
		t.Errorf("expected no masked secrets, got %+v", task.SecretsMasked)
	}
}

func TestCompileShareOptionVariants(t *testing.T) {
	actor := smb.New()

	task, err := actor.Compile(linuxFacts, "share", map[string]any{
		"shareName": "photos",
		"sharePath": "/tank/photos",
		"users":     []any{"core", 7},
		"readOnly":  true,
		"guestOk":   false,
		"comment":   "Photo library",
	})
	if err != nil {
		t.Fatalf("Compile returned error: %v", err)
	}
	params := task.Steps[0].Params
	if params["dest"] != "/etc/samba/smb.conf.d/photos.conf" || params["share_path"] != "/tank/photos" {
		t.Errorf("alias name/path not honoured: %+v", params)
	}
	if params["valid_users"] != "core 7" {
		t.Errorf("expected []any users to be joined, got %v", params["valid_users"])
	}
	if params["read_only"] != "yes" || params["guest_ok"] != "no" {
		t.Errorf("unexpected camelCase bool mapping: %+v", params)
	}
	if params["comment"] != "Photo library" {
		t.Errorf("unexpected comment: %v", params["comment"])
	}

	task, err = actor.Compile(linuxFacts, "create", map[string]any{
		"name":      "media",
		"path":      "/srv/media",
		"users":     "alice bob",
		"read_only": false,
		"guest_ok":  true,
		"comment":   "",
	})
	if err != nil {
		t.Fatalf("Compile returned error: %v", err)
	}
	params = task.Steps[0].Params
	if params["valid_users"] != "alice bob" {
		t.Errorf("expected string users, got %v", params["valid_users"])
	}
	if params["read_only"] != "no" || params["guest_ok"] != "yes" {
		t.Errorf("unexpected snake_case bool mapping: %+v", params)
	}
	if _, ok := params["comment"]; ok {
		t.Errorf("expected empty comment to be omitted: %+v", params)
	}

	task, err = actor.Compile(linuxFacts, "smb", map[string]any{
		"name":       42,
		"path":       []string{"/ignored"},
		"shareName":  "fallback-name",
		"sharePath":  "/fallback/path",
		"validUsers": "carol",
	})
	if err != nil {
		t.Fatalf("Compile returned error: %v", err)
	}
	params = task.Steps[0].Params
	if params["dest"] != "/etc/samba/smb.conf.d/fallback-name.conf" || params["share_path"] != "/fallback/path" {
		t.Errorf("expected non-string values to fall through to aliases: %+v", params)
	}
	if params["valid_users"] != "carol" {
		t.Errorf("expected validUsers fallback, got %v", params["valid_users"])
	}
}

func TestCompileShareSecretSources(t *testing.T) {
	actor := smb.New()

	task, err := actor.Compile(linuxFacts, "share", map[string]any{
		"name":             "plain",
		"path":             "/srv/plain",
		"passwordVaultKey": "",
		"password":         "raw-secret",
	})
	if err != nil {
		t.Fatalf("Compile returned error: %v", err)
	}
	if task.SecretsMasked["smb_password"] != "••••••••" {
		t.Errorf("expected raw password to be masked without a vault key, got %+v", task.SecretsMasked)
	}

	task, err = actor.Compile(linuxFacts, "share", map[string]any{
		"name":             "vaulted",
		"path":             "/srv/vaulted",
		"passwordVaultKey": "vault_smb_pwd",
		"password":         "raw-secret",
	})
	if err != nil {
		t.Fatalf("Compile returned error: %v", err)
	}
	if task.SecretsMasked["smb_password"] != "•••••••• (vault: vault_smb_pwd)" {
		t.Errorf("expected vault key to win over raw password, got %+v", task.SecretsMasked)
	}
}

func TestCompileRemoveAliases(t *testing.T) {
	actor := smb.New()

	task, err := actor.Compile(linuxFacts, "delete", map[string]any{"shareName": "  oldshare  "})
	if err != nil {
		t.Fatalf("Compile returned error: %v", err)
	}
	if task.Name != "Remove share oldshare" || len(task.Steps) != 2 {
		t.Fatalf("unexpected remove task: %+v", task)
	}
	if task.Steps[0].Params["path"] != "/etc/samba/smb.conf.d/oldshare.conf" {
		t.Errorf("unexpected remove path: %v", task.Steps[0].Params["path"])
	}

	if _, err := actor.Compile(linuxFacts, "remove", map[string]any{}); err == nil {
		t.Error("expected error when remove has no share name")
	}
	if _, err := actor.Compile(linuxFacts, "remove", map[string]any{"name": 42}); err == nil {
		t.Error("expected error when remove share name is not a string")
	}
	if _, err := actor.Compile(linuxFacts, "remove", map[string]any{"name": "   "}); err == nil {
		t.Error("expected error when remove share name is blank")
	}
}

func TestCompileUnsupportedAction(t *testing.T) {
	_, err := smb.New().Compile(linuxFacts, "explode", map[string]any{})
	if err == nil || !strings.Contains(err.Error(), "unsupported smb action") {
		t.Fatalf("expected unsupported action error, got %v", err)
	}
}

func TestCompileTaskActionResolution(t *testing.T) {
	p := smb.New()
	ctx := context.Background()

	if _, err := p.CompileTask(ctx, linuxFacts, newapi.TaskRequest{}); err == nil {
		t.Error("expected error when no action is provided")
	}

	task, err := p.CompileTask(ctx, linuxFacts, newapi.TaskRequest{
		Params: map[string]any{"action": " reload "},
	})
	if err != nil {
		t.Fatalf("CompileTask returned error: %v", err)
	}
	if task.Steps[0].Module != "ansible.builtin.command" {
		t.Errorf("expected reload task from params action, got %+v", task)
	}

	if _, err := p.CompileTask(ctx, linuxFacts, newapi.TaskRequest{
		Params: map[string]any{"action": 42},
	}); err == nil {
		t.Error("expected error when params action is not a string")
	}

	if _, err := p.CompileTask(ctx, linuxFacts, newapi.TaskRequest{
		Action: " share ",
		Params: map[string]any{"name": "media", "path": "/srv/media"},
	}); err != nil {
		t.Fatalf("CompileTask with explicit action returned error: %v", err)
	}
}
