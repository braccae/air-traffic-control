package proxmox

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestResolveNodeNameViaSSHNilRunner(t *testing.T) {
	if _, err := resolveNodeNameViaSSH(context.Background(), nil, nil); err == nil {
		t.Error("expected an error without a runner")
	}
}

func TestResolveNodeNameViaSSH(t *testing.T) {
	cases := []struct {
		name    string
		fn      func(cmd string) (string, error)
		nodes   []NodeInfo
		want    string
		wantErr string
	}{
		{
			name: "hostname wins when no cluster list is known",
			fn: func(cmd string) (string, error) {
				if strings.Contains(cmd, "hostname -s") {
					return "PONG\n", nil
				}
				return "", fmt.Errorf("should not fall through")
			},
			want: "pong",
		},
		{
			name: "hostname not in cluster falls through to pvesh",
			fn: func(cmd string) (string, error) {
				if strings.Contains(cmd, "hostname -s") {
					return "banana", nil
				}
				return `[{"type":"node","name":"pong","local":1}]`, nil
			},
			nodes: []NodeInfo{{Node: "pong"}},
			want:  "pong",
		},
		{
			name: "hostname with whitespace is unusable",
			fn: func(cmd string) (string, error) {
				if strings.Contains(cmd, "hostname -s") {
					return "two words", nil
				}
				return "not json", nil
			},
			wantErr: "ssh identity probe failed",
		},
		{
			name: "all probes fail",
			fn: func(cmd string) (string, error) {
				return "", fmt.Errorf("denied")
			},
			wantErr: "denied",
		},
		{
			name: "pvesh has no local member",
			fn: func(cmd string) (string, error) {
				if strings.Contains(cmd, "hostname -s") {
					return "", fmt.Errorf("no hostname")
				}
				return `[{"type":"node","name":"pong"}]`, nil
			},
			wantErr: "no local node",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &stubRunner{fn: tc.fn}
			got, err := resolveNodeNameViaSSH(context.Background(), r, tc.nodes)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestResolveNodeNameMultiMemberWithoutIdentity(t *testing.T) {
	_, err := resolveNodeName(context.Background(), nil, nil, Config{Host: "10.0.0.9"},
		[]NodeInfo{{Node: "pong"}, {Node: "noodle"}})
	if err == nil || !strings.Contains(err.Error(), "lists 2 members") {
		t.Errorf("expected a multi-member explanation, got %v", err)
	}
	if !strings.Contains(err.Error(), "noodle, pong") {
		t.Errorf("expected sorted member names, got %v", err)
	}
}

func TestNodeListEmpty(t *testing.T) {
	if got := nodeList(nil); got != "none" {
		t.Errorf("nodeList(nil) = %q, want none", got)
	}
	if got := nodeList([]NodeInfo{{Node: "  "}, {Node: "b"}, {Node: "a"}}); got != "a, b" {
		t.Errorf("nodeList = %q, want a, b", got)
	}
}

func TestDescribeStatusEntriesEmpty(t *testing.T) {
	if got := describeStatusEntries([]ClusterStatusEntry{{Type: "cluster", Name: "leo-banjo"}}); got != "none" {
		t.Errorf("expected none for cluster-only entries, got %q", got)
	}
	got := describeStatusEntries([]ClusterStatusEntry{
		{Type: "node", Name: "pong", IP: "10.0.0.1", Local: 1},
		{Type: "node", Name: "noodle"},
	})
	if !strings.Contains(got, "pong (10.0.0.1) [local]") || !strings.Contains(got, "noodle") {
		t.Errorf("unexpected description %q", got)
	}
}

func TestHostOnlyWithPath(t *testing.T) {
	if got := hostOnly("https://pong.example:8006/api2/json"); got != "pong.example" {
		t.Errorf("hostOnly with path = %q", got)
	}
}

func TestNodeNameByIPAmbiguous(t *testing.T) {
	_, err := nodeNameByIP([]ClusterStatusEntry{
		{Type: "node", Name: "a", IP: "10.0.0.1"},
		{Type: "node", Name: "b", IP: "10.0.0.1"},
	}, "10.0.0.1")
	if err == nil || !strings.Contains(err.Error(), "matches multiple") {
		t.Errorf("expected an ambiguity error, got %v", err)
	}
}
