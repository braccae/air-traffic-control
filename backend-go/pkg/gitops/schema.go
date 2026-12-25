// Package gitops implements the GitOps desired-state manifest, planner, store and HTTP API.
package gitops

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"air-traffic-control/backend/pkg/drift"
	"air-traffic-control/backend/pkg/hostcache"
)

const (
	APIVersion, Kind                                          = "atc.homelab/v1", "HomelabState"
	MaxManifestBytes, MaxHosts                                = 256 * 1024, 200
	StatusInSync, StatusMatched, StatusDrifted, StatusUnknown = drift.StatusInSync, drift.StatusMatched, drift.StatusDrifted, drift.StatusUnknown
	StatusDeclared                                            = "declared"
)

var ErrInvalidManifest = errors.New("invalid gitops manifest")

func bad(reason string) error  { return fmt.Errorf("%w: %s", ErrInvalidManifest, reason) }
func Digest(raw []byte) string { sum := sha256.Sum256(raw); return hex.EncodeToString(sum[:]) }

type Metadata struct {
	Name string `yaml:"name" json:"name"`
}

type ServiceRule = drift.ServiceRule
type MountRule = drift.MountRule

type CronSchedule struct {
	Name     string `yaml:"name" json:"name"`
	Schedule string `yaml:"schedule" json:"schedule"`
	Command  string `yaml:"command" json:"command"`
}

// RuleSet is a host/defaults/group desired-state block.
type RuleSet struct {
	drift.RuleSet `yaml:",inline"`
	CronSchedules []CronSchedule `yaml:"cronSchedules,omitempty" json:"cronSchedules,omitempty"`
}

func (r RuleSet) RuleCount() int { return r.RuleSet.RuleCount() + len(r.CronSchedules) }

// Manifest is the atc.homelab/v1 HomelabState document.
type Manifest struct {
	APIVersion string             `yaml:"apiVersion" json:"apiVersion"`
	Kind       string             `yaml:"kind" json:"kind"`
	Metadata   Metadata           `yaml:"metadata" json:"metadata"`
	Defaults   RuleSet            `yaml:"defaults,omitempty" json:"defaults,omitempty"`
	Groups     map[string]RuleSet `yaml:"groups,omitempty" json:"groups,omitempty"`
	Hosts      map[string]RuleSet `yaml:"hosts,omitempty" json:"hosts,omitempty"`
	SHA256     string             `yaml:"-" json:"sha256,omitempty"`
}

