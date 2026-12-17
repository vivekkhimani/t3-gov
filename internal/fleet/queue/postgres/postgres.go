// Package postgres implements Contract 5's WorkQueue backed by PostgreSQL using
// `FOR UPDATE SKIP LOCKED` for lock-free horizontal worker leasing.
//
// Any standard `*sql.DB` (via pgx/stdlib or lib/pq) satisfies Executor, keeping
// external SQL drivers out of the core module dependencies.
package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/vivekkhimani/t3-gov/internal/fleet/queue"
)

// SchemaSQL defines the minimal table required for the Postgres WorkQueue.
const SchemaSQL = `
CREATE TABLE IF NOT EXISTS t3gov_work_queue (
    task_id          TEXT PRIMARY KEY,
    status           TEXT NOT NULL DEFAULT 'queued',
    priority         INTEGER NOT NULL DEFAULT 0,
    spec_json        JSONB NOT NULL,
    lease_id         TEXT,
    host_id          TEXT,
    attempt          INTEGER NOT NULL DEFAULT 0,
    claimed_at       TIMESTAMPTZ,
    lease_expires_at TIMESTAMPTZ,
    outcome_json     JSONB,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_t3gov_work_queue_claim
    ON t3gov_work_queue (status, priority DESC, created_at ASC);
`

// RowScanner matches *sql.Row for testability.
type RowScanner interface {
	Scan(dest ...any) error
}

// Executor is satisfied directly by *sql.DB (or *sql.Tx).
type Executor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) RowScanner
}

// DBAdapter wraps a standard *sql.DB to satisfy Executor.
type DBAdapter struct {
	DB *sql.DB
}

// ExecContext delegates to DB.ExecContext.
func (a DBAdapter) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return a.DB.ExecContext(ctx, query, args...)
}

// QueryRowContext delegates to DB.QueryRowContext.
func (a DBAdapter) QueryRowContext(ctx context.Context, query string, args ...any) RowScanner {
	return a.DB.QueryRowContext(ctx, query, args...)
}

// Queue implements queue.WorkQueue and queue.DepthInspector using Postgres SKIP LOCKED.
type Queue struct {
	exec Executor
	now  func() time.Time
}

// New constructs a Postgres WorkQueue over exec.
func New(exec Executor, now func() time.Time) (*Queue, error) {
	if exec == nil {
		return nil, errors.New("postgres queue: executor is required")
	}
	if now == nil {
		now = time.Now
	}
	return &Queue{exec: exec, now: now}, nil
}

// EnsureSchema creates the work queue table and index if they do not exist.
func (q *Queue) EnsureSchema(ctx context.Context) error {
	_, err := q.exec.ExecContext(ctx, SchemaSQL)
	return err
}

// Enqueue inserts a new queued task.
func (q *Queue) Enqueue(ctx context.Context, task queue.TaskSpec) (string, error) {
	if strings.TrimSpace(task.Repo) == "" {
		return "", errors.New("postgres queue: task repo is required")
	}
	if strings.TrimSpace(task.ID) == "" {
		task.ID = fmt.Sprintf("task-%d", q.now().UnixNano())
	}
	specJSON, err := json.Marshal(task)
	if err != nil {
		return "", fmt.Errorf("postgres enqueue encode: %w", err)
	}
	const stmt = `
INSERT INTO t3gov_work_queue (task_id, status, priority, spec_json)
VALUES ($1, 'queued', $2, $3::jsonb)`
	if _, err := q.exec.ExecContext(ctx, stmt, task.ID, task.Priority, string(specJSON)); err != nil {
		return "", fmt.Errorf("postgres enqueue: %w", err)
	}
	return task.ID, nil
}

// Claim atomically selects and leases one queued or lease-expired task using
// `FOR UPDATE SKIP LOCKED`.
func (q *Queue) Claim(ctx context.Context, hostID string, ttl time.Duration) (*queue.TaskLease, error) {
	if strings.TrimSpace(hostID) == "" {
		return nil, errors.New("postgres queue: hostID is required")
	}
	if ttl <= 0 {
		ttl = 90 * time.Second
	}
	now := q.now().UTC()
	expiresAt := now.Add(ttl)

	const claimSQL = `
WITH candidate AS (
    SELECT task_id
    FROM t3gov_work_queue
    WHERE status = 'queued'
       OR (status = 'leased' AND lease_expires_at <= $1)
    ORDER BY priority DESC, created_at ASC
    LIMIT 1
    FOR UPDATE SKIP LOCKED
)
UPDATE t3gov_work_queue q
SET status = 'leased',
    host_id = $2,
    attempt = q.attempt + 1,
    claimed_at = $1,
    lease_expires_at = $3,
    lease_id = q.task_id || '-a' || (q.attempt + 1)::text || '-' || $2
FROM candidate
WHERE q.task_id = candidate.task_id
RETURNING q.lease_id, q.spec_json::text, q.attempt`

	var (
		leaseID  string
		specText string
		attempt  int
	)
	err := q.exec.QueryRowContext(ctx, claimSQL, now, hostID, expiresAt).Scan(&leaseID, &specText, &attempt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("postgres claim: %w", err)
	}
	var spec queue.TaskSpec
	if err := json.Unmarshal([]byte(specText), &spec); err != nil {
		return nil, fmt.Errorf("postgres claim decode spec: %w", err)
	}
	return &queue.TaskLease{
		LeaseID:   leaseID,
		Task:      spec,
		HostID:    hostID,
		Attempt:   attempt,
		ClaimedAt: now,
		ExpiresAt: expiresAt,
	}, nil
}

// Heartbeat extends an active lease conditioned on lease_id still owning the row.
func (q *Queue) Heartbeat(ctx context.Context, leaseID string, ttl time.Duration) error {
	if ttl <= 0 {
		ttl = 90 * time.Second
	}
	now := q.now().UTC()
	const stmt = `
UPDATE t3gov_work_queue
SET lease_expires_at = $1
WHERE status = 'leased' AND lease_id = $2 AND lease_expires_at > $3`
	res, err := q.exec.ExecContext(ctx, stmt, now.Add(ttl), leaseID, now)
	if err != nil {
		return fmt.Errorf("postgres heartbeat: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return queue.ErrLeaseLost
	}
	return nil
}

// Complete finalizes the task conditioned on lease_id still being the active owner.
func (q *Queue) Complete(ctx context.Context, leaseID string, outcome queue.TaskOutcome) error {
	finalStatus := queue.StatusFailed
	if outcome.Success {
		finalStatus = queue.StatusSucceeded
	}
	outJSON, err := json.Marshal(outcome)
	if err != nil {
		return err
	}
	const stmt = `
UPDATE t3gov_work_queue
SET status = $1, outcome_json = $2::jsonb
WHERE status = 'leased' AND lease_id = $3`
	res, err := q.exec.ExecContext(ctx, stmt, string(finalStatus), string(outJSON), leaseID)
	if err != nil {
		return fmt.Errorf("postgres complete: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return queue.ErrLeaseLost
	}
	return nil
}

// PendingCount counts queued and lease-expired tasks.
func (q *Queue) PendingCount(ctx context.Context) (int, error) {
	const stmt = `
SELECT COUNT(*)
FROM t3gov_work_queue
WHERE status = 'queued'
   OR (status = 'leased' AND lease_expires_at <= $1)`
	var count int
	if err := q.exec.QueryRowContext(ctx, stmt, q.now().UTC()).Scan(&count); err != nil {
		return 0, fmt.Errorf("postgres pending count: %w", err)
	}
	return count, nil
}
