package rcloneapi

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// installFakeBinary puts an executable shell script named name first on PATH so
// exec calls stay offline, rootless and deterministic.
func installFakeBinary(t *testing.T, name, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatalf("write fake %s: %v", name, err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestObscureValue(t *testing.T) {
	ctx := context.Background()

	t.Run("success", func(t *testing.T) {
		installFakeBinary(t, "rclone", `if [ "$2" != "--" ]; then echo "missing -- separator: $2" >&2; exit 2; fi; printf 'obscured-%s\n' "$3"`)
		got, err := ObscureValue(ctx, "hunter2")
		if err != nil || got != "obscured-hunter2" {
			t.Fatalf("ObscureValue = %q, %v; want obscured-hunter2", got, err)
		}
	})

	t.Run("command failure reports stderr", func(t *testing.T) {
		installFakeBinary(t, "rclone", `echo "boom" >&2; exit 3`)
		_, err := ObscureValue(ctx, "x")
		if err == nil || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("expected stderr in error, got %v", err)
		}
	})

	t.Run("missing binary falls back to random hex", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		got, err := ObscureValue(ctx, "x")
		if err != nil {
			t.Fatalf("ObscureValue fallback: %v", err)
		}
		if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(got) {
			t.Fatalf("fallback = %q, want 32 hex characters", got)
		}
	})
}

func TestBuildRcloneConfigSection(t *testing.T) {
	ctx := context.Background()
	installFakeBinary(t, "rclone", `if [ "$2" != "--" ]; then echo "missing -- separator: $2" >&2; exit 2; fi; printf 'obscured-%s\n' "$3"`)

	section, err := BuildRcloneConfigSection(ctx, " my-local ", "local", nil)
	if err != nil || section != "[my-local]\ntype = local" {
		t.Fatalf("local section = %q, %v", section, err)
	}

	section, err = BuildRcloneConfigSection(ctx, "s3-backup", "s3", map[string]string{
		"provider":          "AWS",
		"access_key_id":     "AK",
		"secret_access_key": " SK ",
		"endpoint":          "   ",
	})
	if err != nil {
		t.Fatalf("s3 section: %v", err)
	}
	want := "[s3-backup]\ntype = s3\nprovider = AWS\naccess_key_id = AK\nsecret_access_key = obscured-SK"
	if section != want {
		t.Fatalf("s3 section = %q, want %q", section, want)
	}

	if _, err := BuildRcloneConfigSection(ctx, "x", "does-not-exist", nil); err == nil {
		t.Fatal("expected unknown provider error")
	}
	if _, err := BuildRcloneConfigSection(ctx, "bad/name", "local", nil); err == nil {
		t.Fatal("expected invalid remote name error")
	}

	t.Run("obscure failure", func(t *testing.T) {
		installFakeBinary(t, "rclone", `exit 1`)
		if _, err := BuildRcloneConfigSection(ctx, "s3-backup", "s3", map[string]string{"secret_access_key": "SK"}); err == nil {
			t.Fatal("expected obscure error")
		}
	})
}

func TestVerifyRemoteConfig(t *testing.T) {
	ctx := context.Background()

	res := VerifyRemoteConfig(ctx, "x", "does-not-exist", nil)
	if res.OK || res.Error == "" {
		t.Fatalf("unknown provider result = %+v, want failure with error", res)
	}

	t.Run("success", func(t *testing.T) {
		installFakeBinary(t, "rclone", `printf 'bucket-a\nbucket-b\n'`)
		res := VerifyRemoteConfig(ctx, "ok", "local", nil)
		if !res.OK || res.Output != "bucket-a\nbucket-b" || res.Error != "" {
			t.Fatalf("VerifyRemoteConfig = %+v", res)
		}
	})

	t.Run("empty listing", func(t *testing.T) {
		installFakeBinary(t, "rclone", `exit 0`)
		res := VerifyRemoteConfig(ctx, "ok", "local", nil)
		if !res.OK || res.Output != "(empty listing)" {
			t.Fatalf("VerifyRemoteConfig = %+v, want empty listing placeholder", res)
		}
	})

	t.Run("failure reports stderr", func(t *testing.T) {
		installFakeBinary(t, "rclone", `echo "connection refused" >&2; exit 2`)
		res := VerifyRemoteConfig(ctx, "ok", "local", nil)
		if res.OK || res.Error != "connection refused" {
			t.Fatalf("VerifyRemoteConfig = %+v, want stderr as error", res)
		}
	})

	t.Run("failure without stderr reports exit error", func(t *testing.T) {
		installFakeBinary(t, "rclone", `exit 2`)
		res := VerifyRemoteConfig(ctx, "ok", "local", nil)
		if res.OK || !strings.Contains(res.Error, "exit status 2") {
			t.Fatalf("VerifyRemoteConfig = %+v, want exit status error", res)
		}
	})

	t.Run("temp dir failure", func(t *testing.T) {
		t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
		res := VerifyRemoteConfig(ctx, "ok", "local", nil)
		if res.OK || res.Error == "" {
			t.Fatalf("VerifyRemoteConfig = %+v, want temp dir error", res)
		}
	})
}
