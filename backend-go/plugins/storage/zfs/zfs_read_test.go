package zfs_test

import (
	"context"
	"errors"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func TestZFSPlugin_ReadNilRunner(t *testing.T) {
	p := newZFSPlugin(t)

	reader, ok := any(p).(plugin.Reader)
	if !ok {
		t.Fatal("expected plugin.Reader implementation")
	}
	data, err := reader.Read(context.Background(), nil, plugin.HostFacts{OSFamily: "linux"})
	if err == nil {
		t.Fatal("expected error for nil runner")
	}
	if data != nil {
		t.Errorf("expected nil data on error, got %#v", data)
	}
}

func TestZFSPlugin_ReadCommandError(t *testing.T) {
	p := newZFSPlugin(t)

	runner := &probeRunner{rules: []probeRule{
		{match: "findmnt", err: errors.New("command execution failed")},
	}}
	data, err := p.Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err == nil {
		t.Fatal("expected runner error to propagate")
	}
	if data != nil {
		t.Errorf("expected nil data on error, got %#v", data)
	}
}

func TestZFSPlugin_ReadPartialSections(t *testing.T) {
	p := newZFSPlugin(t)

	cases := []struct {
		name string
		out  string
		want map[string]string
	}{
		{
			name: "only findmnt",
			out:  "  {\"filesystems\": []}  \n",
			want: map[string]string{"findmnt": "{\"filesystems\": []}", "zfsList": "", "zpoolStatus": "", "zpoolList": ""},
		},
		{
			name: "missing zpool section",
			out:  "===ZFS===\n  tank/data 10G 5G 5G /tank/data  \n",
			want: map[string]string{"zfsList": "tank/data 10G 5G 5G /tank/data", "zpoolStatus": "", "zpoolList": ""},
		},
		{
			name: "missing zpool list section",
			out:  "===ZFS===\ntank/data\n===ZPOOL===\n  pool: tank state: ONLINE  \n",
			want: map[string]string{"zfsList": "tank/data", "zpoolStatus": "pool: tank state: ONLINE", "zpoolList": ""},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &probeRunner{rules: []probeRule{{match: "findmnt", out: tc.out}}}
			data, err := p.Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
			if err != nil {
				t.Fatalf("read failed: %v", err)
			}
			m := data.(map[string]any)
			for key, want := range tc.want {
				if m[key] != want {
					t.Errorf("%s = %q, want %q", key, m[key], want)
				}
			}
		})
	}
}
