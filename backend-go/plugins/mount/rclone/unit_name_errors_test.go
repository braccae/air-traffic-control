package rclone_test

import (
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

// The unit-name error arms in rclone.go are reachable through the public
// Compile API because every ATC-side validator accepts a ".." parent
// component:
//
//   - isSafeRemoteName (rclone.go:828) allows dots, so name "a..b" passes and
//     ServiceUnitName("a..b") is "rclone-a..b.service";
//   - the mountTarget check (rclone.go:350-356) only requires an absolute path
//     without shell metacharacters, so "/mnt/a..b" passes and MountUnitName
//     escapes it to "mnt-a..b.mount" (escapeUnitPathComponent keeps a dot at
//     index > 0);
//   - systemd.NormalizeUnitName (pkg/systemd/systemd.go:118-133) rejects any
//     name containing ".." before the unit-name regex runs.
//
// The errors are asserted by content, not just non-nil: the plugin returns
// NormalizeUnitName's error unwrapped, so the message names the offending unit.

func compileInstallErr(t *testing.T, opts map[string]any) error {
	t.Helper()
	_, err := rcloneActor(t).Compile(plugin.HostFacts{OSFamily: "linux"}, "install_remote", opts)
	if err == nil {
		t.Fatalf("expected Compile to fail for %+v", opts)
	}
	return err
}

func assertUnitNameError(t *testing.T, err error, wantUnit string) {
	t.Helper()
	want := `invalid systemd unit name "` + wantUnit + `"`
	if !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not contain %q", err, want)
	}
}

// Dotted remote names pass isSafeRemoteName, so the failure happens later, in
// the unit-name normalization of serviceUnitSteps (rclone.go:581-584) and
// scriptPolicySteps (rclone.go:649-652), including the compileInstall call
// sites that forward the error (rclone.go:407-410 and 444-447).
func TestRcloneCompileInstall_ServiceAndScriptUnitNameErrors(t *testing.T) {
	base := map[string]any{
		"name":          "a..b",
		"configContent": "[a..b]\ntype = sftp\n",
		"mountTarget":   "/mnt/data",
	}
	tests := []struct {
		name   string
		policy string
	}{
		{name: "service unit", policy: "systemd-mount"},
		{name: "script unit", policy: "script"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := map[string]any{"policy": tt.policy}
			for k, v := range base {
				opts[k] = v
			}
			assertUnitNameError(t, compileInstallErr(t, opts), "rclone-a..b.service")
		})
	}
}

// A single dot is fine: escapeUnitPathComponent keeps dots after index 0 and
// NormalizeUnitName only rejects the ".." parent component. This is the
// positive control for the error tests above, exercising both unit builders.
func TestRcloneCompileInstall_SingleDotIsAccepted(t *testing.T) {
	opts := map[string]any{
		"name":          "a.b",
		"configContent": "x",
		"mountTarget":   "/mnt/a.b",
		"policy":        "systemd-automount",
	}
	if _, err := rcloneActor(t).Compile(plugin.HostFacts{OSFamily: "linux"}, "install_remote", opts); err != nil {
		t.Fatalf("expected dotted name/target to compile, got %v", err)
	}
}

// Ceiling: the automount unit-name arm (rclone.go:503-506) is unreachable.
// MountUnitName and AutomountUnitName share MountUnitBaseName, a pure string
// function, and unitNameRe accepts both the ".mount" and ".automount" suffix.
// If the mount name is rejected for containing "..", control never reaches the
// automount normalization; if it passes, the automount name has the identical
// prefix and is accepted by the same regex. No input can make the second
// NormalizeUnitName fail after the first succeeded, so this arm has no test.
// The assertion below pins the observable consequence: the error names the
// .mount unit, proving the first normalization failed.
func TestRcloneCompileInstall_AutomountUnitNameArmIsCeiling(t *testing.T) {
	opts := map[string]any{
		"name":          "hetzner",
		"configContent": "x",
		"mountTarget":   "/mnt/a..b",
		"policy":        "systemd-automount",
	}
	err := compileInstallErr(t, opts)
	assertUnitNameError(t, err, "mnt-a..b.mount")
	if strings.Contains(err.Error(), ".automount") {
		t.Errorf("expected the mount-unit normalization to fail first, got %q", err)
	}
}
