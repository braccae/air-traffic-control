package nodeapi

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"air-traffic-control/backend/plugins/connection/winrm"
)

// windowsProbeScript is the bounded, read-only PowerShell probe run over WinRM.
// It interpolates no user input: every value comes from the remote host's own
// CIM classes, and a failed class simply leaves that field null (never a guess).
// Secure Boot is the only value that needs interpretation: Confirm-SecureBootUEFI
// throws on legacy BIOS or when the account cannot ask, and that case stays
// "Unknown" instead of being reported as Disabled.
const windowsProbeScript = `$os = Get-CimInstance -ClassName Win32_OperatingSystem
$cs = Get-CimInstance -ClassName Win32_ComputerSystem
$cpu = Get-CimInstance -ClassName Win32_Processor | Select-Object -First 1
$board = Get-CimInstance -ClassName Win32_BaseBoard
$bios = Get-CimInstance -ClassName Win32_BIOS
$secureBoot = 'Unknown'
try {
  $sb = Confirm-SecureBootUEFI -ErrorAction Stop
  if ($sb -eq $true) { $secureBoot = 'Enabled' } elseif ($sb -eq $false) { $secureBoot = 'Disabled' }
} catch { }
$biosDate = ''
if ($bios.ReleaseDate) { $biosDate = $bios.ReleaseDate.ToString('yyyy-MM-dd') }
[pscustomobject]@{
  osCaption = $os.Caption
  osVersion = $os.Version
  osBuild = $os.BuildNumber
  osArch = $os.OSArchitecture
  cpu = $cpu.Name
  vcpus = $cs.NumberOfLogicalProcessors
  ramBytes = $cs.TotalPhysicalMemory
  boardVendor = $board.Manufacturer
  boardModel = $board.Product
  biosVendor = $bios.Manufacturer
  biosVersion = $bios.SMBIOSBIOSVersion
  biosDate = $biosDate
  secureBoot = $secureBoot
} | ConvertTo-Json -Compress`

// windowsProbeTimeout bounds one WinRM hardware probe.
const windowsProbeTimeout = 20 * time.Second

// WindowsProbeCommand returns the read-only PowerShell script used to discover
// hardware on a Windows host over WinRM.
func WindowsProbeCommand() string {
	return windowsProbeScript
}

// isWindowsNode reports whether a node is reached over WinRM: its node type
// names Windows, or its connection plugin is WinRM.
func isWindowsNode(node *Object) bool {
	if node == nil {
		return false
	}
	nodeType, _ := node.GetString("nodeType")
	if strings.Contains(strings.ToLower(nodeType), "win") {
		return true
	}
	switch connectionPluginForNode(node) {
	case "connection/winrm", "winrm":
		return true
	}
	return false
}

// windowsText returns a trimmed string field, or "" for a missing/wrong-typed
// value. The probe never coerces a number or bool into a hardware string.
func windowsText(v any) string {
	s, ok := v.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(s)
}

// windowsNumber accepts a JSON number or a numeric string; anything else is
// ignored so a malformed field cannot become a made-up spec.
func windowsNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		if err == nil {
			return parsed, true
		}
	}
	return 0, false
}

// windowsJoinParts joins the non-empty parts with one space and collapses any
// run of whitespace the host reported.
func windowsJoinParts(parts ...string) string {
	kept := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			kept = append(kept, p)
		}
	}
	return reSpaces.ReplaceAllString(strings.TrimSpace(strings.Join(kept, " ")), " ")
}

// ParseWindowsProbeOutput parses the JSON object emitted by
// WindowsProbeCommand into ProbedHardware. PowerShell noise around the object
// (warning lines, blank lines) is tolerated; a decoded object with missing
// fields is a valid partial probe, not an error.
func ParseWindowsProbeOutput(raw string) (ProbedHardware, error) {
	trimmed := strings.TrimSpace(raw)
	start := strings.Index(trimmed, "{")
	end := strings.LastIndex(trimmed, "}")
	if start == -1 || end == -1 || end < start {
		return ProbedHardware{}, fmt.Errorf("no JSON object found in Windows probe output")
	}

	var fields map[string]any
	if err := json.Unmarshal([]byte(trimmed[start:end+1]), &fields); err != nil {
		return ProbedHardware{}, fmt.Errorf("decode Windows probe JSON: %w", err)
	}

	// IOMMU is never left empty: ApplyProbe would then write "Disabled", which
	// Windows cannot honestly claim without a cheap read of the real state.
	hardware := ProbedHardware{IOMMU: "Unknown"}

	if cpu := windowsText(fields["cpu"]); cpu != "" {
		hardware.CPU = reSpaces.ReplaceAllString(cpu, " ")
	}
	if vcpus, ok := windowsNumber(fields["vcpus"]); ok && vcpus > 0 {
		hardware.VCPUs = int(vcpus)
	}
	if ramBytes, ok := windowsNumber(fields["ramBytes"]); ok && ramBytes > 0 {
		hardware.RamGiB = int(math.Round(ramBytes / (1024 * 1024 * 1024)))
	}

	hardware.Motherboard = windowsJoinParts(
		windowsText(fields["boardVendor"]),
		windowsText(fields["boardModel"]),
	)
	hardware.BIOS = windowsJoinParts(
		windowsText(fields["biosVendor"]),
		windowsText(fields["biosVersion"]),
	)

	caption := windowsText(fields["osCaption"])
	version := windowsText(fields["osVersion"])
	switch {
	case caption == "":
		// No caption means no honest OS description at all.
	case version == "":
		hardware.OSDescription = caption
	default:
		hardware.OSDescription = fmt.Sprintf("%s (%s)", caption, version)
	}

	if secureBoot := windowsText(fields["secureBoot"]); secureBoot != "" {
		hardware.SecureBoot = secureBoot
	}

	// Arch, IPMI and ECC are not probed on Windows and stay empty so
	// ApplyProbe keeps whatever the node already had.
	return hardware, nil
}

