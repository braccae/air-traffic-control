package onboarding

import (
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"

	"air-traffic-control/backend/pkg/plugin"
	"golang.org/x/crypto/ssh"
)

const (
	DefaultSSHPort = 22
	MaxHostnameLen = 253
)

var (
	ErrValidation    = errors.New("validation failed")
	ErrUnavailable   = errors.New("onboarding capability unavailable")
	ErrCommandFailed = errors.New("onboarding command failed")
	ErrRegistration  = errors.New("host registration failed")
	hostnamePattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	sshUserPattern   = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
)

// Request describes a host to onboard.
type Request struct {
	Hostname  string `json:"hostname"`
	Address   string `json:"address"`
	Port      int    `json:"port,omitempty"`
	SSHUser   string `json:"sshUser"`
	PublicKey string `json:"publicKey"`
}

// Target is a validated, normalized connection target.
type Target struct {
	Hostname string `json:"hostname"`
	Address  string `json:"address"`
	Port     int    `json:"port"`
	SSHUser  string `json:"sshUser"`
}
type CommandResult struct {
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
	ExitCode int    `json:"exitCode"`
}
type RegisterNodeRequest struct {
	Name                 string `json:"name"`
	Address              string `json:"address"`
	Port                 int    `json:"port"`
	SSHUser              string `json:"sshUser"`
	PublicKeyFingerprint string `json:"publicKeyFingerprint,omitempty"`
}
type RegisteredNode struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Address    string `json:"address"`
	Port       int    `json:"port"`
	SSHUser    string `json:"sshUser"`
	Registered bool   `json:"registered"`
}
type Step struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
}
type Plan struct {
	Target Target `json:"target"`
	Steps  []Step `json:"steps"`
}
type SSHKeyResult struct {
	Target         Target `json:"target"`
	Fingerprint    string `json:"fingerprint"`
	Deployed       bool   `json:"deployed"`
	AlreadyPresent bool   `json:"alreadyPresent"`
}
type Capabilities struct {
	Python3        bool   `json:"python3"`
	Elevation      string `json:"elevation"`
	PackageManager string `json:"packageManager"`
}
type PrerequisitesResult struct {
	Capabilities Capabilities      `json:"capabilities"`
	Missing      []string          `json:"missing,omitempty"`
	Steps        []plugin.TaskStep `json:"steps,omitempty"`
}

func (r Request) Target() Target {
	return Target{Hostname: r.Hostname, Address: r.Address, Port: r.Port, SSHUser: r.SSHUser}
}

// ValidateRequest validates req and returns a normalized copy without echoing input values.
func ValidateRequest(req Request) (Request, error) {
	norm, _, err := validateRequest(req)
	return norm, err
}
func validateRequest(req Request) (Request, string, error) {
	if len(req.Hostname) == 0 || len(req.Hostname) > MaxHostnameLen || !hostnamePattern.MatchString(req.Hostname) {
		return Request{}, "", validationError("hostname must be 1-253 characters matching ^[A-Za-z0-9][A-Za-z0-9._-]*$")
	}
	if !validAddress(req.Address) {
		return Request{}, "", validationError("address must be a valid IP address or hostname")
	}
	port := req.Port
	if port == 0 {
		port = DefaultSSHPort
	}
	if port < 1 || port > 65535 {
		return Request{}, "", validationError("port must be between 1 and 65535")
	}
	if !sshUserPattern.MatchString(req.SSHUser) {
		return Request{}, "", validationError("sshUser must match ^[a-z_][a-z0-9_-]{0,31}$")
	}
	canonical, fingerprint, err := canonicalPublicKey(req.PublicKey)
	if err != nil {
		return Request{}, "", err
	}
	req.Port = port
	req.PublicKey = canonical
	return req, fingerprint, nil
}
func validAddress(addr string) bool {
	if addr == "" || len(addr) > MaxHostnameLen {
		return false
	}
	if _, err := netip.ParseAddr(addr); err == nil {
		return true
	}
	return hostnamePattern.MatchString(addr)
}
func canonicalPublicKey(raw string) (string, string, error) {
	if raw == "" {
		return "", "", validationError("publicKey is required")
	}
	pub, _, options, rest, err := ssh.ParseAuthorizedKey([]byte(raw))
	if err != nil || pub == nil {
		return "", "", validationError("publicKey is not a valid SSH public key")
	}
	if len(options) > 0 {
		return "", "", validationError("publicKey options are not allowed")
	}
	if len(bytes.TrimSpace(rest)) > 0 {
		return "", "", validationError("publicKey must contain exactly one key with no trailing data")
	}
	for i := 0; i < len(raw); i++ {
		if c := raw[i]; c == '\r' || c == '\n' || c < 0x20 || c == 0x7f {
			return "", "", validationError("publicKey must not contain control characters")
		}
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))), ssh.FingerprintSHA256(pub), nil
}
func validationError(msg string) error {
	return fmt.Errorf("%w: %s", ErrValidation, msg)
}
