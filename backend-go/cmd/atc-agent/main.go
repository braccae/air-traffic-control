// Command atc-agent is the opt-in agent daemon for Air Traffic Control. It
// dials out to ATC over mTLS gRPC (no inbound port) and serves command
// execution and file operations for hosts where SSH is unwanted. SSH remains
// ATC's default transport; this agent is used only for hosts explicitly
// configured for it. See docs/agent-daemon.md.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

// agentVersion is stamped into ClientHello and enrollment requests so ATC can
// report the agent build per host.
const agentVersion = "0.1.0"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, os.Args[1:], os.Getenv, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "atc-agent: %v\n", err)
		os.Exit(1)
	}
}

// run is the testable entry point: no globals beyond the process environment
// injected through getenv.
func run(ctx context.Context, args []string, getenv func(string) string, stdout io.Writer) error {
	if len(args) == 0 {
		printUsage(stdout)
		return nil
	}
	switch args[0] {
	case "run":
		return cmdRun(ctx, args[1:], getenv)
	case "enroll":
		return cmdEnroll(ctx, args[1:], getenv, stdout)
	case "version":
		_, err := fmt.Fprintln(stdout, agentVersion)
		return err
	case "help", "-h", "--help":
		printUsage(stdout)
		return nil
	default:
		return fmt.Errorf("unknown subcommand %q (expected run, enroll or version)", args[0])
	}
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `atc-agent - ATC opt-in agent daemon

Usage:
  atc-agent run      [flags]   connect to ATC and serve requests
  atc-agent enroll   [flags]   exchange an enrollment token for a certificate
  atc-agent version            print the agent version

The agent always dials OUT to ATC; no inbound port is opened on this host.
`)
}

// newFlagSet keeps parse errors short and lets the caller print usage.
func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

func envOr(getenv func(string) string, key, fallback string) string {
	if getenv != nil {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return v
		}
	}
	return fallback
}

// stringList is a repeatable string flag.
type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }

func (s *stringList) Set(value string) error {
	for _, part := range strings.Split(value, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			*s = append(*s, part)
		}
	}
	return nil
}

func cmdRun(ctx context.Context, args []string, getenv func(string) string) error {
	cfg, err := parseRunFlags(args, getenv)
	if err != nil {
		return err
	}
	return runAgent(ctx, cfg)
}

// parseRunFlags builds the run configuration from flags and environment.
func parseRunFlags(args []string, getenv func(string) string) (clientConfig, error) {
	fs := newFlagSet("run")
	server := fs.String("server", envOr(getenv, "ATC_AGENT_SERVER", ""), "ATC agent gRPC address (host:port)")
	hostID := fs.String("host-id", envOr(getenv, "ATC_AGENT_HOST_ID", ""), "inventory host ID this agent represents")
	stateDir := fs.String("state-dir", envOr(getenv, "ATC_AGENT_STATE_DIR", "/etc/atc-agent"), "directory holding the certificate, key and CA")
	certPath := fs.String("cert", envOr(getenv, "ATC_AGENT_CERT", ""), "client certificate path (default <state-dir>/agent.crt)")
	keyPath := fs.String("key", envOr(getenv, "ATC_AGENT_KEY", ""), "client key path (default <state-dir>/agent.key)")
	caPath := fs.String("ca", envOr(getenv, "ATC_AGENT_CA", ""), "ATC CA bundle path (default <state-dir>/ca.crt)")
	serverName := fs.String("server-name", envOr(getenv, "ATC_AGENT_SERVER_NAME", "atc-agent"), "TLS server name presented by ATC")
	wireguardAddr := fs.String("wireguard-address", envOr(getenv, "ATC_AGENT_WIREGUARD_ADDRESS", ""), "this host's WireGuard link address to ATC, when one exists")
	shell := fs.String("shell", envOr(getenv, "ATC_AGENT_SHELL", "/bin/sh"), "shell used for command execution")
	directExec := fs.Bool("direct-exec", envOr(getenv, "ATC_AGENT_DIRECT_EXEC", "") == "1", "execute commands as argv without a shell")
	allowFileWrite := fs.Bool("allow-file-write", envOr(getenv, "ATC_AGENT_ALLOW_FILE_WRITE", "") == "1", "allow ATC to write files on this host")
	fileRoot := fs.String("file-root", envOr(getenv, "ATC_AGENT_FILE_ROOT", ""), "jail file operations to this directory")
	maxOutput := fs.Int64("max-output-bytes", 1<<20, "cap on captured command output")
	execTimeout := fs.Duration("exec-timeout", 60*time.Second, "default command timeout when ATC sends none")
	backoffMin := fs.Duration("backoff-min", time.Second, "minimum reconnect delay")
	backoffMax := fs.Duration("backoff-max", time.Minute, "maximum reconnect delay")
	var allowed stringList
	allowed.Set(envOr(getenv, "ATC_AGENT_ALLOWED_COMMANDS", ""))
	fs.Var(&allowed, "allow-command", "permitted executable (repeatable; empty allows everything)")

	if err := fs.Parse(args); err != nil {
		return clientConfig{}, fmt.Errorf("run: %w", err)
	}
	if fs.NArg() > 0 {
		return clientConfig{}, fmt.Errorf("run: unexpected arguments: %v", fs.Args())
	}

	cfg := clientConfig{
		ServerAddress:    strings.TrimSpace(*server),
		HostID:           strings.TrimSpace(*hostID),
		ServerName:       strings.TrimSpace(*serverName),
		WireGuardAddress: strings.TrimSpace(*wireguardAddr),
		Credentials:      resolveCredentialPaths(*stateDir, *certPath, *keyPath, *caPath),
		Executor: &Executor{
			Shell:           *shell,
			DirectExec:      *directExec,
			AllowedCommands: allowed,
			AllowFileWrite:  *allowFileWrite,
			FileRoot:        *fileRoot,
			MaxOutputBytes:  *maxOutput,
		},
		ExecTimeout: *execTimeout,
		BackoffMin:  *backoffMin,
		BackoffMax:  *backoffMax,
	}
	return cfg, nil
}

