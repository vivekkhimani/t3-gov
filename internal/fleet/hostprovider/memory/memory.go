// Package memory provides a thread-safe in-memory HostProvider for fleetd testing.
package memory

import (
	"context"
	"fmt"
	"maps"
	"sort"
	"sync"
	"time"

	"github.com/vivekkhimani/t3-gov/internal/fleet/hostprovider"
)

// Provider is an in-memory implementation of hostprovider.HostProvider.
type Provider struct {
	mu     sync.Mutex
	hosts  map[string]*hostprovider.Host
	nextID int
	now    func() time.Time

	Started []string
	Stopped []string
}

// New creates an in-memory HostProvider seeded with optional initial hosts.
func New(now func() time.Time, initial ...hostprovider.Host) *Provider {
	if now == nil {
		now = time.Now
	}
	p := &Provider{
		hosts: make(map[string]*hostprovider.Host, len(initial)),
		now:   now,
	}
	for _, h := range initial {
		cp := h
		if cp.Tags != nil {
			cp.Tags = maps.Clone(cp.Tags)
		}
		p.hosts[cp.ID] = &cp
	}
	return p
}

// List returns all non-terminated hosts sorted by ID.
func (p *Provider) List(_ context.Context) ([]hostprovider.Host, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]hostprovider.Host, 0, len(p.hosts))
	for _, h := range p.hosts {
		if h.State == hostprovider.StateTerminated {
			continue
		}
		cp := *h
		if cp.Tags != nil {
			cp.Tags = maps.Clone(cp.Tags)
		}
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Start wakes a stopped host and refreshes its LastActiveAt timestamp.
func (p *Provider) Start(_ context.Context, hostID string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	h, ok := p.hosts[hostID]
	if !ok {
		return fmt.Errorf("memory hostprovider: unknown host %q", hostID)
	}
	h.State = hostprovider.StateRunning
	h.LastActiveAt = p.now()
	p.Started = append(p.Started, hostID)
	return nil
}

// Stop stops a running host to eliminate idle compute burn.
func (p *Provider) Stop(_ context.Context, hostID string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	h, ok := p.hosts[hostID]
	if !ok {
		return fmt.Errorf("memory hostprovider: unknown host %q", hostID)
	}
	h.State = hostprovider.StateStopped
	h.SlotsActive = 0
	p.Stopped = append(p.Stopped, hostID)
	return nil
}

// Spawn creates a new running host from spec.
func (p *Provider) Spawn(_ context.Context, spec hostprovider.HostSpec) (hostprovider.Host, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.nextID++
	id := fmt.Sprintf("mem-worker-%02d", p.nextID)
	slots := spec.SlotsTotal
	if slots <= 0 {
		slots = 4
	}
	h := &hostprovider.Host{
		ID:           id,
		Name:         spec.Name,
		State:        hostprovider.StateRunning,
		InstanceType: spec.InstanceType,
		SlotsTotal:   slots,
		LastActiveAt: p.now(),
		Tags:         maps.Clone(spec.Tags),
	}
	p.hosts[id] = h
	return *h, nil
}

// Terminate marks a host terminated and removes it from future List calls.
func (p *Provider) Terminate(_ context.Context, hostID string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	h, ok := p.hosts[hostID]
	if !ok {
		return fmt.Errorf("memory hostprovider: unknown host %q", hostID)
	}
	h.State = hostprovider.StateTerminated
	return nil
}
