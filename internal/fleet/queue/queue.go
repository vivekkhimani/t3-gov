// Package queue defines Contract 5's pull-based WorkQueue interface for Plane 3 (fleetd).
package queue

import (
	"context"
	"errors"
	"time"
)

// Sentinel errors returned by WorkQueue implementations.
var (
	ErrLeaseLost    = errors.New("queue: lease expired or owned by another host")
	ErrTaskNotFound = errors.New("queue: task not found")
)

// TaskStatus describes a queued task's lifecycle state.
type TaskStatus string

const (
	StatusQueued    TaskStatus = "queued"
	StatusLeased    TaskStatus = "leased"
	StatusSucceeded TaskStatus = "succeeded"
	StatusFailed    TaskStatus = "failed"
)

// TaskSpec describes a unit of work submitted to the cloud fleet.
type TaskSpec struct {
	ID           string            `json:"id"`
	Repo         string            `json:"repo"`
	BaseRef      string            `json:"base_ref"`
	Branch       string            `json:"branch"`
	WorktreeSlug string            `json:"worktree_slug"`
	Prompt       string            `json:"prompt"`
	Priority     int               `json:"priority"`
	Metadata     map[string]string `json:"metadata,omitempty"`
}

// TaskLease represents an exclusive, time-bounded lease held by a worker host.
type TaskLease struct {
	LeaseID   string    `json:"lease_id"`
	Task      TaskSpec  `json:"task"`
	HostID    string    `json:"host_id"`
	Attempt   int       `json:"attempt"`
	ClaimedAt time.Time `json:"claimed_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// TaskOutcome records the terminal result of an executed task lease.
type TaskOutcome struct {
	Success  bool          `json:"success"`
	Branch   string        `json:"branch,omitempty"`
	PRURL    string        `json:"pr_url,omitempty"`
	Summary  string        `json:"summary,omitempty"`
	ErrMsg   string        `json:"err_msg,omitempty"`
	Duration time.Duration `json:"duration"`
}

// WorkQueue is Contract 5's 4-verb pull-based lease queue.
type WorkQueue interface {
	Enqueue(ctx context.Context, task TaskSpec) (string, error)
	Claim(ctx context.Context, hostID string, ttl time.Duration) (*TaskLease, error)
	Heartbeat(ctx context.Context, leaseID string, ttl time.Duration) error
	Complete(ctx context.Context, leaseID string, outcome TaskOutcome) error
}

// DepthInspector is an optional read-only interface implemented by queues so fleetd hub
// can scale warm-standby hosts based on pending task depth.
type DepthInspector interface {
	PendingCount(ctx context.Context) (int, error)
}
