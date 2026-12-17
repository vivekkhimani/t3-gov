package fleet_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vivekkhimani/t3-gov/internal/fleet"
	"github.com/vivekkhimani/t3-gov/internal/fleet/hostprovider"
	awshp "github.com/vivekkhimani/t3-gov/internal/fleet/hostprovider/aws"
	memhp "github.com/vivekkhimani/t3-gov/internal/fleet/hostprovider/memory"
	"github.com/vivekkhimani/t3-gov/internal/fleet/queue"
	ddbqueue "github.com/vivekkhimani/t3-gov/internal/fleet/queue/dynamodb"
	memqueue "github.com/vivekkhimani/t3-gov/internal/fleet/queue/memory"
	pgqueue "github.com/vivekkhimani/t3-gov/internal/fleet/queue/postgres"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type staticHeadroom struct {
	ok     bool
	reason string
}

func (s staticHeadroom) HasHeadroom(context.Context) (bool, string) {
	return s.ok, s.reason
}

// TestWorkerCrashLeaseExpiryFailover verifies Slice 12 acceptance criterion #1:
// killing a worker mid-task causes its lease to expire cleanly and a second worker
// picks up and finishes the task without manual intervention.
func TestWorkerCrashLeaseExpiryFailover(t *testing.T) {
	t.Parallel()

	clk := &fakeClock{now: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)}
	q := memqueue.New(clk.Now)
	ctx := context.Background()

	taskID, err := q.Enqueue(ctx, queue.TaskSpec{
		Repo:         "vivekkhimani/t3-gov",
		BaseRef:      "origin/main",
		Branch:       "feat/cloud-task",
		WorktreeSlug: "wt-cloud-1",
		Prompt:       "Run integration tests and open PR",
	})
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	// Worker 1 claims the task and is killed (context cancelled) mid-execution.
	worker1Ctx, killWorker1 := context.WithCancel(ctx)
	var stolenLeaseID string
	w1, err := fleet.NewWorkerController(fleet.WorkerConfig{
		HostID:            "worker-01",
		Queue:             q,
		Headroom:          staticHeadroom{ok: true},
		LeaseTTL:          60 * time.Second,
		HeartbeatInterval: 10 * time.Second,
		Execute: func(runCtx context.Context, lease *queue.TaskLease) queue.TaskOutcome {
			stolenLeaseID = lease.LeaseID
			killWorker1() // simulate sudden SIGKILL / spot reclaim mid-task
			<-runCtx.Done()
			return queue.TaskOutcome{Success: false, ErrMsg: "killed"}
		},
	})
	if err != nil {
		t.Fatalf("NewWorkerController w1: %v", err)
	}

	worked, pollErr := w1.PollOnce(worker1Ctx)
	if !worked || !errors.Is(pollErr, context.Canceled) {
		t.Fatalf("worker1 PollOnce = (%v, %v), want (true, context.Canceled)", worked, pollErr)
	}

	// Before lease TTL expires, Worker 2 must NOT steal the active lease.
	w2, err := fleet.NewWorkerController(fleet.WorkerConfig{
		HostID:            "worker-02",
		Queue:             q,
		Headroom:          staticHeadroom{ok: true},
		LeaseTTL:          60 * time.Second,
		HeartbeatInterval: 10 * time.Second,
		Execute: func(_ context.Context, lease *queue.TaskLease) queue.TaskOutcome {
			if lease.Attempt != 2 {
				t.Errorf("attempt = %d, want 2 after failover", lease.Attempt)
			}
			return queue.TaskOutcome{
				Success: true,
				Branch:  lease.Task.Branch,
				PRURL:   "https://github.com/vivekkhimani/t3-gov/pull/42",
			}
		},
	})
	if err != nil {
		t.Fatalf("NewWorkerController w2: %v", err)
	}

	workedEarly, err := w2.PollOnce(ctx)
	if err != nil || workedEarly {
		t.Fatalf("worker2 early claim = (%v, %v), want (false, nil)", workedEarly, err)
	}

	// Advance clock past lease expiry (65s) -> Worker 2 seamlessly picks up and finishes the task.
	clk.Advance(65 * time.Second)
	worked2, err := w2.PollOnce(ctx)
	if err != nil || !worked2 {
		t.Fatalf("worker2 failover PollOnce = (%v, %v), want (true, nil)", worked2, err)
	}

	// Stale Complete from dead Worker 1 MUST fail with ErrLeaseLost (fencing).
	if staleErr := q.Complete(ctx, stolenLeaseID, queue.TaskOutcome{Success: true}); !errors.Is(staleErr, queue.ErrLeaseLost) {
		t.Fatalf("stale Complete = %v, want ErrLeaseLost", staleErr)
	}

	status, outcome, err := q.Status(taskID)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status != queue.StatusSucceeded || outcome == nil || outcome.PRURL != "https://github.com/vivekkhimani/t3-gov/pull/42" {
		t.Fatalf("unexpected final status=%s outcome=%+v", status, outcome)
	}
}

