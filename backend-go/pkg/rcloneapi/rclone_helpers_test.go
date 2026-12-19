package rcloneapi

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

func TestSanitizeRemoteName(t *testing.T) {
	long := strings.Repeat("a", 64)
	tests := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"  my-drive_01  ", "my-drive_01", false},
		{"valid.dotted-name_1", "valid.dotted-name_1", false},
		{long, long, false},
		{"", "", true},
		{"   ", "", true},
		{strings.Repeat("a", 65), "", true},
		{"bad/name", "", true},
		{"bad name", "", true},
	}
	for _, tc := range tests {
		got, err := SanitizeRemoteName(tc.in)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("SanitizeRemoteName(%q) = %q, %v; want %q, wantErr=%v", tc.in, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestSanitizeMountTarget(t *testing.T) {
	for _, in := range []string{"", "   ", "relative/path"} {
		if _, err := SanitizeMountTarget(in); err == nil {
			t.Errorf("SanitizeMountTarget(%q) should fail", in)
		}
	}
	for _, bad := range []string{"\x00", "\r", "\n", ";", "`", "$", "&", "|", "<", ">", `"`} {
		if _, err := SanitizeMountTarget("/mnt/data" + bad + "x"); err == nil {
			t.Errorf("SanitizeMountTarget should reject metacharacter %q", bad)
		}
	}
	for in, want := range map[string]string{
		"/mnt/data//sub":     "/mnt/data/sub",
		"/mnt/data/../other": "/mnt/other",
		"  /mnt/trim  ":      "/mnt/trim",
	} {
		got, err := SanitizeMountTarget(in)
		if err != nil || got != want {
			t.Errorf("SanitizeMountTarget(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

func TestIsValidMountPolicy(t *testing.T) {
	for _, policy := range []string{"systemd-mount", "systemd-automount", "fstab", "autofs", "docker-volume", "podman-quadlet", "script"} {
		if !IsValidMountPolicy(policy) {
			t.Errorf("IsValidMountPolicy(%q) = false, want true", policy)
		}
	}
	for _, policy := range []string{"", "bogus", "Systemd-Mount"} {
		if IsValidMountPolicy(policy) {
			t.Errorf("IsValidMountPolicy(%q) = true, want false", policy)
		}
	}
}

func TestBuildRcloneVaultVarName(t *testing.T) {
	tests := []struct{ remote, field, want string }{
		{"my-remote", "secret_key", "rclone_my_remote_secret_key"},
		{"my.remote", "access-key", "rclone_my_remote_access_key"},
		{"remote", "", "rclone_remote_secret"},
		{"remote", "   ", "rclone_remote_secret"},
	}
	for _, tc := range tests {
		if got := BuildRcloneVaultVarName(tc.remote, tc.field); got != tc.want {
			t.Errorf("BuildRcloneVaultVarName(%q, %q) = %q, want %q", tc.remote, tc.field, got, tc.want)
		}
	}
}

func TestFindProvider(t *testing.T) {
	if p := FindProvider("s3"); p == nil || p.ID != "s3" {
		t.Fatalf("FindProvider(s3) = %+v, want provider with ID s3", p)
	}
	if p := FindProvider("does-not-exist"); p != nil {
		t.Fatalf("FindProvider(does-not-exist) = %+v, want nil", p)
	}
}

func TestToRemoteView(t *testing.T) {
	view := ToRemoteView(hostcache.RcloneRemote{
		ID:         "id-1",
		Name:       "backup",
		Provider:   "s3",
		Type:       "s3",
		ConfigJSON: `{"endpoint":"https://s3.example.com","secret_access_key":"vault:my_secret"}`,
		CreatedAt:  111,
		UpdatedAt:  222,
	})
	if view.ID != "id-1" || view.Name != "backup" || view.Provider != "s3" || view.Type != "s3" {
		t.Errorf("unexpected view identity: %+v", view)
	}
	if view.CreatedAt != 111 || view.UpdatedAt != 222 {
		t.Errorf("unexpected view timestamps: %+v", view)
	}
	if got := view.Fields["endpoint"]; got != "https://s3.example.com" {
		t.Errorf("endpoint = %q, want plain value", got)
	}
	if got, want := view.Fields["secret_access_key"], MaskVaultValue("my_secret"); got != want {
		t.Errorf("secret_access_key = %q, want %q", got, want)
	}
	if got := MaskVaultValue(""); got != SecretMaskPrefix {
		t.Errorf("MaskVaultValue(\"\") = %q, want %q", got, SecretMaskPrefix)
	}
	if got := MaskRemoteConfig("not-json", "backup"); len(got) != 0 {
		t.Errorf("MaskRemoteConfig(invalid json) = %v, want empty map", got)
	}
}

func TestDeserializeRemoteConfig(t *testing.T) {
	api, _, _, _ := setupTestRcloneAPI(t)
	ctx := context.Background()

	got, err := api.deserializeRemoteConfig(ctx, `{"endpoint":"https://s3.example.com","region":"us-east-1"}`, "", "", "test")
	if err != nil {
		t.Fatalf("plain config: unexpected error: %v", err)
	}
	if len(got) != 2 || got["endpoint"] != "https://s3.example.com" || got["region"] != "us-east-1" {
		t.Fatalf("plain config = %v, want values passed through", got)
	}

	got, err = api.deserializeRemoteConfig(ctx, `not-json`, "", "", "test")
	if err != nil || len(got) != 0 {
		t.Fatalf("invalid json = %v, %v; want empty map and nil error", got, err)
	}

	_, err = api.deserializeRemoteConfig(ctx, `{"access_key_id":"vault:missing_var"}`, "", "", "test")
	if err == nil {
		t.Fatalf("missing vault variable: expected an error")
	}
	if !strings.Contains(err.Error(), "missing_var") || !strings.Contains(err.Error(), "access_key_id") {
		t.Fatalf("missing vault variable error = %q, want it to name the variable and field", err)
	}
}
