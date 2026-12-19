package apk

import "testing"

func TestSplitApkNameVersion(t *testing.T) {
	tests := []struct {
		in      string
		wantPkg string
		wantVer string
	}{
		{in: "musl-1.2.4_git20230717-r1", wantPkg: "musl", wantVer: "1.2.4_git20230717-r1"},
		{in: "busybox-extras-1.36.1-r4", wantPkg: "busybox-extras", wantVer: "1.36.1-r4"},
		{in: "pkg-1.0-r2", wantPkg: "pkg", wantVer: "1.0-r2"},
		{in: "pkg-1", wantPkg: "pkg", wantVer: "1"},
		{in: "noversion", wantPkg: "noversion", wantVer: ""},
		{in: "-1.2.3", wantPkg: "-1.2.3", wantVer: ""},
		{in: "", wantPkg: "", wantVer: ""},
	}
	for _, tc := range tests {
		pkg, ver := splitApkNameVersion(tc.in)
		if pkg != tc.wantPkg || ver != tc.wantVer {
			t.Errorf("splitApkNameVersion(%q) = (%q, %q), want (%q, %q)", tc.in, pkg, ver, tc.wantPkg, tc.wantVer)
		}
	}
}

func TestParseApkVersionOutputEdgeCases(t *testing.T) {
	if got := parseApkVersionOutput(""); got == nil || len(got) != 0 {
		t.Errorf("expected non-nil empty slice for empty input, got %#v", got)
	}
	if got := parseApkVersionOutput(" \r\n\t "); got == nil || len(got) != 0 {
		t.Errorf("expected non-nil empty slice for whitespace input, got %#v", got)
	}

	noisy := "\r\n" +
		"Installed: foo-1.0 < 2.0\r\n" +
		"WARNING: something < 1.0\r\n" +
		"no separator here\r\n" +
		"< 1.2.3\r\n" +
		"foo-1.0 <\r\n" +
		"openssl-3.0.0 < 3.0.1\r\n"

	updates := parseApkVersionOutput(noisy)
	if len(updates) != 1 {
		t.Fatalf("expected only the openssl line to parse, got %+v", updates)
	}
	if updates[0].Name != "openssl" || updates[0].CurrentVersion != "3.0.0" ||
		updates[0].NewVersion != "3.0.1" || !updates[0].Security {
		t.Errorf("unexpected openssl entry: %+v", updates[0])
	}
}

func TestIsCriticalUpdatePackage(t *testing.T) {
	for _, name := range []string{"musl", "linux-lts", "systemd", "glibc", "grub", "dbus", "kmod", "Intel-Microcode"} {
		if !isCriticalUpdatePackage(name) {
			t.Errorf("expected %q to be critical", name)
		}
	}
	for _, name := range []string{"busybox", "openssl", ""} {
		if isCriticalUpdatePackage(name) {
			t.Errorf("expected %q not to be critical", name)
		}
	}
}