func cmdEnroll(ctx context.Context, args []string, getenv func(string) string, stdout io.Writer) error {
	cfg, timeout, err := parseEnrollFlags(args, getenv)
	if err != nil {
		return err
	}
	enrollCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	resp, err := enroll(enrollCtx, cfg)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "enrolled %s: certificate valid until %s\n", cfg.HostID, time.Unix(resp.GetNotAfterUnix(), 0).UTC().Format(time.RFC3339))
	return err
}

// parseEnrollFlags builds the enrollment configuration from flags and
// environment. The token is read from a file or the environment so it never
// appears in the process list.
func parseEnrollFlags(args []string, getenv func(string) string) (enrollConfig, time.Duration, error) {
	fs := newFlagSet("enroll")
	server := fs.String("server", envOr(getenv, "ATC_AGENT_SERVER", ""), "ATC agent gRPC address (host:port)")
	hostID := fs.String("host-id", envOr(getenv, "ATC_AGENT_HOST_ID", ""), "inventory host ID to enroll")
	stateDir := fs.String("state-dir", envOr(getenv, "ATC_AGENT_STATE_DIR", "/etc/atc-agent"), "directory for the issued certificate, key and CA")
	certPath := fs.String("cert", envOr(getenv, "ATC_AGENT_CERT", ""), "certificate output path (default <state-dir>/agent.crt)")
	keyPath := fs.String("key", envOr(getenv, "ATC_AGENT_KEY", ""), "key output path (default <state-dir>/agent.key)")
	caPath := fs.String("ca", envOr(getenv, "ATC_AGENT_CA", ""), "ATC CA bundle path (default <state-dir>/ca.crt)")
	serverName := fs.String("server-name", envOr(getenv, "ATC_AGENT_SERVER_NAME", "atc-agent"), "TLS server name presented by ATC")
	tokenFile := fs.String("token-file", "", "file containing the one-time enrollment token (or set ATC_AGENT_ENROLLMENT_TOKEN)")
	timeout := fs.Duration("timeout", 30*time.Second, "enrollment timeout")
	if err := fs.Parse(args); err != nil {
		return enrollConfig{}, 0, fmt.Errorf("enroll: %w", err)
	}
	if fs.NArg() > 0 {
		return enrollConfig{}, 0, fmt.Errorf("enroll: unexpected arguments: %v", fs.Args())
	}

	token := envOr(getenv, "ATC_AGENT_ENROLLMENT_TOKEN", "")
	if *tokenFile != "" {
		raw, err := os.ReadFile(*tokenFile)
		if err != nil {
			return enrollConfig{}, 0, fmt.Errorf("enroll: read token file: %w", err)
		}
		token = strings.TrimSpace(string(raw))
	}
	if token == "" {
		return enrollConfig{}, 0, fmt.Errorf("enroll: no enrollment token: pass --token-file or set ATC_AGENT_ENROLLMENT_TOKEN")
	}

	return enrollConfig{
		ServerAddress: strings.TrimSpace(*server),
		HostID:        strings.TrimSpace(*hostID),
		ServerName:    strings.TrimSpace(*serverName),
		Token:         token,
		Credentials:   resolveCredentialPaths(*stateDir, *certPath, *keyPath, *caPath),
	}, *timeout, nil
}
