package kernel

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

const (
	// maxModules, maxCmdlineArgs, maxBootKernels and maxRebootPackages bound
	// the payload on busy hosts.
	maxModules        = 512
	maxCmdlineArgs    = 64
	maxBootKernels    = 32
	maxRebootPackages = 32
)

// taintFlagNames maps the kernel taint bit positions documented in
// Documentation/admin-guide/tainted-kernels.rst to stable names.
var taintFlagNames = []string{
	"proprietary_module",   // 0  G/P
	"forced_module_load",   // 1  F
	"smp_unsafe",           // 2  S
	"forced_module_unload", // 3  R
	"machine_check",        // 4  M
	"bad_page",             // 5  B
	"user",                 // 6  U
	"kernel_died",          // 7  D
	"acpi_overridden",      // 8  A
	"kernel_warning",       // 9  W
	"staging_driver",       // 10 C
	"workaround_bug",       // 11 I
	"out_of_tree",          // 12 O
	"unsigned_module",      // 13 E
	"softlockup",           // 14 L
	"live_patched",         // 15 K
	"aux",                  // 16 X
	"struct_page",          // 17 T
}

// parseModules parses /proc/modules lines of the shape
// "name size refcount deps state address". A line with fewer than five fields
// is skipped and counted in one warning. Dependencies are always a non-nil
// slice, and the result is sorted by name and capped.
func parseModules(out string) ([]Module, []string) {
	modules := make([]Module, 0)
	warnings := make([]string, 0)
	malformed := 0

	for _, raw := range strings.Split(out, "\n") {
		fields := strings.Fields(raw)
		if len(fields) == 0 {
			continue
		}
		if len(fields) < 5 {
			malformed++
			continue
		}
		module := Module{
			Name:         fields[0],
			Dependencies: []string{},
			State:        fields[4],
		}
		module.SizeBytes, _ = strconv.ParseInt(fields[1], 10, 64)
		module.RefCount, _ = strconv.Atoi(fields[2])
		if fields[3] != "-" {
			for _, dep := range strings.Split(fields[3], ",") {
				if dep = strings.TrimSpace(dep); dep != "" {
					module.Dependencies = append(module.Dependencies, dep)
				}
			}
		}
		modules = append(modules, module)
	}

	if malformed > 0 {
		warnings = append(warnings, fmt.Sprintf("skipped %d malformed module lines", malformed))
	}
	sort.SliceStable(modules, func(i, j int) bool { return modules[i].Name < modules[j].Name })
	if len(modules) > maxModules {
		modules = modules[:maxModules]
		warnings = append(warnings, fmt.Sprintf("module list truncated to %d entries", maxModules))
	}
	return modules, warnings
}

// parseTaint decodes the /proc/sys/kernel/tainted mask. A non-numeric or
// negative value is a warning and a zero mask. Known bits 0..17 get stable
// names, any other set bit is reported as unknown_bit_<n>.
func parseTaint(out string) (int, []string, []string) {
	flags := make([]string, 0)
	value := strings.TrimSpace(out)
	tainted, err := strconv.Atoi(value)
	if err != nil || tainted < 0 {
		return 0, flags, []string{fmt.Sprintf("invalid taint mask %q", value)}
	}
	for remaining, bit := tainted, 0; remaining != 0; remaining, bit = remaining>>1, bit+1 {
		if remaining&1 == 0 {
			continue
		}
		if bit < len(taintFlagNames) {
			flags = append(flags, taintFlagNames[bit])
		} else {
			flags = append(flags, fmt.Sprintf("unknown_bit_%d", bit))
		}
	}
	return tainted, flags, nil
}

// parseUptime reads the first field of /proc/uptime as seconds. Empty or
// malformed output is a warning and zero.
func parseUptime(out string) (float64, []string) {
	fields := strings.Fields(out)
	if len(fields) == 0 {
		return 0, []string{"malformed /proc/uptime: empty output"}
	}
	seconds, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return 0, []string{fmt.Sprintf("malformed /proc/uptime value %q", fields[0])}
	}
	return seconds, nil
}

// parseCmdline trims /proc/cmdline and splits it on whitespace, capping the
// argument list. The trimmed string is kept verbatim.
func parseCmdline(out string) (string, []string, []string) {
	cmdline := strings.TrimSpace(out)
	args := []string{}
	args = append(args, strings.Fields(cmdline)...)
	warnings := make([]string, 0)
	if len(args) > maxCmdlineArgs {
		args = args[:maxCmdlineArgs]
		warnings = append(warnings, fmt.Sprintf("cmdline truncated to %d arguments", maxCmdlineArgs))
	}
	return cmdline, args, warnings
}

// parseBootKernels keeps the version suffix of /boot/vmlinuz-* paths whose
// suffix starts with a digit (so Arch's vmlinuz-linux is not a version),
// dedupes preserving the command's version order, and caps the list at
// maxBootKernels. The command lists versions in ascending sort -V order and
// finalizeKernels treats the last entry as the newest, so the cap keeps the
// newest entries (the tail) and drops the oldest from the front.
func parseBootKernels(out string) []string {
	kernels := make([]string, 0)
	seen := make(map[string]bool)
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		version, ok := strings.CutPrefix(line, "/boot/vmlinuz-")
		if !ok || version == "" || version[0] < '0' || version[0] > '9' || seen[version] {
			continue
		}
		seen[version] = true
		kernels = append(kernels, version)
		if len(kernels) > maxBootKernels {
			kernels = kernels[1:]
		}
	}
	return kernels
}

// parseRebootPackages returns the non-empty trimmed lines of
// /var/run/reboot-required.pkgs, capped.
func parseRebootPackages(out string) []string {
	packages := make([]string, 0)
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		packages = append(packages, line)
		if len(packages) == maxRebootPackages {
			break
		}
	}
	return packages
}

// finalizeKernels derives the newest installed kernel from the kept /boot list
// and flags a pending update when it differs from the running release.
func finalizeKernels(state *State) {
	if n := len(state.BootKernels); n > 0 {
		state.NewestInstalledKernel = state.BootKernels[n-1]
	}
	state.KernelUpdatePending = state.NewestInstalledKernel != "" && state.NewestInstalledKernel != state.Release
}

// summarize aggregates the finalized state for quick display.
func summarize(state State) Summary {
	return Summary{
		Modules:             len(state.Modules),
		Tainted:             state.Tainted != 0,
		RebootRequired:      state.RebootRequired,
		KernelUpdatePending: state.KernelUpdatePending,
	}
}
