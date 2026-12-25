// Package drift compares cached host state against an ansible-deploy style
// desired-state YAML baseline and reports per-host configuration drift.
package drift

import "air-traffic-control/backend/pkg/hostcache"

const (
	MaxYAMLBytes    = 256 * 1024
	MaxHosts        = 200
	MaxRulesPerHost = 500
	StatusInSync    = "in_sync"
	StatusMatched   = "matched"
	StatusDrifted   = "drifted"
	StatusUnknown   = "unknown"
)

// CacheReader is the read-only host cache contract satisfied by *hostcache.Store.
type CacheReader interface {
	GetAllHosts() ([]hostcache.NodeRecord, error)
	GetHostSection(hostID, section string) (hostcache.SectionEntry, bool, error)
}
type Baseline struct {
	Defaults RuleSet            `yaml:"defaults,omitempty" json:"defaults,omitempty"`
	Groups   map[string]RuleSet `yaml:"groups,omitempty" json:"groups,omitempty"`
	Hosts    map[string]RuleSet `yaml:"hosts,omitempty" json:"hosts,omitempty"`
}
type RuleSet struct {
	Packages PackageRules           `yaml:"packages,omitempty" json:"packages,omitempty"`
	Services map[string]ServiceRule `yaml:"services,omitempty" json:"services,omitempty"`
	Mounts   []MountRule            `yaml:"mounts,omitempty" json:"mounts,omitempty"`
	Sysctls  map[string]string      `yaml:"sysctls,omitempty" json:"sysctls,omitempty"`
}
type PackageRules map[string]string
type ServiceRule struct {
	State   string `yaml:"state,omitempty" json:"state,omitempty"`
	Enabled *bool  `yaml:"enabled,omitempty" json:"enabled,omitempty"`
}
type MountRule struct {
	Target string `yaml:"target" json:"target"`
	FSType string `yaml:"fstype,omitempty" json:"fstype,omitempty"`
}
type DriftItem struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Desired string `json:"desired"`
	Actual  string `json:"actual"`
	Status  string `json:"status"`
	Detail  string `json:"detail,omitempty"`
}
type HostDrift struct {
	HostID       string      `json:"hostId"`
	Hostname     string      `json:"hostname"`
	Group        string      `json:"group"`
	Status       string      `json:"status"`
	DriftedCount int         `json:"driftedCount"`
	MatchedCount int         `json:"matchedCount"`
	UnknownCount int         `json:"unknownCount"`
	Items        []DriftItem `json:"items"`
	Warnings     []string    `json:"warnings"`
}
type Summary struct {
	Hosts        int `json:"hosts"`
	InSync       int `json:"inSync"`
	Drifted      int `json:"drifted"`
	Unknown      int `json:"unknown"`
	MatchedItems int `json:"matchedItems"`
	DriftedItems int `json:"driftedItems"`
	UnknownItems int `json:"unknownItems"`
}
type Report struct {
	GeneratedAt string      `json:"generatedAt"`
	ReadOnly    bool        `json:"readOnly"`
	Summary     Summary     `json:"summary"`
	Hosts       []HostDrift `json:"hosts"`
	Warnings    []string    `json:"warnings"`
}
