package ssh_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/secrets"
	sshplugin "air-traffic-control/backend/plugins/connection/ssh"
)

// shortTempDir returns a temporary directory whose path is short enough for a
// unix domain socket (the sun_path limit is ~108 bytes on Linux).
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if len(filepath.Join(dir, "agent.sock")) < 100 {
		return dir
	}
	dir, err := os.MkdirTemp("/tmp", "atc-ssh-")
	if err != nil {
		t.Fatalf("failed to create short temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// startAgentSocket serves the ssh-agent protocol on a unix socket so tests can
// exercise agent authentication without a real agent.
func startAgentSocket(t *testing.T) string {
	t.Helper()
	sock := filepath.Join(shortTempDir(t), "agent.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("failed to listen on agent socket: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	keyring := agent.NewKeyring()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = agent.ServeAgent(keyring, c)
			}(conn)
		}
	}()
	return sock
}

func testPrivateKeyPEM(t *testing.T, passphrase string) string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("failed to generate key: %v", err)
	}
	var block *pem.Block
	if passphrase != "" {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(priv, "", []byte(passphrase))
	} else {
		block, err = ssh.MarshalPrivateKey(priv, "")
	}
	if err != nil {
		t.Fatalf("failed to marshal private key: %v", err)
	}
	return string(pem.EncodeToMemory(block))
}

// fallbackAgentSocketExists reports whether resolveAgentSocketPath would find
// one of its well-known systemd/keyring/gnupg sockets on this machine.
func fallbackAgentSocketExists() bool {
	uid := os.Getuid()
	for _, c := range []string{
		fmt.Sprintf("/run/user/%d/ssh-agent.socket", uid),
		fmt.Sprintf("/run/user/%d/keyring/ssh", uid),
		fmt.Sprintf("/run/user/%d/gnupg/S.gpg-agent.ssh", uid),
	} {
		if _, err := os.Stat(c); err == nil {
			return true
		}
	}
	return false
}

func TestBuildClientConfig_Defaults(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", startAgentSocket(t))

	cfg, err := sshplugin.BuildClientConfig(plugin.HostFacts{})
	if err != nil {
		t.Fatalf("BuildClientConfig failed: %v", err)
	}
	if cfg.User != sshplugin.DefaultUser {
		t.Errorf("expected default user %q, got %q", sshplugin.DefaultUser, cfg.User)
	}
	if want := time.Duration(sshplugin.DefaultTimeoutSeconds) * time.Second; cfg.Timeout != want {
		t.Errorf("expected default timeout %v, got %v", want, cfg.Timeout)
	}
	if cfg.HostKeyCallback == nil {
		t.Error("expected a non-nil host key callback")
	}
	if len(cfg.Auth) != 1 {
		t.Errorf("expected only the agent auth method, got %d methods", len(cfg.Auth))
	}
}

func TestBuildClientConfig_UserAndTimeoutOverrides(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", startAgentSocket(t))

	tests := []struct {
		name        string
		overrides   map[string]string
		wantUser    string
		wantTimeout time.Duration
	}{
		{"valid timeout", map[string]string{"timeout": "1500ms"}, sshplugin.DefaultUser, 1500 * time.Millisecond},
		{"invalid timeout", map[string]string{"timeout": "soon"}, sshplugin.DefaultUser, 8 * time.Second},
		{"non-positive timeout", map[string]string{"timeout": "-2s"}, sshplugin.DefaultUser, 8 * time.Second},
		{"empty timeout", map[string]string{"timeout": ""}, sshplugin.DefaultUser, 8 * time.Second},
		{"trimmed user", map[string]string{"user": "  deploy  "}, "deploy", 8 * time.Second},
		{"blank user", map[string]string{"user": "   "}, sshplugin.DefaultUser, 8 * time.Second},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := sshplugin.BuildClientConfig(plugin.HostFacts{Overrides: tc.overrides})
			if err != nil {
				t.Fatalf("BuildClientConfig failed: %v", err)
			}
			if cfg.User != tc.wantUser {
				t.Errorf("expected user %q, got %q", tc.wantUser, cfg.User)
			}
			if cfg.Timeout != tc.wantTimeout {
				t.Errorf("expected timeout %v, got %v", tc.wantTimeout, cfg.Timeout)
			}
		})
	}
}

func TestBuildClientConfig_Credentials(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", startAgentSocket(t))
	key := testPrivateKeyPEM(t, "")
	encryptedKey := testPrivateKeyPEM(t, "s3cret")

	tests := []struct {
		name          string
		overrides     map[string]string
		wantAuthCount int
	}{
		{"password", map[string]string{"password": "hunter2"}, 2},
		{"private key", map[string]string{"private_key": key}, 2},
		{"encrypted private key", map[string]string{"private_key": encryptedKey, "passphrase": "s3cret"}, 2},
		{"encrypted private key wrong passphrase", map[string]string{"private_key": encryptedKey, "passphrase": "nope"}, 1},
		{"invalid private key", map[string]string{"private_key": "not a key"}, 1},
		{"empty password", map[string]string{"password": ""}, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := sshplugin.BuildClientConfig(plugin.HostFacts{Overrides: tc.overrides})
			if err != nil {
				t.Fatalf("BuildClientConfig failed: %v", err)
			}
			if len(cfg.Auth) != tc.wantAuthCount {
				t.Errorf("expected %d auth methods, got %d", tc.wantAuthCount, len(cfg.Auth))
			}
		})
	}
}

