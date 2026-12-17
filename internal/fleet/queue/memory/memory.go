// Package memory provides a deterministic, race-free in-memory WorkQueue with lease
// expiry and fencing for unit/integration tests and single-host dry runs.
package memory

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vivekkhimani/t3-gov/internal/fleet/queue"
)

type entry struct {
	spec      queue.TaskSpec
	status    queue.TaskStatus
	leaseID   string
	hostID    string
	attempt   int
	claimedAt time.Time
	expiresAt time.Time
	outcome   *queue.TaskOutcome
	seq       int
}

// Queue implements queue.WorkQueue and queue.DepthInspector in memory.
type Queue struct {
	mu      sync.Mutex
	tasks   map[string]*entry
	byLease map[string]string // leaseID -> taskID
	seq     int
	now     func() time.Time
}

// New constructs an in-memory WorkQueue with an optional clock function.
func New(now func() time.Time) *Queue {
	if now == nil {
		now = time.Now
	}
	return &Queue{
		tasks:   make(map[string]*entry),
		byLease: make(map[string]string),
		now:     now,
	}
}

// Enqueue adds a new task to the queue and returns its task ID.
func (q *Queue) Enqueue(_ context.Context, task queue.TaskSpec) (string, error) {
	if strings.TrimSpace(task.Repo) == "" {
		return "", errors.New("memory queue: task repo is required")
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.seq++
	if strings.TrimSpace(task.ID) == "" {
		task.ID = fmt.Sprintf("task-%06d", q.seq)
	}
	if task.Metadata != nil {
		task.Metadata = maps.Clone(task.Metadata)
	}
	q.tasks[task.ID] = &entry{
		spec:   task,
		status: queue.StatusQueued,
		seq:    q.seq,
	}
	return task.ID, nil
}

// Claim atomically leases the highest-priority claimable task (queued OR lease-expired)
// to hostID for ttl. Returns (nil, nil) when no tasks are available.
func (q *Queue) Claim(_ context.Context, hostID string, ttl time.Duration) (*queue.TaskLease, error) {
	if strings.TrimSpace(hostID) == "" {
		return nil, errors.New("memory queue: hostID is required")
	}
	if ttl <= 0 {
		ttl = 90 * time.Second
	}

	q.mu.Lock()
	defer q.mu.Unlock()
	now := q.now()

	var candidates []*entry
	for _, e := range q.tasks {
		if e.status == queue.StatusQueued || (e.status == queue.StatusLeased && !e.expiresAt.After(now)) {
			candidates = append(candidates, e)
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}

	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].spec.Priority != candidates[j].spec.Priority {
			return candidates[i].spec.Priority > candidates[j].spec.Priority
		}
		return candidates[i].seq < candidates[j].seq
	})

	chosen := candidates[0]
	if chosen.leaseID != "" {
		delete(q.byLease, chosen.leaseID)
	}
	chosen.attempt++
	chosen.status = queue.StatusLeased
	chosen.hostID = hostID
	chosen.claimedAt = now
	chosen.expiresAt = now.Add(ttl)
	chosen.leaseID = fmt.Sprintf("%s-a%d-%s", chosen.spec.ID, chosen.attempt, hostID)
	q.byLease[chosen.leaseID] = chosen.spec.ID

	specCopy := chosen.spec
	if specCopy.Metadata != nil {
		specCopy.Metadata = maps.Clone(specCopy.Metadata)
	}
	return &queue.TaskLease{
		LeaseID:   chosen.leaseID,
		Task:      specCopy,
		HostID:    hostID,
		Attempt:   chosen.attempt,
		ClaimedAt: chosen.claimedAt,
		ExpiresAt: chosen.expiresAt,
	}, nil
}

// Heartbeat extends an active lease if leaseID is still the current non-expired owner.
func (q *Queue) Heartbeat(_ context.Context, leaseID string, ttl time.Duration) error {
	if ttl <= 0 {
		ttl = 90 * time.Second
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	now := q.now()

	taskID, ok := q.byLease[leaseID]
	if !ok {
		return queue.ErrLeaseLost
	}
	e := q.tasks[taskID]
	if e == nil || e.status != queue.StatusLeased || e.leaseID != leaseID || !e.expiresAt.After(now) {
		return queue.ErrLeaseLost
	}
	e.expiresAt = now.Add(ttl)
	return nil
}

// Complete marks a leased task succeeded or failed if leaseID is still the active owner.
func (q *Queue) Complete(_ context.Context, leaseID string, outcome queue.TaskOutcome) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := q.now()

	taskID, ok := q.byLease[leaseID]
	if !ok {
		return queue.ErrLeaseLost
	}
	e := q.tasks[taskID]
	if e == nil || e.status != queue.StatusLeased || e.leaseID != leaseID || !e.expiresAt.After(now) {
		return queue.ErrLeaseLost
	}
	cp := outcome
	e.outcome = &cp
	if outcome.Success {
		e.status = queue.StatusSucceeded
	} else {
		e.status = queue.StatusFailed
	}
	delete(q.byLease, leaseID)
	return nil
}

// PendingCount returns the number of currently claimable tasks (queued or expired leases).
func (q *Queue) PendingCount(_ context.Context) (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := q.now()
	count := 0
	for _, e := range q.tasks {
		if e.status == queue.StatusQueued || (e.status == queue.StatusLeased && !e.expiresAt.After(now)) {
			count++
		}
	}
	return count, nil
}

// Status returns the current status and outcome of taskID (useful in tests & status inspection).
func (q *Queue) Status(taskID string) (queue.TaskStatus, *queue.TaskOutcome, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	e, ok := q.tasks[taskID]
	if !ok {
		return "", nil, queue.ErrTaskNotFound
	}
	var out *queue.TaskOutcome
	if e.outcome != nil {
		cp := *e.outcome
		out = &cp
	}
	return e.status, out, nil
}
