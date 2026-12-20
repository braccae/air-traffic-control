package kernel

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestParseModules(t *testing.T) {
	t.Run("valid lines", func(t *testing.T) {
		modules, warnings := parseModules(strings.Join([]string{
			"zfs 1234 2 spl,znvpair Live 0x0000000000000000",
			"spl 100 1 - Live 0x0000000000000000",
			"znvpair 50 1 spl Loading 0x0000000000000000",
			"",
		}, "\n"))
		if len(warnings) != 0 {
			t.Errorf("warnings = %v, want none", warnings)
		}
		want := []Module{
			{Name: "spl", SizeBytes: 100, RefCount: 1, Dependencies: []string{}, State: "Live"},
			{Name: "zfs", SizeBytes: 1234, RefCount: 2, Dependencies: []string{"spl", "znvpair"}, State: "Live"},
			{Name: "znvpair", SizeBytes: 50, RefCount: 1, Dependencies: []string{"spl"}, State: "Loading"},
		}
		if !reflect.DeepEqual(modules, want) {
			t.Errorf("modules = %+v, want %+v", modules, want)
		}
	})

	t.Run("malformed line with four fields", func(t *testing.T) {
		modules, warnings := parseModules("four 1 2 -\nfive 1 2 - Live\n")
		if len(modules) != 1 || modules[0].Name != "five" {
			t.Errorf("modules = %+v, want only the five-field line", modules)
		}
		if !reflect.DeepEqual(warnings, []string{"skipped 1 malformed module lines"}) {
			t.Errorf("warnings = %v", warnings)
		}
	})

	t.Run("cap at 512", func(t *testing.T) {
		lines := make([]string, 0, maxModules+1)
		for i := 0; i < maxModules+1; i++ {
			lines = append(lines, fmt.Sprintf("mod%03d 1 0 - Live 0x0", i))
		}
		modules, warnings := parseModules(strings.Join(lines, "\n"))
		if len(modules) != maxModules {
			t.Errorf("modules = %d, want %d", len(modules), maxModules)
		}
		if len(warnings) != 1 || !strings.Contains(warnings[0], "truncated") {
			t.Errorf("warnings = %v, want a truncation warning", warnings)
		}
	})

	t.Run("empty", func(t *testing.T) {
		modules, warnings := parseModules("")
		if modules == nil || len(modules) != 0 || len(warnings) != 0 {
			t.Errorf("modules/warnings = %v/%v, want empty non-nil", modules, warnings)
		}
	})
}

func TestParseTaint(t *testing.T) {
	cases := []struct {
		name      string
		in        string
		wantMask  int
		wantFlags []string
		wantWarn  bool
	}{
		{name: "clean", in: "0\n", wantMask: 0, wantFlags: []string{}},
		{name: "proprietary", in: "1", wantMask: 1, wantFlags: []string{"proprietary_module"}},
		{name: "forced unload", in: "8", wantMask: 8, wantFlags: []string{"forced_module_unload"}},
		{name: "kernel warning", in: "512", wantMask: 512, wantFlags: []string{"kernel_warning"}},
		{
			name: "combined", in: "521", wantMask: 521,
			wantFlags: []string{"proprietary_module", "forced_module_unload", "kernel_warning"},
		},
		{name: "unknown bit", in: "1048576", wantMask: 1048576, wantFlags: []string{"unknown_bit_20"}},
		{name: "non numeric", in: "abc", wantWarn: true, wantFlags: []string{}},
		{name: "negative", in: "-1", wantWarn: true, wantFlags: []string{}},
		{name: "empty", in: "", wantWarn: true, wantFlags: []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mask, flags, warnings := parseTaint(tc.in)
			if mask != tc.wantMask || !reflect.DeepEqual(flags, tc.wantFlags) {
				t.Errorf("mask/flags = %d/%v, want %d/%v", mask, flags, tc.wantMask, tc.wantFlags)
			}
			if (len(warnings) > 0) != tc.wantWarn {
				t.Errorf("warnings = %v, wantWarn %v", warnings, tc.wantWarn)
			}
		})
	}
}

func TestParseUptime(t *testing.T) {
	if seconds, warnings := parseUptime("206670.84 957881.88\n"); seconds != 206670.84 || len(warnings) != 0 {
		t.Errorf("uptime = %v, warnings = %v", seconds, warnings)
	}
	if seconds, warnings := parseUptime(""); seconds != 0 || len(warnings) != 1 {
		t.Errorf("empty uptime = %v, warnings = %v", seconds, warnings)
	}
	if seconds, warnings := parseUptime("not-a-number 1"); seconds != 0 || len(warnings) != 1 {
		t.Errorf("malformed uptime = %v, warnings = %v", seconds, warnings)
	}
}

func TestParseCmdline(t *testing.T) {
	cmdline, args, warnings := parseCmdline("  root=/dev/sda1 quiet console=tty0 \n")
	if cmdline != "root=/dev/sda1 quiet console=tty0" || len(args) != 3 || len(warnings) != 0 {
		t.Errorf("cmdline/args/warnings = %q/%v/%v", cmdline, args, warnings)
	}
	if emptyLine, emptyArgs, emptyWarnings := parseCmdline(" \n"); emptyLine != "" || emptyArgs == nil || len(emptyArgs) != 0 || len(emptyWarnings) != 0 {
		t.Errorf("empty cmdline = %q/%v/%v, want empty non-nil args", emptyLine, emptyArgs, emptyWarnings)
	}

	many := make([]string, 0, maxCmdlineArgs+1)
	for i := 0; i < maxCmdlineArgs+1; i++ {
		many = append(many, fmt.Sprintf("arg%d", i))
	}
	_, cappedArgs, capWarnings := parseCmdline(strings.Join(many, " "))
	if len(cappedArgs) != maxCmdlineArgs || len(capWarnings) != 1 {
		t.Errorf("args = %d, warnings = %v, want cap %d and a warning", len(cappedArgs), capWarnings, maxCmdlineArgs)
	}
}

