package sshca

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// krlReader walks a KRL byte string with the SSH wire primitives.
type krlReader struct {
	t    *testing.T
	rest []byte
}

func (r *krlReader) take(n int) []byte {
	r.t.Helper()
	if len(r.rest) < n {
		r.t.Fatalf("KRL is truncated: need %d bytes, have %d", n, len(r.rest))
	}
	out := r.rest[:n]
	r.rest = r.rest[n:]
	return out
}

func (r *krlReader) uint32() uint32 { return binary.BigEndian.Uint32(r.take(4)) }
func (r *krlReader) uint64() uint64 { return binary.BigEndian.Uint64(r.take(8)) }
func (r *krlReader) str() []byte    { return r.take(int(r.uint32())) }

type krlSection struct {
	typ  byte
	data []byte
}

type parsedKRL struct {
	version   uint64
	generated uint64
	flags     uint64
	reserved  []byte
	comment   string
	sections  []krlSection
}

// parseKRL independently decodes the format instead of reusing the writer, so
// a wrong field order or width fails the test.
func parseKRL(t *testing.T, data []byte) parsedKRL {
	t.Helper()
	r := &krlReader{t: t, rest: data}
	if got := r.uint64(); got != krlMagic {
		t.Fatalf("magic = %#x, want %#x", got, krlMagic)
	}
	if got := r.uint32(); got != krlFormatVersion {
		t.Fatalf("format version = %d, want %d", got, krlFormatVersion)
	}
	got := parsedKRL{version: r.uint64(), generated: r.uint64(), flags: r.uint64()}
	got.reserved = r.str()
	got.comment = string(r.str())
	for len(r.rest) > 0 {
		typ := r.take(1)[0]
		got.sections = append(got.sections, krlSection{typ: typ, data: r.str()})
	}
	return got
}

// parseCertSection splits a KRL_SECTION_CERTIFICATES payload into its CA key
// and the serials of every serial-list subsection.
func parseCertSection(t *testing.T, data []byte) ([]byte, []uint64) {
	t.Helper()
	r := &krlReader{t: t, rest: data}
	caKey := r.str()
	if reserved := r.str(); len(reserved) != 0 {
		t.Fatalf("certificate section reserved = %q, want empty", reserved)
	}
	var serials []uint64
	for len(r.rest) > 0 {
		if typ := r.take(1)[0]; typ != krlSectionCertSerialList {
			t.Fatalf("certificate subsection type = %#x, want only the serial list %#x", typ, krlSectionCertSerialList)
		}
		list := r.str()
		if len(list)%8 != 0 {
			t.Fatalf("serial list length = %d, want a multiple of 8", len(list))
		}
		for len(list) > 0 {
			serials = append(serials, binary.BigEndian.Uint64(list[:8]))
			list = list[8:]
		}
	}
	return caKey, serials
}

func wantKRLHeader(version, generated uint64) []byte {
	var out []byte
	out = binary.BigEndian.AppendUint64(out, krlMagic)
	out = binary.BigEndian.AppendUint32(out, krlFormatVersion)
	out = binary.BigEndian.AppendUint64(out, version)
	out = binary.BigEndian.AppendUint64(out, generated)
	out = binary.BigEndian.AppendUint64(out, 0)
	out = binary.BigEndian.AppendUint32(out, 0) // reserved
	out = binary.BigEndian.AppendUint32(out, uint32(len(krlComment)))
	return append(out, krlComment...)
}

func TestKRLHeaderOnly(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	data, err := ca.KRL()
	if err != nil {
		t.Fatalf("KRL: %v", err)
	}
	parsed := parseKRL(t, data)
	seconds := uint64(testNow.Unix())
	if parsed.version != seconds || parsed.generated != seconds {
		t.Fatalf("version/date = %d/%d, want %d/%d from the injected clock", parsed.version, parsed.generated, seconds, seconds)
	}
	if parsed.flags != 0 || len(parsed.reserved) != 0 || parsed.comment != krlComment {
		t.Fatalf("header = %+v, want flags 0, empty reserved and comment %q", parsed, krlComment)
	}
	if len(parsed.sections) != 0 {
		t.Fatalf("sections = %+v, want none without revocations", parsed.sections)
	}
	if want := wantKRLHeader(seconds, seconds); !bytes.Equal(data, want) {
		t.Fatalf("KRL = %x, want %x", data, want)
	}
}