// TestHubIdleAutoStopAndWarmStandbyWake verifies Slice 12 acceptance criterion #2:
// idle workers auto-stop after 30 minutes ($0 compute burn) and wake immediately when
// new tasks enqueue.
func TestHubIdleAutoStopAndWarmStandbyWake(t *testing.T) {
	t.Parallel()

	clk := &fakeClock{now: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)}
	q := memqueue.New(clk.Now)
	hp := memhp.New(clk.Now,
		hostprovider.Host{
			ID:           "i-worker-01",
			Name:         "t3-worker-01",
			State:        hostprovider.StateRunning,
			InstanceType: "m8g.4xlarge",
			SlotsTotal:   4,
			SlotsActive:  0,
			LastActiveAt: clk.Now(),
		},
	)

	hub, err := fleet.NewHubController(fleet.HubConfig{
		Provider:      hp,
		Queue:         q,
		IdleStopAfter: 30 * time.Minute,
		Now:           clk.Now,
	})
	if err != nil {
		t.Fatalf("NewHubController: %v", err)
	}

	ctx := context.Background()
	// After 15m idle: must stay running.
	clk.Advance(15 * time.Minute)
	rep, err := hub.ReconcileOnce(ctx)
	if err != nil {
		t.Fatalf("ReconcileOnce 15m: %v", err)
	}
	if len(rep.StoppedHostIDs) != 0 {
		t.Fatalf("stopped too early at 15m: %v", rep.StoppedHostIDs)
	}

	// After 31m idle: must auto-stop ($0 compute burn).
	clk.Advance(16 * time.Minute)
	rep, err = hub.ReconcileOnce(ctx)
	if err != nil {
		t.Fatalf("ReconcileOnce 31m: %v", err)
	}
	if len(rep.StoppedHostIDs) != 1 || rep.StoppedHostIDs[0] != "i-worker-01" {
		t.Fatalf("expected i-worker-01 stopped, got %+v", rep)
	}

	// New task enqueues -> hub immediately wakes the stopped warm-standby host!
	if _, enqErr := q.Enqueue(ctx, queue.TaskSpec{Repo: "vivekkhimani/t3-gov", Branch: "feat/wake"}); enqErr != nil {
		t.Fatalf("Enqueue: %v", enqErr)
	}
	rep, err = hub.ReconcileOnce(ctx)
	if err != nil {
		t.Fatalf("ReconcileOnce wake: %v", err)
	}
	if len(rep.WokeHostIDs) != 1 || rep.WokeHostIDs[0] != "i-worker-01" {
		t.Fatalf("expected i-worker-01 woken, got %+v", rep)
	}
}

