package cloudflaremesh

import (
	"strings"
)

// warpStatusCommand asks the locally installed Cloudflare One Client for its
// connection status and version. It is deliberately a plain command string:
// plugin.Runner executes shell commands on the target host.
const warpStatusCommand = "warp-cli --accept-tos status 2>&1; warp-cli --version 2>&1"

// hostnameCommand reports the target host's short name, used to match the host
// to its Cloudflare Mesh node when no explicit node name is configured.
const hostnameCommand = "hostname -s 2>/dev/null || uname -n"

// warpClientStatus is the parsed, non-secret view of the local Mesh client.
type warpClientStatus struct {
	// Installed is true when warp-cli answered with a recognizable status or
	// version line; a missing binary or unreachable daemon stays false.
	Installed bool `json:"installed"`
	// Version is the client version reported by `warp-cli --version`.
	Version string `json:"version,omitempty"`
	// Status is the raw status word, e.g. "Connected" or "Disconnected".
	Status string `json:"status,omitempty"`
	// Connected is true only for an explicit Connected status.
	Connected bool `json:"connected"`
	// Error carries a real failure (missing binary, daemon unreachable).
	Error string `json:"error,omitempty"`
	// Raw is the trimmed command output, kept for diagnosis.
	Raw string `json:"raw,omitempty"`
}

// parseWarpCLIOutput parses `warp-cli status` plus `warp-cli --version` output.
// It never invents a status: unrecognised output yields Installed=false with the
// real text preserved in Raw/Error.
func parseWarpCLIOutput(out string) warpClientStatus {
	status := warpClientStatus{}
	lines := strings.Split(out, "\n")
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		lower := strings.ToLower(line)

		switch {
		case strings.HasPrefix(lower, "status update:"):
			status.Status = strings.TrimSpace(line[len("status update:"):])
		case strings.HasPrefix(lower, "status:"):
			status.Status = strings.TrimSpace(line[len("status:"):])
		case strings.HasPrefix(lower, "warp-cli"):
			rest := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line[len("warp-cli"):]), ":"))
			// Some builds print "warp-cli 2026.9.1.0", but a shell also reports
			// "warp-cli: command not found" on the same prefix.
			if rest != "" && !looksLikeWarpError(rest) {
				status.Version = rest
			}
		}
	}

	// warp-cli reports daemon failures through the same "Status update:" line.
	// They are errors, not a connection state.
	if status.Status != "" && looksLikeWarpError(status.Status) {
		if status.Error == "" {
			status.Error = status.Status
		}
		status.Status = ""
	}
	if status.Status != "" {
		status.Connected = strings.EqualFold(status.Status, "connected")
	}
	// Installed means the client actually answered with a connection state; a
	// version-only answer (daemon down) is reported as unavailable.
	status.Installed = status.Status != ""

	trimmed := strings.TrimSpace(out)
	status.Raw = trimmed
	if !status.Installed && trimmed != "" {
		// Preserve the client's real complaint (command not found, daemon
		// unreachable, ...) instead of a generic "unavailable".
		status.Error = trimmed
	}
	return status
}

// looksLikeWarpError reports whether a warp-cli line is a failure message rather
// than a version string.
func looksLikeWarpError(line string) bool {
	lower := strings.ToLower(line)
	for _, marker := range []string{"not found", "unable", "error", "failed", "denied"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// warpStatusFromCommandResult folds a runner error into the parsed status so a
// non-zero exit never looks like a healthy client.
func warpStatusFromCommandResult(out string, err error) warpClientStatus {
	status := parseWarpCLIOutput(out)
	if err != nil {
		status.Connected = false
		if status.Error == "" {
			status.Error = err.Error()
		}
	}
	return status
}
