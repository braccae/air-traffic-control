package rcloneapi

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestObscureValueFlagAndNulHardening(t *testing.T) {
	ctx := context.Background()

	t.Run("leading dash secrets pass after double-dash", func(t *testing.T) {
		argsFile := filepath.Join(t.TempDir(), "args.txt")
		installFakeBinary(t, "rclone", `printf '%s\n' "$@" > "`+argsFile+`"; if [ "$1" != "obscure" ] || [ "$2" != "--" ]; then echo "bad args" >&2; exit 2; fi; printf 'obs:%s\n' "$3"`)

		for _, secret := range []string{"-secret", "--config=/etc/passwd", "-h"} {
			got, err := ObscureValue(ctx, secret)
			if err != nil {
				t.Fatalf("ObscureValue(%q) error = %v", secret, err)
			}
			if got != "obs:"+secret {
				t.Fatalf("ObscureValue(%q) = %q, want %q", secret, got, "obs:"+secret)
			}
			raw, err := os.ReadFile(argsFile)
			if err != nil {
				t.Fatalf("read args file: %v", err)
			}
			gotArgs := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
			if len(gotArgs) != 3 || gotArgs[0] != "obscure" || gotArgs[1] != "--" || gotArgs[2] != secret {
				t.Fatalf("rclone args for %q = %q, want [obscure -- %q]", secret, gotArgs, secret)
			}
		}
	})

	t.Run("rejects NUL byte even without rclone binary", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		secret := "super-secret\x00tail"
		_, err := ObscureValue(ctx, secret)
		if err == nil {
			t.Fatal("expected error for NUL byte in ObscureValue")
		}
		if strings.Contains(err.Error(), "super-secret") {
			t.Fatalf("error leaked secret: %q", err.Error())
		}
	})
}

func TestBuildRcloneConfigSectionRejectsINIInjection(t *testing.T) {
	ctx := context.Background()
	installFakeBinary(t, "rclone", `if [ "$2" != "--" ]; then exit 2; fi; printf 'obs-%s\n' "$3"`)

	cases := []struct {
		name   string
		field  string
		value  string
		secret string
	}{
		{
			name:   "newline injection in non-secret field",
			field:  "endpoint",
			value:  "https://s3.example.com\n[injected]\ntype = local",
			secret: "https://s3.example.com",
		},
		{
			name:   "carriage return in secret access key",
			field:  "secret_access_key",
			value:  "topsecret-cr-val\r[evil]",
			secret: "topsecret-cr-val",
		},
		{
			name:   "newline in access key id",
			field:  "access_key_id",
			value:  "AKIA-LEAK-CHECK\nprovider = Other",
			secret: "AKIA-LEAK-CHECK",
		},
		{
			name:   "nul byte in secret access key",
			field:  "secret_access_key",
			value:  "topsecret-nul-val\x00extra",
			secret: "topsecret-nul-val",
		},
		{
			name:   "trailing newline in field",
			field:  "endpoint",
			value:  "https://trail.example.com\n",
			secret: "https://trail.example.com",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := BuildRcloneConfigSection(ctx, "backup-s3", "s3", map[string]string{
				tc.field: tc.value,
			})
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			if strings.Contains(err.Error(), tc.secret) {
				t.Fatalf("error echoed sensitive value %q: %q", tc.secret, err.Error())
			}
		})
	}

	t.Run("rejects multiline obscured output", func(t *testing.T) {
		installFakeBinary(t, "rclone", `printf 'line1\n[evil]\ntype = local\n'`)
		if _, err := BuildRcloneConfigSection(ctx, "backup-s3", "s3", map[string]string{
			"secret_access_key": "clean-secret",
		}); err == nil || strings.Contains(err.Error(), "line1") {
			t.Fatalf("expected error without echoing obscured value, got %v", err)
		}
	})
}

func TestVerifyRemoteConfigUsesCleanNameAndRejectsLeadingDash(t *testing.T) {
	ctx := context.Background()

	t.Run("passes trimmed cleanName after -- separator", func(t *testing.T) {
		argsFile := filepath.Join(t.TempDir(), "lsd-args.txt")
		installFakeBinary(t, "rclone", `printf '%s\n' "$@" > "`+argsFile+`"; printf 'ok-bucket\n'`)

		res := VerifyRemoteConfig(ctx, "  my-remote  ", "local", nil)
		if !res.OK || res.Output != "ok-bucket" {
			t.Fatalf("VerifyRemoteConfig = %+v, want OK", res)
		}
		raw, err := os.ReadFile(argsFile)
		if err != nil {
			t.Fatalf("read args file: %v", err)
		}
		gotArgs := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
		// Expected: --config <path> lsd --timeout 20s --contimeout 15s -- my-remote:
		if len(gotArgs) != 9 || gotArgs[0] != "--config" || gotArgs[2] != "lsd" || gotArgs[7] != "--" || gotArgs[8] != "my-remote:" {
			t.Fatalf("unexpected rclone lsd args: %q", gotArgs)
		}
	})

	t.Run("rejects leading dash and dot names without executing rclone", func(t *testing.T) {
		calledFile := filepath.Join(t.TempDir(), "called")
		installFakeBinary(t, "rclone", `touch "`+calledFile+`"; exit 0`)

		for _, bad := range []string{"-evil", "--config=/etc/passwd", ".hidden", "_leading"} {
			if _, err := SanitizeRemoteName(bad); err == nil {
				t.Errorf("SanitizeRemoteName(%q) should fail", bad)
			}
			res := VerifyRemoteConfig(ctx, bad, "local", nil)
			if res.OK || res.Error == "" {
				t.Errorf("VerifyRemoteConfig(%q) = %+v, want failure", bad, res)
			}
		}
		if _, err := os.Stat(calledFile); !os.IsNotExist(err) {
			t.Fatalf("rclone binary was invoked for rejected remote names")
		}
	})
}

func TestSanitizeMountTargetRejectsSingleQuote(t *testing.T) {
	for _, target := range []string{"/mnt/o'reilly", "/mnt/data'$(id)'", "'/mnt/data'"} {
		if _, err := SanitizeMountTarget(target); err == nil {
			t.Errorf("SanitizeMountTarget(%q) should reject single quote", target)
		}
	}
}
