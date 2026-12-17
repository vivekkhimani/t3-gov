// Package fleet implements Plane 3 horizontal cloud fleet orchestration (fleetd).
//
// Strictly isolated from Plane 1/2 (cmd/gov MUST NEVER import this package).
package fleet

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/vivekkhimani/t3-gov/internal/core"
	"github.com/vivekkhimani/t3-gov/internal/fleet/hostprovider"
	"github.com/vivekkhimani/t3-gov/internal/fleet/queue"
	"github.com/vivekkhimani/t3-gov/internal/osadapter"
)

// HubConfig configures the fleetd hub autoscaler loop.
type HubConfig struct {
	Provider      hostprovider.HostProvider
	Queue         queue.DepthInspector
	IdleStopAfter time.Duration // defaults to 30m ($0 compute burn when idle)
	MinWarmHosts  int           // defaults to 0
	Now           func() time.Time
}

// ReconcileReport summarizes actions taken by one HubController.ReconcileOnce cycle.
type ReconcileReport struct {
	PendingTasks   int      `json:"pending_tasks"`
	RunningHosts   int      `json:"running_hosts"`
	StoppedHosts   int      `json:"stopped_hosts"`
	FreeSlots      int      `json:"free_slots"`
	WokeHostIDs    []string `json:"woke_host_ids,omitempty"`
	StoppedHostIDs []string `json:"stopped_host_ids,omitempty"`
}

// HubController runs on t3-hub, waking warm-standby workers when pending tasks exceed
// active headroom and stopping idle workers after IdleStopAfter ($0 compute burn).
type HubController struct {
	provider      hostprovider.HostProvider
	queue         queue.DepthInspector
	idleStopAfter time.Duration
	minWarmHosts  int
	now           func() time.Time
}

