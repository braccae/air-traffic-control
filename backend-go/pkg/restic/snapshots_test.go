package restic

import (
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/ssh"
)

func TestListSnapshots_ProjectionWithSummarySize(t *testing.T) {
	runner := &mockSSHRunner{
		output: `[
			{"time":"2025-05-14T10:04:12Z","id":"f7a91b2e00112233","short_id":"f7a91b2e","hostname":"the-freezer.homelab","paths":["/etc","/tank0/appdata"],"tags":["gold","daily"],"summary":{"total_bytes_processed":3221225472}},
			{"time":"2025-05-15T11:05:13Z","id":"a492f1b0deadbeef","short_id":"a492f1b0","hostname":"the-freezer.homelab","paths":["/var/lib"],"tags":[],"summary":{"total_bytes_processed":0}},
			{"time":"2025-05-16T12:06:14Z","id":"c0ffee0011223344","short_id":"c0ffee00","hostname":"other.homelab","paths":["/home"],"tags":["weekly"]}
		]`,
	}
	mgr := NewManager(runner, ssh.Config{Host: "192.168.1.150", Port: 22, User: "root"}, "/tank0/restic")

	snaps, err := mgr.ListSnapshots("secret")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(snaps) != 3 {
		t.Fatalf("got %d snapshots, want 3: %+v", len(snaps), snaps)
	}

	first := snaps[0]
	if first.ID != "f7a91b2e00112233" || first.ShortID != "f7a91b2e" || first.Hostname != "the-freezer.homelab" {
		t.Errorf("unexpected identity fields: %+v", first)
	}
	if !first.Time.Equal(time.Date(2025, 5, 14, 10, 4, 12, 0, time.UTC)) {
		t.Errorf("time = %v, want 2025-05-14T10:04:12Z", first.Time)
	}
	if len(first.Paths) != 2 || first.Paths[0] != "/etc" || first.Paths[1] != "/tank0/appdata" {
		t.Errorf("paths = %v", first.Paths)
	}
	if len(first.Tags) != 2 || first.Tags[0] != "gold" || first.Tags[1] != "daily" {
		t.Errorf("tags = %v", first.Tags)
	}
	if first.Size != "3.0 GiB" {
		t.Errorf("size = %q, want 3.0 GiB", first.Size)
	}
	if first.Deduplication != "verified" {
		t.Errorf("deduplication = %q, want verified", first.Deduplication)
	}

	if snaps[1].Size != "" {
		t.Errorf("zero-byte summary size = %q, want empty", snaps[1].Size)
	}
	if snaps[2].Size != "" {
		t.Errorf("absent summary size = %q, want empty", snaps[2].Size)
	}
}

func TestListSnapshots_EmptyAndNullPayloads(t *testing.T) {
	mgr := NewManager(&mockSSHRunner{output: `[]`}, ssh.Config{}, "/tank0/restic")
	snaps, err := mgr.ListSnapshots("secret")
	if err != nil {
		t.Fatalf("empty array: unexpected error: %v", err)
	}
	if len(snaps) != 0 {
		t.Errorf("empty array: got %d snapshots, want 0", len(snaps))
	}

	mgr = NewManager(&mockSSHRunner{output: `null`}, ssh.Config{}, "/tank0/restic")
	snaps, err = mgr.ListSnapshots("secret")
	if err != nil {
		t.Fatalf("null: unexpected error: %v", err)
	}
	if len(snaps) != 0 {
		t.Errorf("null: got %d snapshots, want 0", len(snaps))
	}
}

func TestListSnapshots_MalformedJSONReturnsParseError(t *testing.T) {
	cases := map[string]string{
		"truncated":   `[{"id":"abc"`,
		"empty":       ``,
		"object":      `{"message_type":"summary"}`,
		"bad time":    `[{"time":"not-a-time"}]`,
		"bad summary": `[{"summary":{"total_bytes_processed":"lots"}}]`,
	}
	for name, output := range cases {
		t.Run(name, func(t *testing.T) {
			mgr := NewManager(&mockSSHRunner{output: output}, ssh.Config{}, "/tank0/restic")
			snaps, err := mgr.ListSnapshots("secret")
			if err == nil {
				t.Fatalf("expected a parse error for %q, got snapshots %+v", output, snaps)
			}
			if snaps != nil {
				t.Errorf("snapshots = %+v, want nil on parse error", snaps)
			}
			if want := "failed to parse restic json"; !strings.Contains(err.Error(), want) {
				t.Errorf("error = %q, want it to contain %q", err, want)
			}
		})
	}
}
