package sshca

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func seedState(t *testing.T, dir string, st caState) {
	t.Helper()
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		t.Fatalf("marshal seeded state: %v", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("create %s: %v", dir, err)
	}
	if err := os.WriteFile(filepath.Join(dir, stateFile), data, 0o600); err != nil {
		t.Fatalf("write seeded state: %v", err)
	}
}

func TestStateStrictDecode(t *testing.T) {
	for name, body := range map[string]string{
		"empty":         "",
		"malformed":     "not json",
		"unknown field": `{"issued":[{"serial":"1","bogus":true}],"revoked":{}}`,
		"bad type":      `{"issued":"nope","revoked":{}}`,
		"trailing data": `{"issued":[],"revoked":{}} {}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, dir := newCA(t, fixedOptions())
			if err := os.WriteFile(filepath.Join(dir, stateFile), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(dir, fixedOptions()); err == nil {
				t.Fatal("corrupt state was accepted")
			}
		})
	}

	// A state without the revoked map is fresh, not corrupt.
	_, dir := newCA(t, fixedOptions())
	if err := os.WriteFile(filepath.Join(dir, stateFile), []byte(`{"issued":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ca, err := Open(dir, fixedOptions())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if got := ca.Status().RevokedCount; got != 0 {
		t.Fatalf("revoked count = %d, want 0", got)
	}

	// An unreadable state path is an error, not a fresh state.
	_, dir = newCA(t, fixedOptions())
	statePath := filepath.Join(dir, stateFile)
	if err := os.Mkdir(statePath, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, fixedOptions()); err == nil {
		t.Fatal("a directory at the state path was accepted")
	}
}

func TestStateListSorted(t *testing.T) {
	clock := newClock()
	ca, _ := newCA(t, Options{Now: clock.Now})
	for _, ttl := range []time.Duration{3 * time.Hour, time.Hour, 2 * time.Hour} {
		issueHost(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"h"}, TTL: ttl})
	}
	list := ca.List()
	if len(list) != 3 {
		t.Fatalf("list length = %d, want 3", len(list))
	}
	for i := 1; i < len(list); i++ {
		if list[i].NotAfter.Before(list[i-1].NotAfter) {
			t.Fatalf("list is not sorted by expiry: %s before %s", list[i-1].NotAfter, list[i].NotAfter)
		}
	}
	if !list[0].NotAfter.Equal(clock.Now().Add(time.Hour)) || !list[2].NotAfter.Equal(clock.Now().Add(3*time.Hour)) {
		t.Fatalf("unexpected order: %+v", list)
	}
}

func TestStateRevoke(t *testing.T) {
	ca, dir := newCA(t, fixedOptions())
	got := issueHost(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"h"}})
	ctx := context.Background()
	if err := ca.Revoke(ctx, got.Serial, "  rotated  "); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	list := ca.List()
	if len(list) != 1 || !list[0].Revoked || list[0].RevokedReason != "rotated" {
		t.Fatalf("list after revoke = %+v, want a revoked record with the trimmed reason", list)
	}
	if got := ca.Status().RevokedCount; got != 1 {
		t.Fatalf("revoked count = %d, want 1", got)
	}
	info, err := os.Stat(filepath.Join(dir, stateFile))
	if err != nil {
		t.Fatalf("stat state: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("state mode = %04o, want 0600", perm)
	}

	// Revoking again is a no-op and keeps the first reason.
	if err := ca.Revoke(ctx, got.Serial, "again"); err != nil {
		t.Fatalf("second Revoke: %v", err)
	}
	if reason := ca.List()[0].RevokedReason; reason != "rotated" {
		t.Fatalf("reason = %q, want the first reason", reason)
	}
	if err := ca.Revoke(ctx, "18446744073709551615", "x"); !errors.Is(err, ErrUnknownSerial) {
		t.Fatalf("unknown serial: err = %v, want ErrUnknownSerial", err)
	}
	if err := ca.Revoke(ctx, "  ", "x"); err == nil {
		t.Fatal("blank serial was accepted")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := ca.Revoke(canceled, got.Serial, "x"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled context: err = %v, want context.Canceled", err)
	}

	// Revocations survive a restart.
	reopened, err := Open(dir, fixedOptions())
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	again := reopened.List()
	if len(again) != 1 || !again[0].Revoked || again[0].RevokedReason != "rotated" {
		t.Fatalf("reopened list = %+v, want the revocation to persist", again)
	}
}

func TestStateRevokeEmptyReason(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	got := issueHost(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"h"}})
	if err := ca.Revoke(context.Background(), got.Serial, "   "); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	list := ca.List()
	if !list[0].Revoked || list[0].RevokedReason != "" {
		t.Fatalf("list = %+v, want a revoked record with an empty reason", list)
	}
}