// ParseManifest strictly decodes, validates and digests a manifest.
func ParseManifest(raw []byte) (Manifest, error) {
	if len(raw) > MaxManifestBytes {
		return Manifest{}, bad("manifest exceeds 256 KiB limit")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return Manifest{}, bad("manifest is required")
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	var m Manifest
	if err := dec.Decode(&m); err != nil {
		if errors.Is(err, drift.ErrInvalidBaseline) {
			return Manifest{}, bad(strings.TrimPrefix(err.Error(), drift.ErrInvalidBaseline.Error()+": "))
		}
		if strings.Contains(err.Error(), "not found in type") {
			return Manifest{}, bad("unknown field")
		}
		return Manifest{}, bad("malformed YAML")
	}
	var extra any
	if !errors.Is(dec.Decode(&extra), io.EOF) {
		return Manifest{}, bad("multiple YAML documents are not allowed")
	}
	if err := m.Validate(); err != nil {
		return Manifest{}, err
	}
	m.SHA256 = Digest(raw)
	return m, nil
}

// Validate normalizes and checks the manifest schema and caps.
func (m *Manifest) Validate() error {
	if m.APIVersion != APIVersion {
		return bad("apiVersion must be atc.homelab/v1")
	}
	if m.Kind != Kind {
		return bad("kind must be HomelabState")
	}
	m.Metadata.Name = strings.TrimSpace(m.Metadata.Name)
	if m.Metadata.Name == "" || len(m.Metadata.Name) > 128 || hasCtrl(m.Metadata.Name) {
		return bad("metadata.name is required")
	}
	if len(m.Hosts) > MaxHosts || len(m.Groups) > MaxHosts {
		return bad("host or group count exceeds 200 limit")
	}
	if err := validateRuleSet(&m.Defaults); err != nil {
		return err
	}
	for _, scope := range []map[string]RuleSet{m.Groups, m.Hosts} {
		for k, rs := range scope {
			if t := strings.TrimSpace(k); t == "" || len(t) > 128 || hasCtrl(t) {
				return bad("invalid host or group key")
			}
			if err := validateRuleSet(&rs); err != nil {
				return err
			}
			scope[k] = rs
		}
	}
	return nil
}

func validateRuleSet(rs *RuleSet) error {
	raw, err := yaml.Marshal(struct {
		Defaults drift.RuleSet `yaml:"defaults"`
	}{Defaults: rs.RuleSet})
	if err != nil {
		return bad("malformed YAML")
	}
	parsed, err := drift.ParseBaseline(raw)
	if err != nil {
		return bad(strings.TrimPrefix(err.Error(), drift.ErrInvalidBaseline.Error()+": "))
	}
	rs.RuleSet = parsed.Defaults
	sort.Slice(rs.Mounts, func(i, j int) bool { return rs.Mounts[i].Target < rs.Mounts[j].Target })
	seenCron := map[string]struct{}{}
	for i, c := range rs.CronSchedules {
		c.Name, c.Schedule, c.Command = strings.TrimSpace(c.Name), strings.TrimSpace(c.Schedule), strings.TrimSpace(c.Command)
		if c.Name == "" || c.Schedule == "" || c.Command == "" || hasCtrl(c.Name) || hasCtrl(c.Schedule) || hasCtrl(c.Command) || len(c.Name) > 128 || len(c.Schedule) > 128 || len(c.Command) > 2048 {
			return bad("invalid cron schedule")
		}
		if _, dup := seenCron[c.Name]; dup {
			return bad("duplicate cron schedule")
		}
		seenCron[c.Name] = struct{}{}
		rs.CronSchedules[i] = c
	}
	sort.Slice(rs.CronSchedules, func(i, j int) bool { return rs.CronSchedules[i].Name < rs.CronSchedules[j].Name })
	return nil
}

func hasCtrl(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0
}

func (m Manifest) driftBaseline() drift.Baseline {
	b := drift.Baseline{Defaults: m.Defaults.RuleSet, Groups: map[string]drift.RuleSet{}, Hosts: map[string]drift.RuleSet{}}
	for k, v := range m.Groups {
		b.Groups[k] = v.RuleSet
	}
	for k, v := range m.Hosts {
		b.Hosts[k] = v.RuleSet
	}
	return b
}

// ResolveHost merges defaults < group < host rules for a cached host.
func (m Manifest) ResolveHost(h hostcache.NodeRecord) (RuleSet, error) {
	merged, err := m.driftBaseline().ResolveHostRules(h)
	if err != nil {
		return RuleSet{}, bad(strings.TrimPrefix(err.Error(), drift.ErrInvalidBaseline.Error()+": "))
	}
	cron := map[string]CronSchedule{}
	add := func(rs RuleSet) {
		for _, c := range rs.CronSchedules {
			cron[c.Name] = c
		}
	}
	add(m.Defaults)
	if g, ok := lookupRuleSet(m.Groups, h.Group); ok {
		add(g)
	}
	for _, key := range []string{h.Name, h.ID, h.ShortName} {
		if rs, ok := lookupRuleSet(m.Hosts, key); ok {
			add(rs)
			break
		}
	}
	out := RuleSet{RuleSet: merged}
	for _, c := range cron {
		out.CronSchedules = append(out.CronSchedules, c)
	}
	sort.Slice(out.CronSchedules, func(i, j int) bool { return out.CronSchedules[i].Name < out.CronSchedules[j].Name })
	return out, nil
}

func lookupRuleSet(m map[string]RuleSet, key string) (RuleSet, bool) {
	k := strings.TrimSpace(key)
	if k == "" {
		return RuleSet{}, false
	}
	if rs, ok := m[k]; ok {
		return rs, true
	}
	best := ""
	for name := range m {
		if strings.EqualFold(name, k) && (best == "" || name < best) {
			best = name
		}
	}
	if best == "" {
		return RuleSet{}, false
	}
	return m[best], true
}