func TestParseBootKernels(t *testing.T) {
	out := strings.Join([]string{
		"/boot/vmlinuz-6.1.0",
		"/boot/vmlinuz-linux", // Arch: not a version
		"/boot/vmlinuz-6.1.0", // duplicate
		"/boot/vmlinuz-6.0.5",
		"/boot/vmlinuz-", // empty suffix
		"not-a-kernel-path",
		"",
	}, "\n")
	want := []string{"6.1.0", "6.0.5"}
	if got := parseBootKernels(out); !reflect.DeepEqual(got, want) {
		t.Errorf("kernels = %v, want %v", got, want)
	}

	t.Run("cap keeps the newest versions", func(t *testing.T) {
		got := parseBootKernels(strings.Join(bootKernelLines(35), "\n"))
		want := make([]string, 0, maxBootKernels)
		for i := 35 - maxBootKernels + 1; i <= 35; i++ {
			want = append(want, fmt.Sprintf("6.1.0-%d-amd64", i))
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("kernels = %v, want the newest %d %v", got, maxBootKernels, want)
		}
		if len(got) != maxBootKernels || got[0] != "6.1.0-4-amd64" || got[len(got)-1] != "6.1.0-35-amd64" {
			t.Errorf("kernels = %v, want %d entries from 6.1.0-4-amd64 to 6.1.0-35-amd64", got, maxBootKernels)
		}
	})

	t.Run("duplicate beyond the cap does not evict the newest", func(t *testing.T) {
		lines := append(bootKernelLines(33), "/boot/vmlinuz-6.1.0-1-amd64")
		got := parseBootKernels(strings.Join(lines, "\n"))
		if len(got) != maxBootKernels {
			t.Fatalf("kernels = %d, want cap %d", len(got), maxBootKernels)
		}
		if got[0] != "6.1.0-2-amd64" || got[len(got)-1] != "6.1.0-33-amd64" {
			t.Errorf("kernels first/last = %q/%q, want 6.1.0-2-amd64/6.1.0-33-amd64", got[0], got[len(got)-1])
		}
	})

	if got := parseBootKernels(""); got == nil || len(got) != 0 {
		t.Errorf("empty kernels = %v, want empty non-nil", got)
	}
}

// bootKernelLines renders n ascending /boot/vmlinuz-6.1.0-<i>-amd64 lines, the
// order produced by the plugin's sort -V command.
func bootKernelLines(n int) []string {
	lines := make([]string, 0, n)
	for i := 1; i <= n; i++ {
		lines = append(lines, fmt.Sprintf("/boot/vmlinuz-6.1.0-%d-amd64", i))
	}
	return lines
}

func TestParseRebootPackages(t *testing.T) {
	got := parseRebootPackages("linux-image-6.1.0\n\n libc6 \nsystemd\n")
	if want := []string{"linux-image-6.1.0", "libc6", "systemd"}; !reflect.DeepEqual(got, want) {
		t.Errorf("packages = %v, want %v", got, want)
	}

	lines := make([]string, 0, maxRebootPackages+1)
	for i := 0; i < maxRebootPackages+1; i++ {
		lines = append(lines, fmt.Sprintf("pkg%d", i))
	}
	if got := parseRebootPackages(strings.Join(lines, "\n")); len(got) != maxRebootPackages {
		t.Errorf("packages = %d, want cap %d", len(got), maxRebootPackages)
	}

	if got := parseRebootPackages(""); got == nil || len(got) != 0 {
		t.Errorf("empty packages = %v, want empty non-nil", got)
	}
}

func TestFinalizeKernels(t *testing.T) {
	cases := []struct {
		name       string
		kernels    []string
		release    string
		wantNewest string
		wantPend   bool
	}{
		{name: "no kernels", kernels: []string{}, release: "6.1.0", wantPend: false},
		{name: "running newest", kernels: []string{"6.0.5", "6.1.0"}, release: "6.1.0", wantNewest: "6.1.0", wantPend: false},
		{name: "newer installed", kernels: []string{"6.0.5", "6.1.0"}, release: "6.0.5", wantNewest: "6.1.0", wantPend: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state := State{BootKernels: tc.kernels, Release: tc.release}
			finalizeKernels(&state)
			if state.NewestInstalledKernel != tc.wantNewest || state.KernelUpdatePending != tc.wantPend {
				t.Errorf("newest/pending = %q/%v, want %q/%v",
					state.NewestInstalledKernel, state.KernelUpdatePending, tc.wantNewest, tc.wantPend)
			}
		})
	}

	t.Run("newest installed kernel beyond the boot cap", func(t *testing.T) {
		state := State{
			BootKernels: parseBootKernels(strings.Join(bootKernelLines(35), "\n")),
			Release:     "6.1.0-1-amd64",
		}
		finalizeKernels(&state)
		if state.NewestInstalledKernel != "6.1.0-35-amd64" {
			t.Errorf("newest = %q, want 6.1.0-35-amd64", state.NewestInstalledKernel)
		}
		if !state.KernelUpdatePending {
			t.Error("kernelUpdatePending = false, want true")
		}
	})
}
