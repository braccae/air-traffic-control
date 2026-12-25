package profiles

import (
	"air-traffic-control/backend/pkg/plugin"
	"maps"
	"slices"
	"strings"
)

func Compile(profile Profile, hostID string) (plugin.TaskSpec, error) {
	hostID = strings.TrimSpace(hostID)
	if !namePattern.MatchString(hostID) {
		return plugin.TaskSpec{}, validationError{"invalid host ID"}
	}
	norm, err := normalize(profile)
	if err != nil {
		return plugin.TaskSpec{}, err
	}
	spec := plugin.TaskSpec{Name: "apply host profile " + norm.Name + " to " + hostID, Steps: []plugin.TaskStep{}}
	for _, name := range slices.Sorted(maps.Keys(norm.Packages)) {
		state := norm.Packages[name]
		spec.Steps = append(spec.Steps, plugin.TaskStep{Name: "ensure package " + name + " " + state, Module: "ansible.builtin.package", Params: map[string]any{"name": name, "state": state}})
	}
	for _, name := range slices.Sorted(maps.Keys(norm.Services)) {
		r := norm.Services[name]
		state := map[string]string{"active": "started", "inactive": "stopped"}[r.State]
		params := map[string]any{"name": name, "state": state}
		if r.Enabled != nil {
			params["enabled"] = *r.Enabled
		}
		spec.Steps = append(spec.Steps, plugin.TaskStep{Name: "ensure service " + name + " " + state, Module: "ansible.builtin.service", Params: params})
	}
	for _, m := range norm.Mounts {
		params := map[string]any{"path": m.Target, "state": "mounted"}
		if m.FSType != "" {
			params["fstype"] = m.FSType
		}
		spec.Steps = append(spec.Steps, plugin.TaskStep{Name: "ensure mount " + m.Target, Module: "ansible.posix.mount", Params: params})
	}
	for _, k := range slices.Sorted(maps.Keys(norm.Sysctls)) {
		spec.Steps = append(spec.Steps, plugin.TaskStep{Name: "set sysctl " + k, Module: "ansible.posix.sysctl",
			Params: map[string]any{"name": k, "value": norm.Sysctls[k], "state": "present", "sysctl_set": true}})
	}
	return spec, nil
}
