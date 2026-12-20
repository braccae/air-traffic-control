package nodeapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

// Residual coverage for the arms the post-#388 profile still reports at zero.
//
// Covered here:
//   - api.go:604-605, 610-611 - the specs fallback copies motherboard/bios
//     when the create body omits "specs" but supplies those fields.
//   - commands.go:461-462, 467-468 - an invalid source/interface normalizes to
//     "" and falls back to "any" in the firewalld builder.
//   - list.go:539-541 - a stored record whose NodeJSON is JSON null fails
//     ParseObject, then succeeds through the record-derived fallback.
//
// Still at zero, with the guarding condition and why no input reaches it:
//   - object.go:47-48 - guard `!ok` after kTok.(string). Go's JSON decoder
//     rejects a non-string member name itself (`{1:2}` returns "object member
//     name must be a string"), so a nil-error key token is always a string.
//   - object.go:61-62 - guard on the closing token. A mismatched delimiter
//     makes the preceding dec.Token() fail (`{"a":1]` returns "invalid
//     character ']' after object key:value pair"), so no successful token can
//     be anything but '}'.
//   - object.go:174-175 - json.Marshal of a string key. Strings always
//     marshal: invalid UTF-8 is replaced with U+FFFD, not rejected.
//   - list.go:362, 366 - json.Marshal/ParseObject over the fixed
//     BaselineNode struct. Every field is a builtin type, so the marshal
//     cannot fail and its output is always a valid JSON object.
//   - list.go:379 - the same marshal-over-fixed-struct arm for NodeRecord.
//   - list.go:543-544 - NewObject fallback: it needs obj == nil after the
//     fallback above, but NodeRecord.NodeJSON is tagged `json:"-"`, so
//     json.Marshal(rec) cannot fail and ParseObject of its output cannot fail.
//   - list.go:629 - the same obj == nil guard in HandleList.
//   - list.go:728 - the same obj == nil guard in refreshFromTailscale.
//   - api.go:642-644, 794-796 - nodeRecordFromObject error in create/update.
//     It fails only when Object.MarshalJSON fails, and that only fails when a
//     key cannot be marshalled; every key is a string (see object.go:174-175).
//   - api.go:1080-1085 - the same nodeRecordFromObject error in probe-host.
//   - api.go:1115-1116 - the error return inside nodeRecordFromObject itself,
//     guarded by the same impossible MarshalJSON failure.
//   - commands.go:770-771 - the second SanitizePath(config.Path) call.
//     GenerateNfsExportLine (commands.go:662) already ran SanitizePath on the
//     identical value and returned its error first.
//   - commands.go:804-805 - the second SanitizeShareName(config.Name) call.
//     GenerateSmbShareBlock (commands.go:695) already ran it on the identical
//     value and returned its error first.
//   - detect_localhost.go:105-106 - nodeJSON.MarshalJSON error. The object is
//     built locally with SetString/SetJSON, so every value is already valid
//     JSON and every key is a string.
//   - sshtest.go:126-127 - the empty-transport-error fallback.
//     NewSSHTestHandler takes a concrete *ssh.ClientPool, and every error
//     RunCommand can return (dial, auth, session, context) has a non-empty
//     message.
//   - types.go:392-393 - `key == ""` inside addNodeToBucket. Every caller in
//     GroupNodes normalizes first ("Ungrouped", "default", "linux",
//     "offline", "untagged" or a trimmed non-empty tag), so no call passes an
//     empty key.

// TestHandleCreateSpecsFallbackCopiesMotherboardAndBios covers api.go:604-605
// and api.go:610-611.
func TestHandleCreateSpecsFallbackCopiesMotherboardAndBios(t *testing.T) {
	server, store, _, _ := setupTestServer(t, nil)
	payload := `{"id":"node-spec-fields","name":"Spec Fields","motherboard":"ASUS ProArt","bios":"UEFI 2.10"}`
	resp, err := http.Post(server.URL+"/api/nodes", "application/json", strings.NewReader(payload))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}

	rec, found, err := store.GetHostByID("node-spec-fields")
	if err != nil || !found {
		t.Fatalf("node-spec-fields missing: found=%v err=%v", found, err)
	}
	obj, err := ParseObject(rec.NodeJSON)
	if err != nil {
		t.Fatalf("ParseObject: %v", err)
	}
	specsRaw, _ := obj.Get("specs")
	specs, err := ParseObject(specsRaw)
	if err != nil {
		t.Fatalf("ParseObject(specs): %v", err)
	}
	if got, _ := specs.GetString("motherboard"); got != "ASUS ProArt" {
		t.Errorf("specs.motherboard = %q, want ASUS ProArt", got)
	}
	if got, _ := specs.GetString("bios"); got != "UEFI 2.10" {
		t.Errorf("specs.bios = %q, want UEFI 2.10", got)
	}
}

// TestBuildFirewallAddCommandNormalizesInvalidDefaults covers commands.go:461-462
// and commands.go:467-468: validation failures leave Normalized empty, which the
// builder renders as "any".
func TestBuildFirewallAddCommandNormalizesInvalidDefaults(t *testing.T) {
	cmd, err := BuildFirewallAddCommand(FirewallRuleInput{
		Plugin:      "firewalld",
		Zone:        "public",
		Port:        "8080",
		Source:      "not-an-ip",
		InInterface: "bad interface!",
	})
	if err != nil {
		t.Fatalf("BuildFirewallAddCommand: %v", err)
	}
	if !strings.Contains(cmd, "--add-port=8080/tcp") {
		t.Errorf("command = %q, want the plain port rule", cmd)
	}
	if strings.Contains(cmd, "source address=") {
		t.Errorf("command = %q, an invalid source must fall back to any", cmd)
	}
	if strings.Contains(cmd, "--add-interface=") {
		t.Errorf("command = %q, an invalid interface must fall back to any", cmd)
	}
}

// TestSeedAndSyncBaselineReadsRecordFallback covers list.go:539-541: JSON null
// is unparseable as an object but re-marshals from the record.
func TestSeedAndSyncBaselineReadsRecordFallback(t *testing.T) {
	store := openRefreshStore(t)
	// A real row keeps SeedHostsIfEmpty from seeding the baseline.
	if err := store.UpsertHost(hostcache.NodeRecord{ID: "node-seed", NodeJSON: json.RawMessage(`{"id":"node-seed"}`)}); err != nil {
		t.Fatalf("UpsertHost seed: %v", err)
	}

	api := &API{store: &fixedHostsStore{Store: store, hosts: []hostcache.NodeRecord{{
		ID:       "node-null-json",
		Name:     "Null JSON",
		Port:     22,
		NodeJSON: json.RawMessage("null"),
	}}}}
	if err := api.SeedAndSyncBaseline(); err != nil {
		t.Fatalf("SeedAndSyncBaseline: %v", err)
	}

	rec, found, err := store.GetHostByID("node-null-json")
	if err != nil || !found {
		t.Fatalf("node-null-json missing: found=%v err=%v", found, err)
	}
	obj, err := ParseObject(rec.NodeJSON)
	if err != nil {
		t.Fatalf("ParseObject(normalized record): %v", err)
	}
	if got, _ := obj.GetString("shortName"); got != "Null" {
		t.Errorf("shortName = %q, want Null", got)
	}
}
