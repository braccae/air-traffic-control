package tailscale

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"time"
)

// statusTimeout bounds a single `tailscale status --json` invocation so a
// wedged tailscaled or hung CLI cannot block callers forever.
const statusTimeout = 10 * time.Second

// statusCommand builds the tailscale status command for the given context. It
// is a package variable so tests can inject a deterministic fake instead of
// requiring a real tailscale binary.
var statusCommand = func(ctx context.Context) *exec.Cmd {
	return exec.CommandContext(ctx, "tailscale", "status", "--json")
}

type PeerStatus struct {
	ID           string   `json:"ID"`
	HostName     string   `json:"HostName"`
	DNSName      string   `json:"DNSName"`
	TailscaleIPs []string `json:"TailscaleIPs"`
	Addrs        []string `json:"Addrs"`
	Tags         []string `json:"Tags"`
	OS           string   `json:"OS"`
	Online       bool     `json:"Online"`
	Active       bool     `json:"Active"`
	Relay        string   `json:"Relay"`
	RxBytes      int64    `json:"RxBytes"`
	TxBytes      int64    `json:"TxBytes"`
}

type Status struct {
	Self struct {
		ID           string   `json:"ID"`
		PublicKey    string   `json:"PublicKey"`
		HostName     string   `json:"HostName"`
		DNSName      string   `json:"DNSName"`
		TailscaleIPs []string `json:"TailscaleIPs"`
		Addrs        []string `json:"Addrs"`
		Tags         []string `json:"Tags"`
		OS           string   `json:"OS"`
		Online       bool     `json:"Online"`
		ExitNode     bool     `json:"ExitNode"`
	} `json:"Self"`
	// BackendState is the daemon's ipn state ("Running", "Stopped",
	// "NeedsLogin", ...). It is what tells the UI whether the mesh is actually
	// up, as opposed to merely having peers in the netmap.
	BackendState string                `json:"BackendState"`
	Peer         map[string]PeerStatus `json:"Peer"`
}

// GetLocalStatus queries tailscale status via the tailscale CLI or local socket.
// The query is bounded by statusTimeout.
func GetLocalStatus() (*Status, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	return GetLocalStatusContext(ctx)
}

// GetLocalStatusContext queries tailscale status, honouring ctx so a hung
// subprocess is killed when the context is done.
func GetLocalStatusContext(ctx context.Context) (*Status, error) {
	cmd := statusCommand(ctx)
	out, err := cmd.Output()
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("tailscale status timed out: %w", ctxErr)
		}
		return nil, fmt.Errorf("failed to execute tailscale status: %w", err)
	}

	var status Status
	if err := json.Unmarshal(out, &status); err != nil {
		return nil, fmt.Errorf("failed to decode tailscale json: %w", err)
	}
	return &status, nil
}
