package ssh

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"
)

func TestDialContextPropagatesPoolError(t *testing.T) {
	p := newFakePool(t, newFakeDialer(t))

	// No vault resolver is installed, so GetClient fails before dialing.
	_, err := p.DialContext(context.Background(),
		Config{Host: "no-vault", VaultSecretID: "missing", Timeout: time.Second},
		"tcp", "127.0.0.1:22")
	if err == nil {
		t.Fatal("expected the pool error to propagate from DialContext")
	}
}

func TestDialSSHDefaultTimeout(t *testing.T) {
	var hasDeadline bool
	dialErr := errors.New("mesh down")
	cfg := Config{Host: "default-timeout", Dialer: func(ctx context.Context, _, _ string) (net.Conn, error) {
		_, hasDeadline = ctx.Deadline()
		return nil, dialErr
	}}

	clientCfg, _, err := buildClientConfig(cfg, nil)
	if err != nil {
		t.Fatalf("buildClientConfig: %v", err)
	}
	if _, err := dialSSH(cfg, clientCfg, nil); !errors.Is(err, dialErr) {
		t.Fatalf("expected the dial error, got %v", err)
	}
	if !hasDeadline {
		t.Fatal("expected the dialer context to carry the default timeout deadline")
	}
}