func TestWorkerRespectsHeadroomBackpressure(t *testing.T) {
	t.Parallel()

	q := memqueue.New(time.Now)
	ctx := context.Background()
	if _, err := q.Enqueue(ctx, queue.TaskSpec{Repo: "vivekkhimani/t3-gov"}); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	executed := false
	w, err := fleet.NewWorkerController(fleet.WorkerConfig{
		HostID:   "worker-busy",
		Queue:    q,
		Headroom: staticHeadroom{ok: false, reason: "memory pressure critical"},
		Execute: func(_ context.Context, _ *queue.TaskLease) queue.TaskOutcome {
			executed = true
			return queue.TaskOutcome{Success: true}
		},
	})
	if err != nil {
		t.Fatalf("NewWorkerController: %v", err)
	}
	worked, err := w.PollOnce(ctx)
	if err != nil || worked || executed {
		t.Fatalf("worker should not claim under critical pressure: worked=%v executed=%v err=%v", worked, executed, err)
	}
}

type mockAWSRunner struct {
	calls [][]string
	fn    func(args []string) ([]byte, error)
}

func (m *mockAWSRunner) Run(_ context.Context, _ string, args ...string) ([]byte, error) {
	m.calls = append(m.calls, args)
	return m.fn(args)
}

func TestAWSEC2HostProvider(t *testing.T) {
	t.Parallel()

	runner := &mockAWSRunner{
		fn: func(args []string) ([]byte, error) {
			switch args[1] {
			case "describe-instances":
				return json.Marshal(map[string]any{
					"Reservations": []map[string]any{
						{
							"Instances": []map[string]any{
								{
									"InstanceId":   "i-0abc123",
									"InstanceType": "m8g.4xlarge",
									"LaunchTime":   "2026-12-18T10:00:00Z",
									"State":        map[string]string{"Name": "stopped"},
									"Tags": []map[string]string{
										{"Key": "Name", "Value": "t3gov-worker-01"},
										{"Key": "SlotsTotal", "Value": "6"},
									},
								},
							},
						},
					},
				})
			case "run-instances":
				return []byte(`{"Instances":[{"InstanceId":"i-0new999","InstanceType":"m8g.4xlarge"}]}`), nil
			default:
				return []byte(`{}`), nil
			}
		},
	}

	prov, err := awshp.NewEC2Provider(awshp.Config{Region: "us-east-1", Runner: runner})
	if err != nil {
		t.Fatalf("NewEC2Provider: %v", err)
	}
	ctx := context.Background()

	hosts, err := prov.List(ctx)
	if err != nil || len(hosts) != 1 || hosts[0].ID != "i-0abc123" || hosts[0].SlotsTotal != 6 {
		t.Fatalf("List = (%+v, %v)", hosts, err)
	}
	if startErr := prov.Start(ctx, "i-0abc123"); startErr != nil {
		t.Fatalf("Start: %v", startErr)
	}
	if stopErr := prov.Stop(ctx, "i-0abc123"); stopErr != nil {
		t.Fatalf("Stop: %v", stopErr)
	}
	spawned, err := prov.Spawn(ctx, hostprovider.HostSpec{
		Name:     "t3gov-worker-02",
		AMIID:    "ami-12345",
		SubnetID: "subnet-12345",
	})
	if err != nil || spawned.ID != "i-0new999" {
		t.Fatalf("Spawn = (%+v, %v)", spawned, err)
	}
	// Verify IMDSv2 hop-limit=1 was enforced on Spawn.
	lastArgs := strings.Join(runner.calls[len(runner.calls)-1], " ")
	if !strings.Contains(lastArgs, "HttpTokens=required,HttpPutResponseHopLimit=1") {
		t.Fatalf("Spawn args missing IMDSv2 hop-limit=1: %s", lastArgs)
	}
}

