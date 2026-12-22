package sshca

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"sort"
	"strconv"
)

// OpenSSH KRL constants from PROTOCOL.krl (KRL format version 1). There is no
// KRL support in golang.org/x/crypto/ssh, so the format is written here.
const (
	krlMagic         = 0x5353484b524c0a00 // "SSHKRL\n\0"
	krlFormatVersion = 1

	krlSectionCertificates   = 1
	krlSectionCertSerialList = 0x20

	krlComment = "ATC SSH CA"
)

// KRL renders the revocation state as an unsigned OpenSSH Key Revocation List:
// the CA public key plus the serials of every unexpired revoked certificate.
// It never mutates or saves the state. A serial that is not a uint64 is a
// corrupt-state error, not a skip.
//
// The list is unsigned: PROTOCOL.krl section 6 says OpenSSH >= 9.4 refuses
// signed KRLs and recommends SSHSIG instead, so consumers must fetch it over an
// authenticated channel.
func (c *CA) KRL() ([]byte, error) {
	now := c.opts.Now()
	c.mu.Lock()
	serials := make([]string, 0, len(c.state.Revoked))
	for serial, record := range c.state.Revoked {
		if record.NotAfter.After(now) {
			serials = append(serials, serial)
		}
	}
	c.mu.Unlock()

	revoked := make([]uint64, 0, len(serials))
	for _, serial := range serials {
		n, err := strconv.ParseUint(serial, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("sshca: KRL: revoked serial %q is not a uint64: %w", serial, err)
		}
		revoked = append(revoked, n)
	}
	// Sorted so the same state always yields the same bytes.
	sort.Slice(revoked, func(i, j int) bool { return revoked[i] < revoked[j] })

	// krl_version must never decrease. It is the generation timestamp, the
	// same value as generated_date: a KRL is only ever regenerated later, so
	// its version is at least the version of any KRL produced before it, with
	// no extra persisted counter.
	seconds := now.Unix()
	if seconds < 0 {
		seconds = 0
	}
	version := uint64(seconds)

	var out bytes.Buffer
	appendUint64(&out, krlMagic)
	appendUint32(&out, krlFormatVersion)
	appendUint64(&out, version) // krl_version
	appendUint64(&out, version) // generated_date
	appendUint64(&out, 0)       // flags: none are defined
	appendString(&out, nil)     // reserved
	appendString(&out, []byte(krlComment))

	if len(revoked) == 0 {
		// The format allows zero sections; ssh-keygen -Q accepts this.
		return out.Bytes(), nil
	}

	var section bytes.Buffer
	appendString(&section, c.publicKey.Marshal()) // ca_key
	appendString(&section, nil)                   // reserved
	serialList := make([]byte, 0, 8*len(revoked))
	for _, serial := range revoked {
		serialList = binary.BigEndian.AppendUint64(serialList, serial)
	}
	section.WriteByte(krlSectionCertSerialList)
	appendString(&section, serialList)

	out.WriteByte(krlSectionCertificates)
	appendString(&out, section.Bytes())
	return out.Bytes(), nil
}

func appendUint32(buf *bytes.Buffer, v uint32) {
	buf.Write(binary.BigEndian.AppendUint32(nil, v))
}

func appendUint64(buf *bytes.Buffer, v uint64) {
	buf.Write(binary.BigEndian.AppendUint64(nil, v))
}

// appendString writes an SSH wire string: a uint32 length and the bytes.
func appendString(buf *bytes.Buffer, data []byte) {
	appendUint32(buf, uint32(len(data)))
	buf.Write(data)
}
