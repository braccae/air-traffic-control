package upsapi

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

// cancelAfterFirstCheck reports nil on its first Err() call (Snapshot's entry
// check) and context.Canceled afterwards (the per-host check).
type cancelAfterFirstCheck struct {
	context.Context
	calls int
}

func (c *cancelAfterFirstCheck) Err() error {
	c.calls++
	if c.calls == 1 {
		return nil
	}
	return context.Canceled
}

func TestSnapshotContextErrorInsideHostLoop(t *testing.T) {
	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)

	ctx := &cancelAfterFirstCheck{Context: context.Background()}
	result, err := api.Snapshot(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Snapshot error = %v, want context.Canceled", err)
	}
	if result.Hosts != nil || result.Warnings != nil {
		t.Fatalf("Snapshot result = %+v, want zero Result on error", result)
	}
	if ctx.calls != 2 {
		t.Fatalf("ctx.Err() calls = %d, want 2", ctx.calls)
	}
}

func TestSnapshotSectionReadError(t *testing.T) {
	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	if _, err := store.SQLDB().Exec(`DROP TABLE host_section_cache`); err != nil {
		t.Fatalf("drop host_section_cache: %v", err)
	}

	if _, err := api.Snapshot(context.Background()); err == nil {
		t.Fatal("expected an error when the ups section cannot be read")
	} else if !strings.Contains(err.Error(), "read ups section for node-a") {
		t.Fatalf("error = %v, want it to name the host", err)
	}
}

func TestOverviewHostIDSortTiebreak(t *testing.T) {
	api, store := newTestAPI(t)

	// Same resolved hostname, different ids. UpsertHosts assigns sort_order by
	// position, so the store returns node-z before node-a and only the host-id
	// tiebreak can put them back in id order.
	err := store.UpsertHosts([]hostcache.NodeRecord{
		{NodeJSON: json.RawMessage(`{"id":"node-z","name":"same","shortName":"same"}`)},
		{NodeJSON: json.RawMessage(`{"id":"node-a","name":"same","shortName":"same"}`)},
	})
	if err != nil {
		t.Fatalf("seed tied hosts: %v", err)
	}
	seedUPSSection(t, store, "node-z", `{"devices":[{"name":"ups-z"}]}`)
	seedUPSSection(t, store, "node-a", `{"devices":[{"name":"ups-a"}]}`)

	_, body := getUPS(t, api)
	if len(body.Hosts) != 2 {
		t.Fatalf("hosts = %+v, want 2", body.Hosts)
	}
	if body.Hosts[0].HostID != "node-a" || body.Hosts[1].HostID != "node-z" {
		t.Fatalf("host order = %q, %q, want node-a then node-z",
			body.Hosts[0].HostID, body.Hosts[1].HostID)
	}
	for _, host := range body.Hosts {
		if host.Hostname != "same" {
			t.Fatalf("hostname = %q, want same", host.Hostname)
		}
	}
}

func TestOverviewEmptyUPSSection(t *testing.T) {
	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	// The store normalises an empty blob to "[]", so write the empty row directly
	// to exercise the empty-section decoder branch.
	if _, err := store.SQLDB().Exec(
		`INSERT INTO host_section_cache (host_id, section, data_json, updated_at) VALUES (?, 'ups', '', 0)`,
		"node-a",
	); err != nil {
		t.Fatalf("insert empty ups section: %v", err)
	}

	_, body := getUPS(t, api)
	if len(body.Hosts) != 1 {
		t.Fatalf("hosts = %+v, want 1", body.Hosts)
	}
	host := body.Hosts[0]
	if len(host.Devices) != 0 {
		t.Fatalf("devices = %+v, want none", host.Devices)
	}
	if len(host.Warnings) != 1 || host.Warnings[0] != "ups section is empty" {
		t.Fatalf("warnings = %+v, want the empty-section warning", host.Warnings)
	}
	if len(body.Warnings) != 1 || body.Warnings[0] != "alpha: ups section is empty" {
		t.Fatalf("summary warnings = %+v", body.Warnings)
	}
}

func TestOverviewDecodeObjectWarnings(t *testing.T) {
	api, store := newTestAPI(t)

	cases := []struct {
		hostID   string
		section  string
		expected string
	}{
		{"node-a", `{}`, "ups section has no devices list"},
		{"node-b", `{"devices": 5}`, "ups devices field is not a list"},
		{"node-c", `{"devices": [], "source": 5}`, "ups source is not a string"},
		{"node-d", `{"devices": [], "warnings": 5}`, "ups warnings field is not a list of strings"},
	}
	for _, tc := range cases {
		seedHost(t, store, `{"id":"`+tc.hostID+`","name":"`+tc.hostID+`"}`)
		seedUPSSection(t, store, tc.hostID, tc.section)
	}

	_, body := getUPS(t, api)
	if len(body.Hosts) != len(cases) {
		t.Fatalf("hosts = %+v, want %d", body.Hosts, len(cases))
	}
	for i, tc := range cases {
		host := body.Hosts[i]
		if host.HostID != tc.hostID {
			t.Fatalf("hosts[%d] = %q, want %q", i, host.HostID, tc.hostID)
		}
		if len(host.Devices) != 0 {
			t.Fatalf("%s devices = %+v, want none", tc.hostID, host.Devices)
		}
		if len(host.Warnings) != 1 || !strings.Contains(host.Warnings[0], tc.expected) {
			t.Fatalf("%s warnings = %+v, want %q", tc.hostID, host.Warnings, tc.expected)
		}
	}
}