func TestBuildClientConfig_AgentSocketUnavailable(t *testing.T) {
	// A regular file passes os.Stat but net.Dial fails, exercising the
	// failed-dial branch of getSSHAgentAuthMethod.
	notASocket := filepath.Join(t.TempDir(), "not-a-socket")
	if err := os.WriteFile(notASocket, []byte("x"), 0o600); err != nil {
		t.Fatalf("failed to write file: %v", err)
	}
	t.Setenv("SSH_AUTH_SOCK", notASocket)

	cfg, err := sshplugin.BuildClientConfig(plugin.HostFacts{})
	if err != nil {
		t.Fatalf("BuildClientConfig failed: %v", err)
	}
	if len(cfg.Auth) != 0 {
		t.Errorf("expected no auth methods when the agent socket is undialable, got %d", len(cfg.Auth))
	}
}

func TestBuildClientConfig_NoAgentSocket(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", filepath.Join(t.TempDir(), "missing.sock"))

	cfg, err := sshplugin.BuildClientConfig(plugin.HostFacts{})
	if err != nil {
		t.Fatalf("BuildClientConfig failed: %v", err)
	}
	wantAuth := 0
	if fallbackAgentSocketExists() {
		wantAuth = 1
	}
	if len(cfg.Auth) != wantAuth {
		t.Errorf("expected %d auth methods without an agent socket, got %d", wantAuth, len(cfg.Auth))
	}
}

type fakeVaultStore struct {
	vars map[string]hostcache.VaultVariable
}

func (s *fakeVaultStore) GetVaultVariable(name string) (hostcache.VaultVariable, bool, error) {
	v, ok := s.vars[name]
	return v, ok, nil
}

func (s *fakeVaultStore) RecordVaultAuditEvent(hostcache.VaultAuditEvent) error { return nil }

func withVaultResolver(t *testing.T, vars map[string]hostcache.VaultVariable) {
	t.Helper()
	prev := secrets.Default()
	secrets.SetDefault(secrets.NewResolver(secrets.Options{
		Store: &fakeVaultStore{vars: vars},
		Decrypt: func(_ context.Context, _, vaultBlock string) (string, error) {
			return vaultBlock, nil
		},
	}))
	t.Cleanup(func() { secrets.SetDefault(prev) })
}

func TestBuildClientConfig_VaultSecrets(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", startAgentSocket(t))
	key := testPrivateKeyPEM(t, "")
	encryptedKey := testPrivateKeyPEM(t, "s3cret")
	withVaultResolver(t, map[string]hostcache.VaultVariable{
		"ssh_password":  {Name: "ssh_password", VaultBlock: "hunter2"},
		"ssh_key":       {Name: "ssh_key", VaultBlock: key},
		"ssh_encrypted": {Name: "ssh_encrypted", VaultBlock: encryptedKey},
		"ssh_bad_key":   {Name: "ssh_bad_key", VaultBlock: "-----BEGIN OPENSSH PRIVATE KEY-----\nnot-a-key\n-----END OPENSSH PRIVATE KEY-----\n"},
	})

	tests := []struct {
		name          string
		overrides     map[string]string
		wantAuthCount int
		wantErr       string
	}{
		{"password secret", map[string]string{"vaultSecretId": "ssh_password"}, 2, ""},
		{"private key secret", map[string]string{"vaultSecretId": "ssh_key"}, 2, ""},
		{"encrypted private key secret", map[string]string{"vaultSecretId": "ssh_encrypted", "passphrase": "s3cret"}, 2, ""},
		{"bad private key secret", map[string]string{"vaultSecretId": "ssh_bad_key"}, 0, "is not a usable SSH private key"},
		{"missing secret", map[string]string{"vaultSecretId": "does_not_exist"}, 0, "not found"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := sshplugin.BuildClientConfig(plugin.HostFacts{Overrides: tc.overrides})
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("BuildClientConfig failed: %v", err)
			}
			if len(cfg.Auth) != tc.wantAuthCount {
				t.Errorf("expected %d auth methods, got %d", tc.wantAuthCount, len(cfg.Auth))
			}
		})
	}
}

func TestBuildClientConfig_VaultResolverMissing(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", startAgentSocket(t))
	prev := secrets.Default()
	secrets.SetDefault(nil)
	t.Cleanup(func() { secrets.SetDefault(prev) })

	_, err := sshplugin.BuildClientConfig(plugin.HostFacts{Overrides: map[string]string{"vaultSecretId": "ssh_key"}})
	if err == nil || !strings.Contains(err.Error(), "resolver is not configured") {
		t.Fatalf("expected missing resolver error, got %v", err)
	}
}

func TestPlugin_SettingsPageAndRequirements(t *testing.T) {
	p := sshplugin.New()
	page := p.SettingsPage()
	if page.ID != sshplugin.SettingsPageID {
		t.Errorf("expected settings page ID %q, got %q", sshplugin.SettingsPageID, page.ID)
	}
	if len(page.Fields) == 0 {
		t.Error("expected the SSH settings page to declare fields")
	}

	req := p.Requirements()
	for _, mgr := range []string{"dnf", "apt", "apk"} {
		if len(req.HostPackages[mgr]) == 0 {
			t.Errorf("expected openssh-server requirement for %q, got %+v", mgr, req.HostPackages)
		}
	}
	if len(req.ControllerCollections) == 0 || req.ControllerCollections[0] != "ansible.builtin" {
		t.Errorf("expected ansible.builtin controller collection, got %+v", req.ControllerCollections)
	}
}
