package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	xssh "golang.org/x/crypto/ssh"

	atcssh "air-traffic-control/backend/pkg/ssh"
)

// fakeSSHServer is a minimal in-process SSH server: it accepts password
// authentication and answers every exec request with a deterministic line. It
// lets the SSH-backed runner success path be tested on loopback without a real
// host or network.
type fakeSSHServer struct {
	ln net.Listener
	wg sync.WaitGroup
}

func startFakeSSHServer(t *testing.T, user, password string) (host string, port int) {
	t.Helper()

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate host key: %v", err)
	}
	signer, err := xssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("host key signer: %v", err)
	}
	srvCfg := &xssh.ServerConfig{
		PasswordCallback: func(meta xssh.ConnMetadata, pass []byte) (*xssh.Permissions, error) {
			if meta.User() == user && string(pass) == password {
				return nil, nil
			}
			return nil, fmt.Errorf("fake ssh: rejected credentials for %q", meta.User())
		},
	}
	srvCfg.AddHostKey(signer)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen fake ssh: %v", err)
	}
	srv := &fakeSSHServer{ln: ln}
	t.Cleanup(func() {
		_ = ln.Close()
		srv.wg.Wait()
	})

	srv.wg.Add(1)
	go func() {
		defer srv.wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			srv.wg.Add(1)
			go func() {
				defer srv.wg.Done()
				serveFakeSSHConn(conn, srvCfg)
			}()
		}
	}()

	addr := ln.Addr().(*net.TCPAddr)
	return addr.IP.String(), addr.Port
}

// serveFakeSSHConn runs one SSH connection: it discards global requests and
// answers each session's exec request with the command echoed back.
func serveFakeSSHConn(conn net.Conn, cfg *xssh.ServerConfig) {
	defer conn.Close()
	sc, chans, reqs, err := xssh.NewServerConn(conn, cfg)
	if err != nil {
		return
	}
	defer sc.Close()
	go xssh.DiscardRequests(reqs)

	for newCh := range chans {
		if newCh.ChannelType() != "session" {
			_ = newCh.Reject(xssh.UnknownChannelType, "only session channels are supported")
			continue
		}
		ch, requests, err := newCh.Accept()
		if err != nil {
			continue
		}
		go func() {
			defer ch.Close()
			for req := range requests {
				if req.Type != "exec" {
					_ = req.Reply(false, nil)
					continue
				}
				// exec payload: uint32 length followed by the command string.
				command := string(req.Payload[4:])
				_ = req.Reply(true, nil)
				_, _ = fmt.Fprintf(ch, "fake-ssh: %s", command)
				_, _ = ch.SendRequest("exit-status", false, xssh.Marshal(struct{ Status uint32 }{0}))
				return
			}
		}()
	}
}

// TestLocalFallbackRunner_SSHSuccessReturnsRemoteOutput covers the branch where
// the pooled SSH client runs the command successfully: the remote output is
// returned as-is and the local fallback is never consulted.
func TestLocalFallbackRunner_SSHSuccessReturnsRemoteOutput(t *testing.T) {
	host, port := startFakeSSHServer(t, "coverage", "secret")

	mgr := atcssh.NewClientManager()
	t.Cleanup(func() { _ = mgr.Pool().Close() })
	runner := &sshWithLocalFallbackRunner{sshMgr: mgr}

	out, err := runner.RunCommand(atcssh.Config{
		Host:     host,
		Port:     port,
		User:     "coverage",
		Password: "secret",
		Timeout:  10 * time.Second,
	}, "uname -s")
	if err != nil {
		t.Fatalf("SSH-backed RunCommand: %v", err)
	}
	if out != "fake-ssh: uname -s" {
		t.Fatalf("remote output = %q, want %q", out, "fake-ssh: uname -s")
	}
}