func TestKRLSerialList(t *testing.T) {
	ca, dir := newCA(t, fixedOptions())
	issued := []Issued{
		issueHost(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"a"}}),
		issueHost(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"b"}}),
		issueHost(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"c"}}),
	}
	// Non-contiguous records: revoke the first and the last.
	for _, i := range []int{2, 0} {
		if err := ca.Revoke(context.Background(), issued[i].Serial, "test"); err != nil {
			t.Fatalf("Revoke(%s): %v", issued[i].Serial, err)
		}
	}
	statePath := filepath.Join(dir, stateFile)
	stateBefore, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	data, err := ca.KRL()
	if err != nil {
		t.Fatalf("KRL: %v", err)
	}
	stateAfter, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	if !bytes.Equal(stateBefore, stateAfter) {
		t.Fatal("KRL rewrote the state file")
	}

	parsed := parseKRL(t, data)
	if len(parsed.sections) != 1 || parsed.sections[0].typ != krlSectionCertificates {
		t.Fatalf("sections = %+v, want one certificates section", parsed.sections)
	}
	caKey, serials := parseCertSection(t, parsed.sections[0].data)
	if !bytes.Equal(caKey, caPublicKey(t, ca).Marshal()) {
		t.Fatal("ca_key is not the CA public key blob")
	}
	var want []uint64
	for _, i := range []int{0, 2} {
		n, err := strconv.ParseUint(issued[i].Serial, 10, 64)
		if err != nil {
			t.Fatalf("parse serial %q: %v", issued[i].Serial, err)
		}
		want = append(want, n)
	}
	sort.Slice(want, func(i, j int) bool { return want[i] < want[j] })
	if !slices.Equal(serials, want) {
		t.Fatalf("serials = %v, want exactly the revoked %v", serials, want)
	}
	for i := 1; i < len(serials); i++ {
		if serials[i-1] >= serials[i] {
			t.Fatalf("serials are not strictly ascending: %v", serials)
		}
	}
	kept, err := strconv.ParseUint(issued[1].Serial, 10, 64)
	if err != nil {
		t.Fatalf("parse serial %q: %v", issued[1].Serial, err)
	}
	if slices.Contains(serials, kept) {
		t.Fatalf("non-revoked serial %d is in the KRL", kept)
	}
}

func TestKRLSeededSerials(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sshca")
	live := testNow.Add(time.Hour)
	seedState(t, dir, caState{Revoked: map[string]revokedRecord{
		"4294967297":           {NotAfter: live},
		"5":                    {NotAfter: live},
		"18446744073709551615": {NotAfter: live},
		"7":                    {NotAfter: testNow.Add(-time.Hour)},
	}})
	ca, err := Open(dir, fixedOptions())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	data, err := ca.KRL()
	if err != nil {
		t.Fatalf("KRL: %v", err)
	}
	parsed := parseKRL(t, data)
	if len(parsed.sections) != 1 {
		t.Fatalf("sections = %+v, want one certificates section", parsed.sections)
	}
	_, serials := parseCertSection(t, parsed.sections[0].data)
	want := []uint64{5, 4294967297, 18446744073709551615}
	if !slices.Equal(serials, want) {
		t.Fatalf("serials = %v, want %v (expired record dropped, others sorted)", serials, want)
	}
}

func TestKRLCorruptSerial(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sshca")
	seedState(t, dir, caState{Revoked: map[string]revokedRecord{
		"12x": {NotAfter: testNow.Add(time.Hour)},
	}})
	ca, err := Open(dir, fixedOptions())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	_, err = ca.KRL()
	if err == nil || !strings.Contains(err.Error(), `"12x"`) || !strings.Contains(err.Error(), "uint64") {
		t.Fatalf("err = %v, want an error naming the corrupt serial", err)
	}
}