func TestDynamoDBWorkQueueConditionalLease(t *testing.T) {
	t.Parallel()

	specJSON, _ := json.Marshal(queue.TaskSpec{ID: "t-1", Repo: "vivekkhimani/t3-gov", Branch: "feat/ddb"})
	runner := &mockAWSRunner{
		fn: func(args []string) ([]byte, error) {
			switch args[1] {
			case "scan":
				return json.Marshal(map[string]any{
					"Items": []map[string]map[string]string{
						{
							"task_id":   {"S": "t-1"},
							"spec_json": {"S": string(specJSON)},
							"attempt":   {"N": "0"},
						},
					},
				})
			default:
				return []byte(`{}`), nil
			}
		},
	}

	q, err := ddbqueue.New(ddbqueue.Config{
		Region:    "us-east-1",
		TableName: "t3gov-tasks",
		Runner:    runner,
	})
	if err != nil {
		t.Fatalf("ddbqueue.New: %v", err)
	}
	ctx := context.Background()
	lease, err := q.Claim(ctx, "worker-01", 90*time.Second)
	if err != nil || lease == nil || lease.Task.ID != "t-1" || lease.Attempt != 1 {
		t.Fatalf("Claim = (%+v, %v)", lease, err)
	}
	if err := q.Heartbeat(ctx, lease.LeaseID, 90*time.Second); err != nil {
		t.Fatalf("Heartbeat: %v", err)
	}
	if err := q.Complete(ctx, lease.LeaseID, queue.TaskOutcome{Success: true}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
}

type fakeSQLResult int64

func (r fakeSQLResult) LastInsertId() (int64, error) { return 0, nil }
func (r fakeSQLResult) RowsAffected() (int64, error) { return int64(r), nil }

type fakeRow struct {
	vals []any
	err  error
}

func (r fakeRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	for i := range dest {
		switch d := dest[i].(type) {
		case *string:
			if v, ok := r.vals[i].(string); ok {
				*d = v
			}
		case *int:
			if v, ok := r.vals[i].(int); ok {
				*d = v
			}
		}
	}
	return nil
}

type fakePGExec struct {
	queries []string
	row     fakeRow
	rowsAff int64
}

func (f *fakePGExec) ExecContext(_ context.Context, query string, _ ...any) (sql.Result, error) {
	f.queries = append(f.queries, query)
	return fakeSQLResult(f.rowsAff), nil
}

func (f *fakePGExec) QueryRowContext(_ context.Context, query string, _ ...any) pgqueue.RowScanner {
	f.queries = append(f.queries, query)
	return f.row
}

func TestPostgresWorkQueueSkipLockedSQL(t *testing.T) {
	t.Parallel()

	specJSON, _ := json.Marshal(queue.TaskSpec{ID: "pg-1", Repo: "vivekkhimani/t3-gov"})
	exec := &fakePGExec{
		row:     fakeRow{vals: []any{"pg-1-a1-worker-01", string(specJSON), 1}},
		rowsAff: 1,
	}
	q, err := pgqueue.New(exec, time.Now)
	if err != nil {
		t.Fatalf("pgqueue.New: %v", err)
	}

	ctx := context.Background()
	lease, err := q.Claim(ctx, "worker-01", 90*time.Second)
	if err != nil || lease == nil || lease.LeaseID != "pg-1-a1-worker-01" {
		t.Fatalf("Claim = (%+v, %v)", lease, err)
	}
	if !strings.Contains(exec.queries[0], "FOR UPDATE SKIP LOCKED") {
		t.Fatalf("Claim SQL missing FOR UPDATE SKIP LOCKED: %s", exec.queries[0])
	}
	if err := q.Heartbeat(ctx, lease.LeaseID, 90*time.Second); err != nil {
		t.Fatalf("Heartbeat: %v", err)
	}
	exec.rowsAff = 0
	if err := q.Complete(ctx, lease.LeaseID, queue.TaskOutcome{Success: true}); !errors.Is(err, queue.ErrLeaseLost) {
		t.Fatalf("expected ErrLeaseLost on 0 affected rows, got %v", err)
	}
}
