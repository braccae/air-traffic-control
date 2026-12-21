package sshca

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// revokedRecord is the persisted metadata of one revocation.
type revokedRecord struct {
	Reason    string    `json:"reason"`
	RevokedAt time.Time `json:"revokedAt"`
	NotAfter  time.Time `json:"notAfter"`
}

type caState struct {
	Issued  []CertificateInfo        `json:"issued"`
	Revoked map[string]revokedRecord `json:"revoked"`
}

// loadState decodes the state file strictly: unknown fields, malformed JSON
// and trailing data are all errors so revocations are never silently lost.
func (c *CA) loadState() error {
	data, err := os.ReadFile(c.statePath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("sshca: read state %s: %w", c.statePath, err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c.state); err != nil {
		return fmt.Errorf("sshca: parse state %s: %w", c.statePath, err)
	}
	if err := dec.Decode(new(struct{})); err != io.EOF {
		return fmt.Errorf("sshca: parse state %s: trailing data", c.statePath)
	}
	if c.state.Revoked == nil {
		c.state.Revoked = map[string]revokedRecord{}
	}
	return nil
}

// saveLocked prunes expired records and atomically rewrites the state file.
func (c *CA) saveLocked() error {
	c.pruneLocked(c.opts.Now())
	data, err := json.MarshalIndent(c.state, "", "  ")
	if err != nil {
		return fmt.Errorf("sshca: marshal state: %w", err)
	}
	return writeFileAtomic(c.statePath, data, 0o600)
}

// pruneLocked drops records that expired at now. It never drops a live record.
func (c *CA) pruneLocked(now time.Time) {
	c.state.Issued = slices.DeleteFunc(c.state.Issued, func(e CertificateInfo) bool {
		return !e.NotAfter.After(now)
	})
	for serial, r := range c.state.Revoked {
		if !r.NotAfter.After(now) {
			delete(c.state.Revoked, serial)
		}
	}
}

// writeFileAtomic writes through a temporary file in the same directory and
// renames it, so a crash never leaves a partial key or state file.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("sshca: create temp file for %s: %w", path, err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sshca: chmod %s: %w", tmpName, err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sshca: write %s: %w", tmpName, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sshca: sync %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("sshca: close %s: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("sshca: rename %s to %s: %w", tmpName, path, err)
	}
	return nil
}
