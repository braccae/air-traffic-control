package profiles

import (
	"air-traffic-control/backend/pkg/drift"
	"air-traffic-control/backend/pkg/hostcache"
	"context"
	"sort"
	"time"
)

type CacheReader interface {
	GetAllHosts() ([]hostcache.NodeRecord, error)
	GetHostSection(hostID, section string) (hostcache.SectionEntry, bool, error)
}
type HostCompliance struct {
	drift.HostDrift
	ProfileID string `json:"profileId"`
}
type ComplianceSummary struct {
	Hosts     int `json:"hosts"`
	Compliant int `json:"compliant"`
	Drifted   int `json:"drifted"`
	Unknown   int `json:"unknown"`
}
type ComplianceReport struct {
	GeneratedAt string            `json:"generatedAt"`
	Summary     ComplianceSummary `json:"summary"`
	Hosts       []HostCompliance  `json:"hosts"`
}
type singleHostCache struct {
	CacheReader
	host hostcache.NodeRecord
}

func (s singleHostCache) GetAllHosts() ([]hostcache.NodeRecord, error) {
	return []hostcache.NodeRecord{s.host}, nil
}
func EvaluateCompliance(ctx context.Context, store *Store, cache CacheReader, now func() time.Time) (ComplianceReport, error) {
	if now == nil {
		now = time.Now
	}
	rep := ComplianceReport{GeneratedAt: now().UTC().Format(time.RFC3339), Hosts: []HostCompliance{}}
	if err := ctx.Err(); err != nil {
		return rep, err
	}
	if _, err := cache.GetAllHosts(); err != nil {
		return ComplianceReport{}, err
	}
	assignments, err := store.ListAssignments(ctx)
	if err != nil {
		return ComplianceReport{}, err
	}
	for _, a := range assignments {
		p, err := store.Get(ctx, a.ProfileID)
		if err != nil {
			return ComplianceReport{}, err
		}
		h := hostcache.NodeRecord{ID: a.HostID, Name: a.HostID}
		rs := drift.RuleSet{Packages: drift.PackageRules(p.Packages), Services: p.Services, Mounts: p.Mounts, Sysctls: p.Sysctls}
		dr, err := drift.Evaluate(ctx, singleHostCache{CacheReader: cache, host: h}, drift.Baseline{Defaults: rs}, now)
		if err != nil {
			return ComplianceReport{}, err
		}
		rep.Hosts = append(rep.Hosts, toHostCompliance(h, p, dr))
	}
	sort.Slice(rep.Hosts, func(i, j int) bool {
		a, b := rep.Hosts[i], rep.Hosts[j]
		if a.Hostname != b.Hostname {
			return a.Hostname < b.Hostname
		}
		if a.HostID != b.HostID {
			return a.HostID < b.HostID
		}
		return a.ProfileID < b.ProfileID
	})
	for _, hc := range rep.Hosts {
		rep.Summary.Hosts++
		switch hc.Status {
		case StatusDrifted:
			rep.Summary.Drifted++
		case StatusUnknown:
			rep.Summary.Unknown++
		default:
			rep.Summary.Compliant++
		}
	}
	return rep, nil
}
func toHostCompliance(h hostcache.NodeRecord, p Profile, dr drift.Report) HostCompliance {
	hd := drift.HostDrift{HostID: h.ID, Hostname: h.ID, Items: []drift.DriftItem{}, Warnings: []string{}}
	if len(dr.Hosts) > 0 {
		hd = dr.Hosts[0]
	}
	drifted, unknown := false, false
	for i := range hd.Items {
		if hd.Items[i].Status == drift.StatusMatched {
			hd.Items[i].Status = StatusCompliant
		}
		drifted, unknown = drifted || hd.Items[i].Status == StatusDrifted, unknown || hd.Items[i].Status == StatusUnknown
	}
	hd.Status = StatusCompliant
	if drifted {
		hd.Status = StatusDrifted
	} else if unknown || len(hd.Warnings) > 0 {
		hd.Status = StatusUnknown
	}
	return HostCompliance{HostDrift: hd, ProfileID: p.ID}
}
