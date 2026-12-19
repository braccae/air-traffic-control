package service

import "testing"

func TestParseSystemctlText(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []ServiceUnit
	}{
		{
			name: "empty output",
			in:   "",
			want: nil,
		},
		{
			name: "blank lines are skipped",
			in:   "\n \n\t\n",
			want: nil,
		},
		{
			name: "lines with fewer than four fields are skipped",
			in:   "sshd.service loaded active\n",
			want: nil,
		},
		{
			name: "bullet and star prefixes are stripped",
			in: "● sshd.service loaded active running OpenSSH Server\n" +
				"* cron.service loaded active running Regular Background Program Processing Daemon\n",
			want: []ServiceUnit{
				{Unit: "sshd.service", Load: "loaded", Active: "active", Sub: "running", Description: "OpenSSH Server"},
				{Unit: "cron.service", Load: "loaded", Active: "active", Sub: "running", Description: "Regular Background Program Processing Daemon"},
			},
		},
		{
			name: "missing description is tolerated",
			in:   "dbus.service loaded active running\n",
			want: []ServiceUnit{
				{Unit: "dbus.service", Load: "loaded", Active: "active", Sub: "running"},
			},
		},
		{
			name: "multi word description is joined",
			in:   "NetworkManager.service loaded active running Network Manager\n",
			want: []ServiceUnit{
				{Unit: "NetworkManager.service", Load: "loaded", Active: "active", Sub: "running", Description: "Network Manager"},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := parseSystemctlText(tc.in)
			if len(got) != len(tc.want) {
				t.Fatalf("expected %d units, got %d (%+v)", len(tc.want), len(got), got)
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Errorf("unit %d: expected %+v, got %+v", i, tc.want[i], got[i])
				}
			}
		})
	}
}

func TestParseSysvText(t *testing.T) {
	in := " [ + ]  ssh\n" +
		" [ - ]  cron\n" +
		" [ ? ]  cryptdisks\n" +
		" [ + ]\n" +
		"garbage line\n" +
		"\n"

	got := parseSysvText(in)
	want := []ServiceUnit{
		{Unit: "ssh.service", Load: "loaded", Active: "active", Sub: "running", Description: "SysV service ssh"},
		{Unit: "cron.service", Load: "loaded", Active: "inactive", Sub: "stopped", Description: "SysV service cron"},
		{Unit: "cryptdisks.service", Load: "loaded", Active: "inactive", Sub: "stopped", Description: "SysV service cryptdisks"},
		{Unit: ".service", Load: "loaded", Active: "active", Sub: "running", Description: "SysV service "},
	}
	if len(got) != len(want) {
		t.Fatalf("expected %d units, got %d (%+v)", len(want), len(got), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("unit %d: expected %+v, got %+v", i, want[i], got[i])
		}
	}

	if empty := parseSysvText(""); len(empty) != 0 {
		t.Errorf("expected no units for empty output, got %+v", empty)
	}
}
