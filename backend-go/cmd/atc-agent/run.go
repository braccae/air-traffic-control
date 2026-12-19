package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"math/rand"
	"net"
	"time"

	agentv1 "air-traffic-control/backend/pkg/agent/proto/agentv1"
)

// runAgent connects and reconnects until ctx is cancelled or the identity is
// revoked. A revoked agent never reconnects: that would defeat revocation.
func runAgent(ctx context.Context, cfg clientConfig) error {
	cfg.withDefaults()
	if err := cfg.validate(); err != nil {
		return err
	}

	attempt := 0
	for {
		started := time.Now()
		err := runSession(ctx, cfg)
		if ctx.Err() != nil {
			return nil
		}
		if errors.Is(err, errRevoked) {
			return err
		}
		if err == nil {
			err = fmt.Errorf("agent: control stream closed")
		}
		if time.Since(started) > time.Minute {
			attempt = 0
		}
		delay := backoffDelay(attempt, cfg.BackoffMin, cfg.BackoffMax, func(max int64) int64 { return rand.Int63n(max) })
		attempt++
		cfg.Logger.Printf("agent: session ended (%v); reconnecting in %s", err, delay.Round(time.Millisecond))

		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}

// backoffDelay returns an exponentially growing delay with ±10% jitter,
// capped at max. jitter receives an upper bound and returns [0, bound).
func backoffDelay(attempt int, min, max time.Duration, jitter func(int64) int64) time.Duration {
	if min <= 0 {
		min = time.Second
	}
	if max <= 0 {
		max = time.Minute
	}
	if max < min {
		max = min
	}
	delay := min
	for i := 0; i < attempt && delay < max; i++ {
		delay *= 2
	}
	if delay > max {
		delay = max
	}
	span := int64(delay / 5) // ±10%
	if span > 0 && jitter != nil {
		delay += time.Duration(jitter(span)) - time.Duration(span/2)
	}
	if delay < min {
		delay = min
	}
	return delay
}

// enrollConfig configures the one-time registration exchange.
type enrollConfig struct {
	ServerAddress string
	HostID        string
	ServerName    string
	Token         string
	Credentials   credentialPaths
	DialContext   func(ctx context.Context, target string) (net.Conn, error)
}

// enroll registers this host with ATC using a one-time token and persists the
// issued certificate, key and CA bundle.
func enroll(ctx context.Context, cfg enrollConfig) (*agentv1.EnrollResponse, error) {
	if cfg.ServerAddress == "" {
		return nil, fmt.Errorf("agent: --server is required")
	}
	if cfg.HostID == "" {
		return nil, fmt.Errorf("agent: --host-id is required")
	}
	if cfg.Token == "" {
		return nil, fmt.Errorf("agent: an enrollment token is required (--token-file or ATC_AGENT_ENROLLMENT_TOKEN)")
	}
	if cfg.ServerName == "" {
		cfg.ServerName = "atc-agent"
	}

	pool, _, err := loadCA(cfg.Credentials.CA)
	if err != nil {
		return nil, err
	}
	tlsConfig := &tls.Config{RootCAs: pool, ServerName: cfg.ServerName, MinVersion: tls.VersionTLS12}
	conn, err := dialAgent(clientConfig{
		ServerAddress: cfg.ServerAddress,
		DialContext:   cfg.DialContext,
	}, tlsConfig)
	if err != nil {
		return nil, fmt.Errorf("agent: dial %s: %w", cfg.ServerAddress, err)
	}
	defer conn.Close()

	resp, err := agentv1.NewAgentServiceClient(conn).Enroll(ctx, &agentv1.EnrollRequest{
		HostId:          cfg.HostID,
		EnrollmentToken: cfg.Token,
		AgentVersion:    agentVersion,
	})
	if err != nil {
		return nil, fmt.Errorf("agent: enroll: %w", err)
	}
	if err := persistCertificate(cfg.Credentials, resp.GetCertificatePem(), resp.GetPrivateKeyPem()); err != nil {
		return nil, fmt.Errorf("agent: persist enrolled identity: %w", err)
	}
	return resp, nil
}
