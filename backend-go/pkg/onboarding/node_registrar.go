package onboarding

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
)

var tailscaleCGNATPrefix = netip.MustParsePrefix("100.64.0.0/10")

// HostStore is the narrow persistence seam satisfied by *hostcache.Store.
type HostStore interface {
	GetAllHosts() ([]hostcache.NodeRecord, error)
	UpsertHost(rec hostcache.NodeRecord) error
}

// HostCacheRegistrarOptions configures HostCacheRegistrar.
type HostCacheRegistrarOptions struct {
	Now         func() time.Time
	NewID       func() string
	OnNodeAdded func(rec hostcache.NodeRecord)
}

// HostCacheRegistrar persists onboarded hosts into hostcache.Store.
type HostCacheRegistrar struct {
	store       HostStore
	newID       func() string
	onNodeAdded func(rec hostcache.NodeRecord)
}

var _ HostStore = (*hostcache.Store)(nil)
var _ NodeRegistrar = (*HostCacheRegistrar)(nil)

// NewHostCacheRegistrar constructs a NodeRegistrar backed by store.
func NewHostCacheRegistrar(store HostStore, opts HostCacheRegistrarOptions) *HostCacheRegistrar {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.NewID == nil {
		opts.NewID = func() string { return fmt.Sprintf("node-%d", opts.Now().UnixMilli()) }
	}
	return &HostCacheRegistrar{store: store, newID: opts.NewID, onNodeAdded: opts.OnNodeAdded}
}

// Register idempotently creates or updates the host record in HostStore.
func (r *HostCacheRegistrar) Register(ctx context.Context, req RegisterNodeRequest) (RegisteredNode, error) {
	if r == nil || r.store == nil {
		return RegisteredNode{}, fmt.Errorf("%w: host store is not configured", ErrUnavailable)
	}
	if err := ctx.Err(); err != nil {
		return RegisteredNode{}, err
	}
	name, address, sshUser := strings.TrimSpace(req.Name), strings.TrimSpace(req.Address), strings.TrimSpace(req.SSHUser)
	if name == "" || address == "" || sshUser == "" {
		return RegisteredNode{}, validationError("name, address, and sshUser are required")
	}
	port, err := normalizeSSHPort(req.Port)
	if err != nil {
		return RegisteredNode{}, err
	}
	hosts, err := r.store.GetAllHosts()
	if err != nil {
		return RegisteredNode{}, fmt.Errorf("list hosts: %w", err)
	}
	short := strings.Fields(name)[0]
	var rec hostcache.NodeRecord
	found := false
	for _, h := range hosts {
		if strings.TrimSpace(h.IP) == address || strings.EqualFold(strings.TrimSpace(h.Name), name) {
			rec = h
			rec.Name, rec.ShortName, rec.IP, rec.Port, rec.SSHUser = name, short, address, port, sshUser
			rec.NodeJSON = mergeNodeJSON(h.NodeJSON, rec)
			found = true
			break
		}
	}
	if !found {
		rec = hostcache.NodeRecord{
			ID: r.newID(), Name: name, ShortName: short, IP: address, Port: port, SSHUser: sshUser,
			TailscaleIP: tailscaleIPForAddress(address), Status: "unmonitored",
		}
	}
	if err := r.store.UpsertHost(rec); err != nil {
		return RegisteredNode{}, fmt.Errorf("upsert host: %w", err)
	}
	if r.onNodeAdded != nil {
		r.onNodeAdded(rec)
	}
	return RegisteredNode{ID: rec.ID, Name: rec.Name, Address: rec.IP, Port: rec.Port, SSHUser: rec.SSHUser, Registered: true}, nil
}

func tailscaleIPForAddress(address string) string {
	if addr, err := netip.ParseAddr(address); err == nil && tailscaleCGNATPrefix.Contains(addr) {
		return addr.String()
	}
	return ""
}

func mergeNodeJSON(raw json.RawMessage, rec hostcache.NodeRecord) json.RawMessage {
	var obj map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &obj) != nil || obj == nil {
		return nil
	}
	obj["id"], obj["name"], obj["shortName"] = rec.ID, rec.Name, rec.ShortName
	obj["ip"], obj["port"], obj["sshUser"] = rec.IP, rec.Port, rec.SSHUser
	if merged, err := json.Marshal(obj); err == nil {
		return merged
	}
	return nil
}
