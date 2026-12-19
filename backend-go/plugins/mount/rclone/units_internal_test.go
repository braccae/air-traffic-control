package rclone

import "testing"

// These internal tests pin the pure string helpers that build unit names,
// drop-in paths and [Mount] option lists, including empty and malformed input.

func TestMountUnitBaseName_EdgeCases(t *testing.T) {
	tests := []struct{ target, want string }{
		{"", "-"},
		{"   ", "-"},
		{"/", "-"},
		{"///", "-"},
		{"/mnt/rclone/hetzner", "mnt-rclone-hetzner"},
		{"/mnt//rclone/", "mnt-rclone"},
		{"/mnt/my_share", `mnt-my\x5fshare`},
		{"/mnt/.hidden", `mnt-\x2ehidden`},
		{"/mnt/a.b", "mnt-a.b"},
		{"/mnt/a:b", "mnt-a:b"},
		{"/mnt/a b", `mnt-a\x20b`},
	}
	for _, tt := range tests {
		if got := MountUnitBaseName(tt.target); got != tt.want {
			t.Errorf("MountUnitBaseName(%q) = %q, want %q", tt.target, got, tt.want)
		}
	}
}

func TestDropInPath_DefaultFileName(t *testing.T) {
	want := "/etc/systemd/system/rclone-hetzner.service.d/atc-rclone.conf"
	for _, dropin := range []string{"", "   "} {
		if got := DropInPath("rclone-hetzner.service", dropin); got != want {
			t.Errorf("DropInPath(%q) = %q, want %q", dropin, got, want)
		}
	}
	if got := DropInPath("rclone-hetzner.service", "override.conf"); got != "/etc/systemd/system/rclone-hetzner.service.d/override.conf" {
		t.Errorf("unexpected custom drop-in path: %q", got)
	}
}

func TestOptionsCSV(t *testing.T) {
	tests := []struct{ opts, want string }{
		{"", "_netdev"},
		{"   ", "_netdev"},
		{"single", "_netdev,single"},
		{"--vfs-cache-mode writes", "_netdev,--vfs-cache-mode,writes"},
		{"  a   b  ", "_netdev,a,b"},
	}
	for _, tt := range tests {
		if got := optionsCSV(tt.opts); got != tt.want {
			t.Errorf("optionsCSV(%q) = %q, want %q", tt.opts, got, tt.want)
		}
	}
}