// NewHubController constructs a HubController.
func NewHubController(cfg HubConfig) (*HubController, error) {
	if cfg.Provider == nil {
		return nil, errors.New("fleet hub: host provider is required")
	}
	if cfg.Queue == nil {
		return nil, errors.New("fleet hub: queue depth inspector is required")
	}
	if cfg.IdleStopAfter <= 0 {
		cfg.IdleStopAfter = 30 * time.Minute
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &HubController{
		provider:      cfg.Provider,
		queue:         cfg.Queue,
		idleStopAfter: cfg.IdleStopAfter,
		minWarmHosts:  cfg.MinWarmHosts,
		now:           cfg.Now,
	}, nil
}

// ReconcileOnce evaluates queue depth vs. running worker headroom and executes wake/stop
// actions via Contract 4's HostProvider.
func (h *HubController) ReconcileOnce(ctx context.Context) (ReconcileReport, error) {
	var rep ReconcileReport
	pending, err := h.queue.PendingCount(ctx)
	if err != nil {
		return rep, fmt.Errorf("hub pending count: %w", err)
	}
	rep.PendingTasks = pending

	hosts, err := h.provider.List(ctx)
	if err != nil {
		return rep, fmt.Errorf("hub list hosts: %w", err)
	}

	var (
		running []hostprovider.Host
		stopped []hostprovider.Host
	)
	for _, host := range hosts {
		switch host.State {
		case hostprovider.StateRunning:
			running = append(running, host)
			rep.FreeSlots += host.AvailableSlots()
		case hostprovider.StateStopped:
			stopped = append(stopped, host)
		case hostprovider.StatePending, hostprovider.StateStopping, hostprovider.StateTerminated:
			// Transitional or terminated hosts neither offer slots nor need wake/stop.
		}
	}
	rep.RunningHosts = len(running)
	rep.StoppedHosts = len(stopped)

	// Scale up: wake stopped warm-standby hosts when pending tasks exceed free slots.
	deficit := pending - rep.FreeSlots
	if deficit > 0 {
		for _, host := range stopped {
			if deficit <= 0 {
				break
			}
			if err := h.provider.Start(ctx, host.ID); err != nil {
				return rep, fmt.Errorf("hub start %s: %w", host.ID, err)
			}
			rep.WokeHostIDs = append(rep.WokeHostIDs, host.ID)
			slots := host.SlotsTotal
			if slots <= 0 {
				slots = 1
			}
			deficit -= slots
		}
		return rep, nil
	}

	// Scale down: when no work is queued, stop workers idle longer than IdleStopAfter.
	if pending == 0 {
		now := h.now()
		remainingRunning := len(running)
		for _, host := range running {
			if remainingRunning <= h.minWarmHosts {
				break
			}
			if host.SlotsActive > 0 {
				continue
			}
			if !host.LastActiveAt.IsZero() && now.Sub(host.LastActiveAt) >= h.idleStopAfter {
				if err := h.provider.Stop(ctx, host.ID); err != nil {
					return rep, fmt.Errorf("hub stop %s: %w", host.ID, err)
				}
				rep.StoppedHostIDs = append(rep.StoppedHostIDs, host.ID)
				remainingRunning--
			}
		}
	}
	return rep, nil
}

// HeadroomChecker determines whether a local worker host has capacity to pull a task.
type HeadroomChecker interface {
	HasHeadroom(ctx context.Context) (bool, string)
}

// GovdHeadroomChecker queries the local govd Unix socket to ensure the worker never
// claims tasks under critical memory pressure or saturated lease slots.
type GovdHeadroomChecker struct {
	SocketPath      string
	MaxActiveLeases int // defaults to 4
}

// HasHeadroom returns true when local govd is healthy and has memory/slot capacity.
func (g GovdHeadroomChecker) HasHeadroom(ctx context.Context) (bool, string) {
	snap, _, err := core.QuerySnapshot(ctx, g.SocketPath)
	if err != nil {
		return false, "govd unreachable: " + err.Error()
	}
	if snap.Memory.Pressure == osadapter.PressureCritical {
		return false, "memory pressure critical"
	}
	maxLeases := g.MaxActiveLeases
	if maxLeases <= 0 {
		maxLeases = 4
	}
	if snap.ActiveLeases >= maxLeases {
		return false, fmt.Sprintf("active leases at capacity (%d/%d)", snap.ActiveLeases, maxLeases)
	}
	return true, ""
}

// TaskExecutor executes a claimed task lease inside an isolated worktree.
type TaskExecutor func(ctx context.Context, lease *queue.TaskLease) queue.TaskOutcome

// WorkerConfig configures a fleetd pull worker loop.
type WorkerConfig struct {
	HostID            string
	Queue             queue.WorkQueue
	Headroom          HeadroomChecker
	Execute           TaskExecutor
	LeaseTTL          time.Duration // defaults to 90s
	HeartbeatInterval time.Duration // defaults to 30s
}

// WorkerController runs on each cloud worker host: checks local govd headroom, pulls
// a leased task, renews heartbeats concurrently, executes the task, and completes the lease.
type WorkerController struct {
	hostID            string
	queue             queue.WorkQueue
	headroom          HeadroomChecker
	execute           TaskExecutor
	leaseTTL          time.Duration
	heartbeatInterval time.Duration
}

// NewWorkerController constructs a WorkerController.
func NewWorkerController(cfg WorkerConfig) (*WorkerController, error) {
	if cfg.HostID == "" {
		return nil, errors.New("fleet worker: host_id is required")
	}
	if cfg.Queue == nil {
		return nil, errors.New("fleet worker: work queue is required")
	}
	if cfg.Execute == nil {
		return nil, errors.New("fleet worker: task executor is required")
	}
	if cfg.LeaseTTL <= 0 {
		cfg.LeaseTTL = 90 * time.Second
	}
	if cfg.HeartbeatInterval <= 0 {
		cfg.HeartbeatInterval = 30 * time.Second
	}
	return &WorkerController{
		hostID:            cfg.HostID,
		queue:             cfg.Queue,
		headroom:          cfg.Headroom,
		execute:           cfg.Execute,
		leaseTTL:          cfg.LeaseTTL,
		heartbeatInterval: cfg.HeartbeatInterval,
	}, nil
}

// PollOnce checks headroom, attempts to claim one task, runs it with background
// heartbeats, and reports completion. Returns (true, nil) if a task was processed,
// or (false, nil) if skipped due to no headroom or empty queue.
func (w *WorkerController) PollOnce(ctx context.Context) (bool, error) {
	if w.headroom != nil {
		if ok, _ := w.headroom.HasHeadroom(ctx); !ok {
			return false, nil
		}
	}

	lease, err := w.queue.Claim(ctx, w.hostID, w.leaseTTL)
	if err != nil {
		return false, fmt.Errorf("worker claim: %w", err)
	}
	if lease == nil {
		return false, nil
	}

	runCtx, cancelRun := context.WithCancel(ctx)
	var (
		hbWG      sync.WaitGroup
		leaseLost error
		lossMu    sync.Mutex
	)

	hbWG.Add(1)
	go func() {
		defer hbWG.Done()
		ticker := time.NewTicker(w.heartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
				if hbErr := w.queue.Heartbeat(runCtx, lease.LeaseID, w.leaseTTL); hbErr != nil {
					if errors.Is(hbErr, queue.ErrLeaseLost) {
						lossMu.Lock()
						leaseLost = hbErr
						lossMu.Unlock()
						cancelRun()
						return
					}
				}
			}
		}
	}()

	start := time.Now()
	outcome := w.execute(runCtx, lease)
	if outcome.Duration == 0 {
		outcome.Duration = time.Since(start)
	}

	// Stop heartbeat loop before completing lease (zero goroutine leaks).
	cancelRun()
	hbWG.Wait()

	lossMu.Lock()
	lost := leaseLost
	lossMu.Unlock()
	if lost != nil {
		return true, lost
	}
	if ctx.Err() != nil {
		// Worker was cancelled/killed mid-task: deliberately do NOT call Complete so
		// the lease expires and another healthy worker picks it up cleanly.
		return true, ctx.Err()
	}

	if err := w.queue.Complete(ctx, lease.LeaseID, outcome); err != nil {
		return true, fmt.Errorf("worker complete: %w", err)
	}
	return true, nil
}