func TestStatePruneExpired(t *testing.T) {
	clock := newClock()
	ca, dir := newCA(t, Options{Now: clock.Now})
	issueHost(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"first"}, TTL: time.Hour})
	clock.Advance(2 * time.Hour)
	second := issueHost(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"second"}})
	list := ca.List()
	if len(list) != 1 || list[0].Serial != second.Serial {
		t.Fatalf("expired record was not pruned before save: %+v", list)
	}

	// A revocation expires with its certificate too.
	if err := ca.Revoke(context.Background(), second.Serial, "gone"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	clock.Advance(31 * 24 * time.Hour)
	reopened, err := Open(dir, Options{Now: clock.Now})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if st := reopened.Status(); st.IssuedCount != 0 || st.RevokedCount != 0 {
		t.Fatalf("status after expiry = %+v, want empty", st)
	}
}

func TestStatePruneExpiredOnLoad(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sshca")
	seedState(t, dir, caState{
		Issued: []CertificateInfo{
			{Serial: "1", Principals: []string{"old"}, NotAfter: testNow.Add(-time.Hour), IssuedAt: testNow.Add(-2 * time.Hour)},
			{Serial: "2", Principals: []string{"live"}, NotAfter: testNow.Add(time.Hour), IssuedAt: testNow},
		},
		Revoked: map[string]revokedRecord{
			"1": {Reason: "old", RevokedAt: testNow.Add(-time.Hour), NotAfter: testNow.Add(-time.Hour)},
		},
	})
	ca, err := Open(dir, fixedOptions())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	st := ca.Status()
	if st.IssuedCount != 1 || st.RevokedCount != 0 {
		t.Fatalf("status = %+v, want only the live record", st)
	}
	if list := ca.List(); len(list) != 1 || list[0].Serial != "2" {
		t.Fatalf("list = %+v, want only serial 2", list)
	}
}

func TestStateCapRefusal(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sshca")
	seeded := caState{Revoked: map[string]revokedRecord{}}
	for i := 0; i < maxStored; i++ {
		seeded.Issued = append(seeded.Issued, CertificateInfo{
			Serial:               strconv.Itoa(i + 1),
			Principals:           []string{"host"},
			KeyID:                "k",
			PublicKeyFingerprint: "SHA256:x",
			NotAfter:             testNow.Add(time.Hour),
			IssuedAt:             testNow,
		})
	}
	seedState(t, dir, seeded)
	ca, err := Open(dir, fixedOptions())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	_, err = ca.IssueHost(context.Background(), Request{PublicKey: hostKey(t), Principals: []string{"new"}})
	if err == nil || !strings.Contains(err.Error(), "full") {
		t.Fatalf("issue at the cap: err = %v, want a store-full error", err)
	}
	_, err = ca.IssueUser(context.Background(), Request{PublicKey: hostKey(t), Principals: []string{"alice"}})
	if err == nil || !strings.Contains(err.Error(), "full") {
		t.Fatalf("user issue at the cap: err = %v, want a store-full error", err)
	}
	if got := len(ca.List()); got != maxStored {
		t.Fatalf("live records after refusal = %d, want %d", got, maxStored)
	}
	// The refusal must not have dropped or written over a live record.
	reopened, err := Open(dir, fixedOptions())
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if got := len(reopened.List()); got != maxStored {
		t.Fatalf("live records after reopen = %d, want %d", got, maxStored)
	}
}

func TestStateUserCertPersists(t *testing.T) {
	ca, dir := newCA(t, fixedOptions())
	user := issueUser(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"alice"}})
	host := issueHost(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"web.home"}})
	reopened, err := Open(dir, fixedOptions())
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	types := map[string]string{}
	for _, info := range reopened.List() {
		types[info.Serial] = info.CertType
	}
	if types[user.Serial] != "user" || types[host.Serial] != "" {
		t.Fatalf("types after reload = %v, want user %q marked and host %q empty", types, user.Serial, host.Serial)
	}

	// A legacy state file has no certType field: it loads and reads as a host.
	legacyDir := filepath.Join(t.TempDir(), "sshca")
	seedState(t, legacyDir, caState{
		Issued:  []CertificateInfo{{Serial: "7", Principals: []string{"old.home"}, NotAfter: testNow.Add(time.Hour), IssuedAt: testNow}},
		Revoked: map[string]revokedRecord{},
	})
	legacy, err := Open(legacyDir, fixedOptions())
	if err != nil {
		t.Fatalf("Open legacy state: %v", err)
	}
	if list := legacy.List(); len(list) != 1 || list[0].CertType != "" {
		t.Fatalf("legacy list = %+v, want one host record with an empty marker", list)
	}
}

func TestStatePruneExpiredUser(t *testing.T) {
	clock := newClock()
	ca, dir := newCA(t, Options{Now: clock.Now})
	issueUser(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"alice"}, TTL: time.Hour})
	clock.Advance(2 * time.Hour)
	reopened, err := Open(dir, Options{Now: clock.Now})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if st := reopened.Status(); st.IssuedCount != 0 {
		t.Fatalf("status after expiry = %+v, want the user record pruned", st)
	}
}
