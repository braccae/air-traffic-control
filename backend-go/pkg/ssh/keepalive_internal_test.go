package ssh

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRunKeepaliveReturnsWhenClientClosed(t *testing.T) {
	p := NewClientPool(PoolConfig{HeartbeatInterval: time.Millisecond})
	t.Cleanup(func() { _ = p.Close() })

	// isClosed is checked before any request is sent, so no transport is
	// needed to prove the loop exits.
	pc := &pooledClient{closed: true}
	done := make(chan struct{})
	go func() {
		p.runKeepalive(context.Background(), pc)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("runKeepalive did not return for a closed client")
	}
}

func TestRunKeepaliveEvictsDeadConnection(t *testing.T) {
	d := newFakeDialer(t, fakeBehavior{})
	p := NewClientPool(PoolConfig{HeartbeatInterval: time.Millisecond})
	t.Cleanup(func() { _ = p.Close() })

	cfg := fakeConfig("keepalive-dead", d)
	client, err := p.GetClient(context.Background(), cfg)
	if err != nil {
		t.Fatalf("GetClient: %v", err)
	}

	// Track a second pooled entry over the same transport so the assertion is
	// independent of the background keepalive started by GetClient.
	pc := &pooledClient{client: client, key: "keepalive-manual", semaphore: make(chan struct{}, 1)}
	p.mu.Lock()
	p.clients[pc.key] = pc
	p.mu.Unlock()

	_ = client.Close()
	p.runKeepalive(context.Background(), pc)

	p.mu.RLock()
	_, stillPooled := p.clients[pc.key]
	p.mu.RUnlock()
	if stillPooled {
		t.Fatal("expected the dead client to be evicted")
	}
}

func TestIsConnectionDeadUppercaseEOFString(t *testing.T) {
	// errors.New("EOF") is not errors.Is(io.EOF), so the string fallback must
	// classify it as dead.
	if !isConnectionDead(errors.New("EOF")) {
		t.Fatal("expected the uppercase EOF string to be treated as dead")
	}
	if isConnectionDead(errors.New("permission denied")) {
		t.Fatal("unrelated errors must not be treated as dead")
	}
}
