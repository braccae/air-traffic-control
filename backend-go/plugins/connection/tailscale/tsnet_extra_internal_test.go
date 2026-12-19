package tailscale

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"tailscale.com/tsnet"

	"air-traffic-control/backend/pkg/plugin"
)

func TestEnsureTsnetReportsStateResetFailure(t *testing.T) {
	store := withSettingsStore(t)
	if err := store.Save(SettingsPageID, map[string]any{FieldProxyMode: "off"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	stateDir := nonTmpDir(t)
	// A non-empty directory at the state file path cannot be removed.
	if err := os.MkdirAll(filepath.Join(stateDir, "tailscaled.state", "locked"), 0o700); err != nil {
		t.Fatalf("seed state: %v", err)
	}

	p := New(WithAuthKey("tskey-auth-new"), WithStateDir(stateDir))
	p.tsServer = &tsnet.Server{}
	p.tsnetFP = "stale-fingerprint"
	p.tsnetAuth = "tskey-auth-old"
	t.Cleanup(func() { _ = p.Close() })

	if _, err := p.ensureTsnet(); err == nil {
		t.Fatal("ensureTsnet succeeded although the old state cannot be discarded")
	}
}

func TestEnsureTsnetRebuildsMissingDialer(t *testing.T) {
	store := withSettingsStore(t)
	if err := store.Save(SettingsPageID, map[string]any{FieldProxyMode: "off"}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	p := New(WithAuthKey("tskey-auth-test"), WithStateDir(nonTmpDir(t)))
	p.tsServer = &tsnet.Server{}
	cfg := p.effectiveSettings()
	p.tsnetFP = cfg.fingerprint()
	p.tsnetAuth = cfg.AuthKey
	p.tsDialer = nil
	t.Cleanup(func() { _ = p.Close() })

	dialer, err := p.ensureTsnet()
	if err != nil {
		t.Fatalf("ensureTsnet: %v", err)
	}
	if p.tsDialer == nil || dialer != plugin.Dialer(p.tsDialer) {
		t.Fatalf("dialer = %v, want a rebuilt tsnetDialer", dialer)
	}
}

func TestSystemNetworkDialerDialsEcho(t *testing.T) {
	addr := startEchoServer(t)
	conn, err := (&systemNetworkDialer{}).Dial(context.Background(), "tcp", addr)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("hi")); err != nil {
		t.Fatalf("write: %v", err)
	}
	buf := make([]byte, 2)
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(buf) != "hi" {
		t.Fatalf("echo = %q", buf)
	}
}

func TestEffectiveSettingsReadsProxyPasswordSecret(t *testing.T) {
	store := withSettingsStore(t)
	if err := store.Save(SettingsPageID, map[string]any{FieldProxyPassword: "proxy-secret"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	t.Setenv("TS_AUTHKEY", "")

	if cfg := New().effectiveSettings(); cfg.ProxyPassword != "proxy-secret" {
		t.Fatalf("ProxyPassword = %q", cfg.ProxyPassword)
	}
}