// TestKRLSSHKeygen is the compatibility proof: the real consumer accepts the
// bytes and reports exactly the revoked certificate, not our own re-parse.
func TestKRLSSHKeygen(t *testing.T) {
	keygen, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("ssh-keygen is not installed")
	}
	ca, _ := newCA(t, fixedOptions())
	revoked := issueHost(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"revoked.example"}})
	kept := issueHost(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"kept.example"}})

	writeTemp := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		return path
	}
	// check returns ssh-keygen's combined output and exit code.
	check := func(krl, cert []byte) (string, int) {
		t.Helper()
		krlPath := writeTemp("revoked.krl", krl)
		certPath := writeTemp("cert.pub", cert)
		out, err := exec.Command(keygen, "-Q", "-f", krlPath, certPath).CombinedOutput()
		if err == nil {
			return string(out), 0
		}
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("ssh-keygen -Q: %v (%s)", err, out)
		}
		return string(out), exitErr.ExitCode()
	}

	// A header-only KRL is valid and revokes nothing.
	empty, err := ca.KRL()
	if err != nil {
		t.Fatalf("KRL: %v", err)
	}
	if out, code := check(empty, kept.AuthorizedKey); code != 0 {
		t.Fatalf("ssh-keygen rejected the header-only KRL or the clean certificate: exit %d, %s", code, out)
	}

	if err := ca.Revoke(context.Background(), revoked.Serial, "compat"); err != nil {
		t.Fatalf("Revoke(%s): %v", revoked.Serial, err)
	}
	krl, err := ca.KRL()
	if err != nil {
		t.Fatalf("KRL: %v", err)
	}
	out, code := check(krl, revoked.AuthorizedKey)
	if code == 0 {
		t.Fatalf("ssh-keygen accepted a revoked certificate: %s", out)
	}
	if !strings.Contains(strings.ToLower(out), "revoked") {
		t.Fatalf("ssh-keygen output = %q, want it to report the certificate revoked", out)
	}
	if out, code := check(krl, kept.AuthorizedKey); code != 0 {
		t.Fatalf("ssh-keygen rejected a certificate that was not revoked: exit %d, %s", code, out)
	}
}

func TestKRLRevokedUserSerial(t *testing.T) {
	ca, _ := newCA(t, fixedOptions())
	user := issueUser(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"alice"}})
	host := issueHost(t, ca, Request{PublicKey: hostKey(t), Principals: []string{"web.home"}})
	if err := ca.Revoke(context.Background(), user.Serial, "left"); err != nil {
		t.Fatalf("Revoke(%s): %v", user.Serial, err)
	}
	var marked bool
	for _, info := range ca.List() {
		if info.Serial == user.Serial {
			marked = info.Revoked && info.RevokedReason == "left" && info.CertType == "user"
		}
	}
	if !marked {
		t.Fatal("List does not mark the revoked user certificate")
	}
	data, err := ca.KRL()
	if err != nil {
		t.Fatalf("KRL: %v", err)
	}
	parsed := parseKRL(t, data)
	if len(parsed.sections) != 1 || parsed.sections[0].typ != krlSectionCertificates {
		t.Fatalf("sections = %+v, want one certificates section", parsed.sections)
	}
	_, serials := parseCertSection(t, parsed.sections[0].data)
	userSerial, err := strconv.ParseUint(user.Serial, 10, 64)
	if err != nil {
		t.Fatalf("parse user serial %q: %v", user.Serial, err)
	}
	hostSerial, err := strconv.ParseUint(host.Serial, 10, 64)
	if err != nil {
		t.Fatalf("parse host serial %q: %v", host.Serial, err)
	}
	if !slices.Contains(serials, userSerial) {
		t.Fatalf("serials = %v, want the revoked user serial %d", serials, userSerial)
	}
	if slices.Contains(serials, hostSerial) {
		t.Fatalf("serials = %v, must not contain the live host serial %d", serials, hostSerial)
	}
	// Assert the serial's big-endian bytes inside the serial-list section.
	if !bytes.Contains(parsed.sections[0].data, binary.BigEndian.AppendUint64(nil, userSerial)) {
		t.Fatalf("serial-list section does not contain %d big-endian", userSerial)
	}
}
