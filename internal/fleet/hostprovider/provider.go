// Package hostprovider defines Contract 4: the 5-verb cloud host lifecycle interface
// used exclusively by Plane 3 (fleetd).
package hostprovider

import (
	"context"
	"time"
)

// HostState represents the lifecycle state of a cloud worker VM.
type HostState string

const (
	StatePending    HostState = "pending"
	StateRunning    HostState = "running"
	StateStopping   HostState = "stopping"
	StateStopped    HostState = "stopped"
	StateTerminated HostState = "terminated"
)

// Host describes a cloud worker instance managed by fleetd.
type Host struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	State        HostState         `json:"state"`
	InstanceType string            `json:"instance_type"`
	TailscaleDNS string            `json:"tailscale_dns,omitempty"`
	SlotsTotal   int               `json:"slots_total"`
	SlotsActive  int               `json:"slots_active"`
	LastActiveAt time.Time         `json:"last_active_at"`
	Tags         map[string]string `json:"tags,omitempty"`
}

// AvailableSlots returns remaining free worktree slots on a running host.
func (h Host) AvailableSlots() int {
	if h.State != StateRunning {
		return 0
	}
	avail := h.SlotsTotal - h.SlotsActive
	if avail < 0 {
		return 0
	}
	return avail
}

// HostSpec defines parameters for spawning a new worker from the Golden AMI.
type HostSpec struct {
	Name            string
	InstanceType    string
	AMIID           string
	SubnetID        string
	SecurityGroupID string
	InstanceProfile string
	UserData        string
	SlotsTotal      int
	Tags            map[string]string
}

// HostProvider is Contract 4's 5-verb cloud VM abstraction (Plane 3, fleetd only).
type HostProvider interface {
	List(ctx context.Context) ([]Host, error)
	Start(ctx context.Context, hostID string) error
	Stop(ctx context.Context, hostID string) error
	Spawn(ctx context.Context, spec HostSpec) (Host, error)
	Terminate(ctx context.Context, hostID string) error
}
