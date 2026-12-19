package apt_test

import (
	"testing"

	"air-traffic-control/backend/plugins/package/apt"
)

func TestParseAptCheckUpdateOutput_EmptyAndHeaderOnly(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"empty", ""},
		{"whitespace", " \t\r\n  \n"},
		{"headers only", "Reading package lists... Done\nBuilding dependency tree... Done\nListing...\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := apt.ParseAptCheckUpdateOutput(tc.raw)
			if got == nil {
				t.Fatal("expected a non-nil empty slice")
			}
			if len(got) != 0 {
				t.Errorf("expected no updates, got %+v", got)
			}
		})
	}
}

func TestParseAptCheckUpdateOutput_MalformedAndPartial(t *testing.T) {
	raw := "Inst\n" +
		"Inst broken-without-version\n" +
		"not/a/valid line\n" +
		"garbage [upgradable from: 1.0]\n"
	got := apt.ParseAptCheckUpdateOutput(raw)
	if len(got) != 0 {
		t.Errorf("expected malformed lines to be ignored, got %+v", got)
	}
}

func TestParseAptCheckUpdateOutput_CRLFAndSecurityRepo(t *testing.T) {
	raw := "Inst curl [1.0] (2.0 Ubuntu:22.04/jammy-Security [amd64])\r\n" +
		"openssl/jammy-updates 3.0.2 amd64 [upgradable from: 3.0.1]\r\n"

	got := apt.ParseAptCheckUpdateOutput(raw)
	if len(got) != 2 {
		t.Fatalf("expected 2 updates from CRLF input, got %d: %+v", len(got), got)
	}
	if got[0].Name != "curl" || got[0].CurrentVersion != "1.0" || got[0].NewVersion != "2.0" || got[0].Arch != "amd64" {
		t.Errorf("unexpected Inst entry: %+v", got[0])
	}
	if !got[0].Security {
		t.Error("expected security entry to be flagged (case-insensitive repository match)")
	}
	if got[1].Name != "openssl" || got[1].CurrentVersion != "3.0.1" || got[1].NewVersion != "3.0.2" {
		t.Errorf("unexpected apt-list entry: %+v", got[1])
	}
	if got[1].Security {
		t.Error("expected non-security repository not to be flagged")
	}
}
