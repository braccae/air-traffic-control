package service

import (
	"context"
	"fmt"
	"strings"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/winshell"
)

// windowsManager is the manager name reported in the read payload for Windows
// hosts, so the frontend can tell the Service Control Manager apart from
// systemd/SysV.
const windowsManager = "windows"

// isWindowsHost reports whether the target runs Windows. Windows services are
// managed through the Service Control Manager over WinRM/OpenSSH PowerShell,
// not systemd.
func isWindowsHost(h plugin.HostFacts) bool {
	return strings.EqualFold(strings.TrimSpace(h.OSFamily), "windows")
}

// windowsServiceRecord mirrors the Win32_Service CIM projection.
type windowsServiceRecord struct {
	Name        string `json:"Name"`
	DisplayName string `json:"DisplayName"`
	State       string `json:"State"`
	StartMode   string `json:"StartMode"`
	ProcessID   *int   `json:"ProcessId"`
	StartName   string `json:"StartName"`
}

// listWindowsServicesScript projects the Service Control Manager state. It is
// sent as an encoded command, never spliced into a shell string.
const listWindowsServicesScript = `$ErrorActionPreference = 'Stop'
Get-CimInstance Win32_Service |
  Select-Object Name, DisplayName, State, StartMode, ProcessId, StartName |
  Sort-Object Name |
  ConvertTo-Json -Compress`

// probeWindowsServices verifies that the Service Control Manager is reachable
// through the current transport.
func probeWindowsServices(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (plugin.Detection, error) {
	out, err := winshell.Run(ctx, r, h, `$ErrorActionPreference = 'Stop'; (Get-CimInstance Win32_Service | Measure-Object).Count`)
	if err != nil {
		return plugin.Detection{Detected: false, Status: "UNAVAILABLE", Error: err.Error()}, nil
	}
	count := strings.TrimSpace(out)
	return plugin.Detection{
		Detected: true,
		Status:   "ONLINE",
		Details:  fmt.Sprintf("%s Windows services", count),
	}, nil
}

// windowsState maps a Service Control Manager state onto the active/sub pair
// the service view already understands.
func windowsState(state string) (active, sub string) {
	norm := strings.ToLower(strings.TrimSpace(state))
	switch norm {
	case "running":
		return "active", "running"
	case "stopped":
		return "inactive", "stopped"
	case "paused":
		return "active", "paused"
	case "start pending":
		return "activating", "start"
	case "stop pending":
		return "deactivating", "stop"
	case "continue pending":
		return "activating", "continue"
	case "pause pending":
		return "deactivating", "pause"
	case "":
		return "unknown", "unknown"
	default:
		return norm, norm
	}
}

// readWindowsServices lists every service with its state and startup mode.
func readWindowsServices(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (ServiceReadPayload, error) {
	out, err := winshell.Run(ctx, r, h, listWindowsServicesScript)
	if err != nil {
		return ServiceReadPayload{}, fmt.Errorf("windows service query failed: %w", err)
	}
	records, err := winshell.DecodeJSONList[windowsServiceRecord](out)
	if err != nil {
		return ServiceReadPayload{}, fmt.Errorf("windows service query returned unparseable output: %w", err)
	}

	units := make([]ServiceUnit, 0, len(records))
	for _, rec := range records {
		active, sub := windowsState(rec.State)
		startMode := strings.TrimSpace(rec.StartMode)
		units = append(units, ServiceUnit{
			Unit:          rec.Name,
			Load:          "loaded",
			Active:        active,
			Sub:           sub,
			Description:   rec.DisplayName,
			UnitFileState: startMode,
			Enabled:       strings.EqualFold(startMode, "auto") || strings.EqualFold(startMode, "automatic"),
			Scope:         "system",
		})
	}

	return ServiceReadPayload{
		Manager:  windowsManager,
		Services: units,
	}, nil
}

// windowsServiceOptions are the options shared by every per-service Windows
// action.
func windowsServiceOptions() []plugin.OptionSchema {
	return []plugin.OptionSchema{
		{Name: "name", Type: "string", Required: true, Description: "Windows service name (e.g. Spooler)"},
	}
}

// compileWindowsService compiles a service action into a native
// ansible.windows.win_service task (or win_reboot for power operations).
func compileWindowsService(h plugin.HostFacts, action string, opts map[string]any) (plugin.TaskSpec, error) {
	norm := strings.ToLower(strings.TrimSpace(action))
	if opts == nil {
		opts = map[string]any{}
	}

	switch norm {
	case "daemon-reload", "daemon_reload", "write-dropin", "write_dropin", "install-dropin":
		return plugin.TaskSpec{}, fmt.Errorf("%s is a systemd action and is not supported on Windows hosts", action)
	case "reboot":
		timeout := defaultRebootTimeoutSeconds()
		if t, ok := opts["timeout"].(int); ok && t > 0 {
			timeout = t
		} else if tf, ok := opts["timeout"].(float64); ok && tf > 0 {
			timeout = int(tf)
		}
		msg, _ := opts["msg"].(string)
		if strings.TrimSpace(msg) == "" {
			msg = defaultRebootMessage()
		}
		return plugin.TaskSpec{
			Name: fmt.Sprintf("Reboot Windows node %s", h.NodeID),
			Steps: []plugin.TaskStep{
				{
					Name:   fmt.Sprintf("Reboot Windows host (%s)", msg),
					Module: "ansible.windows.win_reboot",
					Params: map[string]any{
						"msg":            msg,
						"reboot_timeout": timeout,
					},
				},
			},
		}, nil
	}

	name, _ := opts["name"].(string)
	if strings.TrimSpace(name) == "" {
		name, _ = opts["service"].(string)
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return plugin.TaskSpec{}, fmt.Errorf("service name is required")
	}

	params := map[string]any{"name": name}
	var label string
	switch norm {
	case "start":
		params["state"] = "started"
		label = fmt.Sprintf("Start Windows service %s", name)
	case "stop":
		params["state"] = "stopped"
		if force, ok := opts["force_dependent_services"].(bool); ok {
			params["force_dependent_services"] = force
		}
		label = fmt.Sprintf("Stop Windows service %s", name)
	case "restart":
		params["state"] = "restarted"
		label = fmt.Sprintf("Restart Windows service %s", name)
	case "enable":
		params["start_mode"] = "auto"
		label = fmt.Sprintf("Enable Windows service %s at boot", name)
	case "disable":
		params["start_mode"] = "disabled"
		label = fmt.Sprintf("Disable Windows service %s at boot", name)
	default:
		return plugin.TaskSpec{}, fmt.Errorf("unsupported Windows service action: %s", action)
	}

	return plugin.TaskSpec{
		Name: label,
		Steps: []plugin.TaskStep{
			{
				Name:   label,
				Module: "ansible.windows.win_service",
				Params: params,
			},
		},
	}, nil
}
