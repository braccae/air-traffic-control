package zfs_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/storage/zfs"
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

// recordingRunner captures the command it was asked to run.
type recordingRunner struct {
	cmd string
	out string
	err error
}

func (r *recordingRunner) RunCommand(_ context.Context, cmd string) (string, error) {
	r.cmd = cmd
	return r.out, r.err
}

func TestZFSPlugin_ReadSnapshotProbeCommand(t *testing.T) {
	p := newZFSPlugin(t)

	runner := &recordingRunner{}
	if _, err := p.Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"}); err != nil {
		t.Fatalf("read failed: %v", err)
	}
	if !strings.Contains(runner.cmd, "===SNAPSHOTS===") {
		t.Errorf("probe command missing snapshots marker: %q", runner.cmd)
	}
	if !strings.Contains(runner.cmd, "zfs list -H -p -t snapshot") {
		t.Errorf("probe command missing snapshot listing: %q", runner.cmd)
	}
}

func TestZFSPlugin_ReadSnapshotPayload(t *testing.T) {
	p := newZFSPlugin(t)

	now := time.Now().Unix()
	out := "{\"filesystems\": []}\n===ZFS===\ntank/data\n===ZPOOL===\npool: tank state: ONLINE\n===ZPOOL_LIST===\ntank\t100G\n===SNAPSHOTS===\n" +
		fmt.Sprintf("tank/data@auto-new\t100\t200\t%d\n", now-3600) +
		fmt.Sprintf("tank/data@manual-old\t50\t60\t%d\n", now-10*24*3600)

	runner := &probeRunner{rules: []probeRule{{match: "findmnt", out: out}}}
	data, err := p.Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("read failed: %v", err)
	}
	m := data.(map[string]any)

	for _, key := range []string{"findmnt", "zfsList", "zpoolStatus", "zpoolList"} {
		if s, _ := m[key].(string); s == "" {
			t.Errorf("%s is empty, want the raw section", key)
		}
	}
	if got, _ := m["zpoolList"].(string); got != "tank\t100G" {
		t.Errorf("zpoolList = %q, want %q (must not swallow later sections)", got, "tank\t100G")
	}

	snaps, ok := m["snapshots"].([]zfs.Snapshot)
	if !ok {
		t.Fatalf("snapshots has type %T, want []zfs.Snapshot", m["snapshots"])
	}
	if len(snaps) != 2 {
		t.Fatalf("got %d snapshots, want 2", len(snaps))
	}
	if snaps[0].Name != "auto-new" {
		t.Errorf("first snapshot = %q, want the newest auto-new", snaps[0].Name)
	}

	summary, ok := m["snapshotSummary"].(zfs.SnapshotSummary)
	if !ok {
		t.Fatalf("snapshotSummary has type %T, want zfs.SnapshotSummary", m["snapshotSummary"])
	}
	if summary.Total != 2 || summary.Datasets != 1 || summary.AutoCount != 1 || summary.ManualCount != 1 {
		t.Errorf("unexpected summary: %+v", summary)
	}
	if summary.Last24h != 1 || summary.Days30 != 1 {
		t.Errorf("unexpected age buckets: %+v", summary)
	}
	if summary.TotalUsedBytes != 150 {
		t.Errorf("TotalUsedBytes = %d, want 150", summary.TotalUsedBytes)
	}
	if summary.Malformed != 0 {
		t.Errorf("Malformed = %d, want 0", summary.Malformed)
	}
}

