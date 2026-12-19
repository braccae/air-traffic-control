package readonlyapi

import "testing"

// TestParseEtcPasswdSkipsMalformedLines pins the two defensive continues in
// parseEtcPasswd: a line with too few colon fields and a line with non-numeric
// uid/gid.
func TestParseEtcPasswdSkipsMalformedLines(t *testing.T) {
	out := parseEtcPasswd("short:x:1\n"+
		"baduid:x:notanumber:1000::/home/bad:/bin/sh\n"+
		"ok:x:1000:1000::/home/ok:/bin/sh\n", "")

	if len(out) != 1 {
		t.Fatalf("users = %+v, want only the well-formed line", out)
	}
	if out[0].Username != "ok" || out[0].UID != 1000 || out[0].GID != 1000 {
		t.Fatalf("user = %+v", out[0])
	}
}