// probeWindowsHost runs the read-only hardware probe over the node's WinRM
// transport. Every failure is returned with the transport's exact message; no
// hardware value is fabricated.
func (a *API) probeWindowsHost(w http.ResponseWriter, r *http.Request, nodeObj *Object, nodeName string) {
	if a.winrmRunner == nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"success": false,
			"error":   "winrm runner factory is not configured",
		})
		return
	}

	runner, err := a.winrmRunner(hostFactsFromNode(nodeObj))
	if err != nil {
		errMsg := strings.TrimSpace(err.Error())
		if errMsg == "" {
			errMsg = fmt.Sprintf("WinRM runner for node %s could not be created", nodeName)
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"success": false,
			"error":   errMsg,
		})
		return
	}
	if runner == nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"success": false,
			"error":   fmt.Sprintf("WinRM runner for node %s is not configured", nodeName),
		})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), windowsProbeTimeout)
	defer cancel()

	out, err := runner.RunCommand(ctx, WindowsProbeCommand())
	if err != nil {
		errMsg := strings.TrimSpace(err.Error())
		if errMsg == "" {
			errMsg = fmt.Sprintf("Failed to probe hardware on node %s", nodeName)
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"success": false,
			"error":   errMsg,
		})
		return
	}

	hardware, err := ParseWindowsProbeOutput(out)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"success": false,
			"error":   fmt.Sprintf("Failed to parse hardware probe output from node %s: %v", nodeName, err),
		})
		return
	}

	a.finishProbe(w, nodeObj, hardware, out)
}

// probeWindowsHostUnbound runs the read-only hardware probe over WinRM for the
// ad-hoc (unbound) probe endpoint. Unlike the bound path it persists nothing:
// the caller only receives the host's real answer. https is a pointer so an
// absent value leaves the scheme to the WinRM plugin's port inference.
// passwordEnv, when non-empty, names the environment variable holding the
// WinRM password and wins over a saved password_env override.
func (a *API) probeWindowsHostUnbound(w http.ResponseWriter, r *http.Request, host string, nodeObj *Object, https *bool, passwordEnv string) {
	if a.winrmRunner == nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"success": false,
			"error":   "winrm runner factory is not configured",
		})
		return
	}

	facts := hostFactsFromNode(nodeObj)
	facts.OSFamily = "windows"
	passwordEnv = strings.TrimSpace(passwordEnv)
	if https != nil || passwordEnv != "" {
		// hostFactsFromNode builds a fresh map, but copy before mutating so the
		// override never leaks into a map this function did not create. Every
		// existing override survives; only the keys the request names change.
		overrides := make(map[string]string, len(facts.Overrides)+2)
		for k, v := range facts.Overrides {
			overrides[k] = v
		}
		if https != nil {
			overrides[winrm.OverrideWinRMHTTPS] = strconv.FormatBool(*https)
		}
		if passwordEnv != "" {
			overrides[winrm.OverridePasswordEnv] = passwordEnv
		}
		facts.Overrides = overrides
	}

	runner, err := a.winrmRunner(facts)
	if err != nil {
		errMsg := strings.TrimSpace(err.Error())
		if errMsg == "" {
			errMsg = fmt.Sprintf("WinRM runner for %s could not be created", host)
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"success": false,
			"error":   errMsg,
		})
		return
	}
	if runner == nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"success": false,
			"error":   fmt.Sprintf("WinRM runner for %s is not configured", host),
		})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), windowsProbeTimeout)
	defer cancel()

	out, err := runner.RunCommand(ctx, WindowsProbeCommand())
	if err != nil {
		errMsg := strings.TrimSpace(err.Error())
		if errMsg == "" {
			errMsg = fmt.Sprintf("Failed to probe hardware on %s", host)
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"success": false,
			"error":   errMsg,
		})
		return
	}

	hardware, err := ParseWindowsProbeOutput(out)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"success": false,
			"error":   fmt.Sprintf("Failed to parse hardware probe output from %s: %v", host, err),
		})
		return
	}

	// The unbound probe persists nothing: no ApplyProbe, no store write.
	writeJSON(w, http.StatusOK, probeHostResponse{
		Success:   true,
		Hardware:  hardware,
		RawOutput: out,
	})
}