func TestOverviewBadDeviceEntries(t *testing.T) {
	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	// entry 0: status is neither a string nor a list -> statusWords error.
	// entry 1: name has the wrong JSON type -> whole device fails to decode.
	// entry 2: a quoted load that trims to empty -> 0 without a warning.
	seedUPSSection(t, store, "node-a",
		`{"devices":[{"status": 5},{"name": 5},{"name":"u","load":"  "}]}`)

	_, body := getUPS(t, api)
	if len(body.Hosts) != 1 {
		t.Fatalf("hosts = %+v, want 1", body.Hosts)
	}
	host := body.Hosts[0]
	if len(host.Devices) != 1 || host.Devices[0].Name != "u" || host.Devices[0].Load != 0 {
		t.Fatalf("devices = %+v, want only u with load 0", host.Devices)
	}
	if len(host.Warnings) != 2 {
		t.Fatalf("warnings = %+v, want one per bad entry", host.Warnings)
	}
	joined := strings.Join(host.Warnings, " ")
	if !strings.Contains(joined, "device 0: status must be a string or a list of strings") {
		t.Fatalf("warnings = %+v, want the status type error", host.Warnings)
	}
	if !strings.Contains(joined, "device 1:") {
		t.Fatalf("warnings = %+v, want the name type error", host.Warnings)
	}
	if strings.Contains(joined, "device 2:") {
		t.Fatalf("warnings = %+v, want no warning for the blank quoted load", host.Warnings)
	}
}

// TestParseNumberHostileQuotedStrings proves the malformed-quoted warning is
// unreachable: every value starting with a quote is a valid JSON string, so
// json.Unmarshal into string succeeds (invalid UTF-8 becomes U+FFFD and lone
// surrogates are replaced) and the value falls through to the numeric parse.
func TestParseNumberHostileQuotedStrings(t *testing.T) {
	cases := []struct {
		name     string
		raw      string
		want     float64
		wantWarn bool
	}{
		{"lone high surrogate", `"\ud800"`, 0, true},
		{"lone low surrogate", `"\udc00"`, 0, true},
		{"nul escape", `"a\u0000b"`, 0, true},
		{"invalid utf8 byte", "\"\xff\"", 0, true},
		{"nan", `"NaN"`, 0, true},
		{"inf", `"Inf"`, 0, true},
		{"overflow", `"1e999"`, 0, true},
		{"blank", `"  "`, 0, false},
		{"whitespace escapes", `"\t\n "`, 0, false},
		{"padded number", `" 12.5 "`, 12.5, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var warnings []string
			got := parseNumber("u", "load", json.RawMessage(tc.raw), &warnings)
			if got != tc.want {
				t.Fatalf("parseNumber(%s) = %v, want %v", tc.raw, got, tc.want)
			}
			if tc.wantWarn != (len(warnings) > 0) {
				t.Fatalf("parseNumber(%s) warnings = %+v, wantWarn = %v", tc.raw, warnings, tc.wantWarn)
			}
			for _, warning := range warnings {
				if strings.Contains(warning, "malformed") {
					t.Fatalf("parseNumber(%s) produced the unreachable malformed warning: %s", tc.raw, warning)
				}
			}
		})
	}
}

func TestSnapshotEmptyHostIdentity(t *testing.T) {
	api, store := newTestAPI(t)
	// A corrupt cache row with an empty id/name/short_name: firstNonEmpty falls
	// through every argument and returns "".
	if err := store.UpsertHost(hostcache.NodeRecord{
		NodeJSON: json.RawMessage(`{"id":"","name":"","shortName":""}`),
	}); err != nil {
		t.Fatalf("seed host with empty identity: %v", err)
	}
	seedUPSSection(t, store, "", `{"devices":[{"name":"ups-1"}]}`)

	result, err := api.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(result.Hosts) != 1 {
		t.Fatalf("hosts = %+v, want 1", result.Hosts)
	}
	if result.Hosts[0].HostID != "" || result.Hosts[0].Hostname != "" {
		t.Fatalf("host = %+v, want empty id and hostname", result.Hosts[0])
	}
}