func TestZFSPlugin_ReadSnapshotSectionAbsent(t *testing.T) {
	cases := []struct {
		name string
		out  string
	}{
		{
			name: "missing marker",
			out:  "===ZFS===\ntank/data\n===ZPOOL===\npool: tank state: ONLINE\n===ZPOOL_LIST===\ntank\t100G",
		},
		{
			name: "no snapshots output",
			out:  "===ZFS===\ntank/data\n===ZPOOL===\npool: tank state: ONLINE\n===ZPOOL_LIST===\ntank\t100G\n===SNAPSHOTS===\nNO_SNAPSHOTS",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newZFSPlugin(t)
			runner := &probeRunner{rules: []probeRule{{match: "findmnt", out: tc.out}}}
			data, err := p.Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
			if err != nil {
				t.Fatalf("read failed: %v", err)
			}
			m := data.(map[string]any)
			snaps, ok := m["snapshots"].([]zfs.Snapshot)
			if !ok || len(snaps) != 0 {
				t.Errorf("snapshots = %#v, want an empty []zfs.Snapshot", m["snapshots"])
			}
			summary, ok := m["snapshotSummary"].(zfs.SnapshotSummary)
			if !ok {
				t.Fatalf("snapshotSummary has type %T, want zfs.SnapshotSummary", m["snapshotSummary"])
			}
			if summary.Total != 0 || summary.TopDatasets != nil {
				t.Errorf("expected zero summary, got %+v", summary)
			}
		})
	}
}

func TestZFSPlugin_ReadSnapshotRetention(t *testing.T) {
	p := newZFSPlugin(t)

	now := time.Now().Unix()
	var out strings.Builder
	out.WriteString("===ZFS===\ntank/data\n===ZPOOL===\n===ZPOOL_LIST===\n===SNAPSHOTS===\n")
	for i := 0; i < 260; i++ {
		fmt.Fprintf(&out, "tank/data@s%03d\t%d\t0\t%d\n", i, i+1, now-int64(i)*86400)
	}

	runner := &probeRunner{rules: []probeRule{{match: "findmnt", out: out.String()}}}
	data, err := p.Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("read failed: %v", err)
	}
	m := data.(map[string]any)

	snaps, ok := m["snapshots"].([]zfs.Snapshot)
	if !ok || len(snaps) != 200 {
		t.Fatalf("snapshots = %#v, want the 200 cap", m["snapshots"])
	}

	plan, ok := m["snapshotRetention"].(zfs.RetentionPlan)
	if !ok {
		t.Fatalf("snapshotRetention has type %T, want zfs.RetentionPlan", m["snapshotRetention"])
	}
	if plan.Total != 260 {
		t.Errorf("plan.Total = %d, want 260 (all parsed snapshots, not the capped list)", plan.Total)
	}
	if plan.Keep+plan.Prune != plan.Total {
		t.Errorf("keep+prune = %d, want total %d", plan.Keep+plan.Prune, plan.Total)
	}
	if plan.Prune <= 200 || len(plan.Candidates) != 200 {
		t.Errorf("prune = %d candidates = %d, want prune > 200 capped to 200", plan.Prune, len(plan.Candidates))
	}
	if plan.Policy != zfs.DefaultRetentionPolicy() {
		t.Errorf("plan.Policy = %+v, want the default policy", plan.Policy)
	}
	if plan.PlanHash == "" {
		t.Error("plan.PlanHash is empty")
	}
}

func TestZFSPlugin_ReadSnapshotMalformedRow(t *testing.T) {
	p := newZFSPlugin(t)

	out := "===ZFS===\n===ZPOOL===\n===ZPOOL_LIST===\n===SNAPSHOTS===\n" +
		"tank/data@good\t1\t2\t1700000000\n" +
		"broken-row\n" +
		"tank/data@bad\t1\t2\tnope\n"

	runner := &probeRunner{rules: []probeRule{{match: "findmnt", out: out}}}
	data, err := p.Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("read failed: %v", err)
	}
	m := data.(map[string]any)
	snaps := m["snapshots"].([]zfs.Snapshot)
	if len(snaps) != 1 || snaps[0].FullName != "tank/data@good" {
		t.Fatalf("snapshots = %+v, want only tank/data@good", snaps)
	}
	summary := m["snapshotSummary"].(zfs.SnapshotSummary)
	if summary.Total != 1 || summary.Malformed != 2 {
		t.Errorf("summary total/malformed = %d/%d, want 1/2", summary.Total, summary.Malformed)
	}
}
