package core

import (
	"context"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/vivekkhimani/t3-gov/internal/config"
	"github.com/vivekkhimani/t3-gov/internal/osadapter"
)

func TestReapPGIDKillsMultiChildProcessTree(t *testing.T) {
	t.Parallel()

	// Spawn a shell that spawns two background child processes inside a new process group.
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", "sleep 30 & sleep 30 & wait")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	pgid := cmd.Process.Pid
	waitDone := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(waitDone)
	}()

	// Give the shell a moment to fork both children.
	time.Sleep(150 * time.Millisecond)
	if !ProcessGroupAlive(pgid) {
		t.Fatalf("expected process group %d to be alive before reap", pgid)
	}

	start := time.Now()
	if err := ReapPGID(pgid, 300*time.Millisecond); err != nil {
		t.Fatalf("ReapPGID failed: %v", err)
	}

	select {
	case <-waitDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for reaped leader to exit")
	}

	// Verify ZERO processes remain in -pgid within 4s.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !ProcessGroupAlive(pgid) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if ProcessGroupAlive(pgid) {
		t.Fatalf("orphaned child processes still alive in pgid %d after %v", pgid, time.Since(start))
	}
}

type recordingThrottleAdapter struct {
	mu     sync.Mutex
	events []throttleEvent
}

type throttleEvent struct {
	pgid int
	tier osadapter.ThrottleTier
}

func (r *recordingThrottleAdapter) MemoryState(context.Context) (osadapter.MemorySnapshot, error) {
	return osadapter.MemorySnapshot{TotalBytes: 16 << 30, AvailableBytes: 8 << 30, Pressure: osadapter.PressureNormal}, nil
}

func (r *recordingThrottleAdapter) ApplyThrottle(pgid int, tier osadapter.ThrottleTier) error {
	r.mu.Lock()
	r.events = append(r.events, throttleEvent{pgid: pgid, tier: tier})
	r.mu.Unlock()
	return nil
}

func (r *recordingThrottleAdapter) CowClone(string, string) error { return osadapter.ErrNotImplemented }
func (r *recordingThrottleAdapter) InstallService(osadapter.ServiceSpec) error {
	return osadapter.ErrNotImplemented
}

func TestWatchdogPausesOnlyOverflowSlotsAndResumesOnNormal(t *testing.T) {
	t.Parallel()

	cfg := config.Default()
	cfg.Classes["backend-test"] = config.ClassConfig{
		Match:         []string{"pytest"},
		MaxConcurrent: 2,
		EstRAMMB:      1000,
	}

	sched := NewScheduler(
		func() config.Config { return cfg },
		func() osadapter.MemorySnapshot {
			return osadapter.MemorySnapshot{TotalBytes: 16 << 30, AvailableBytes: 12 << 30, Pressure: osadapter.PressureNormal}
		},
		NewRSSLearner(""),
		NewDedupRegistry(),
	)

	ctx := context.Background()
	g1, _, err := sched.Acquire(ctx, 1, LeaseRequest{Class: "backend-test", Command: "pytest a"}, nil)
	if err != nil {
		t.Fatalf("g1 acquire: %v", err)
	}
	g2, _, err := sched.Acquire(ctx, 2, LeaseRequest{Class: "backend-test", Command: "pytest b"}, nil)
	if err != nil {
		t.Fatalf("g2 acquire: %v", err)
	}
	if g1.Slot != 1 || g2.Slot != 2 {
		t.Fatalf("slots = (%d, %d), want (1, 2)", g1.Slot, g2.Slot)
	}

	sched.RegisterPGID(g1.RunID, 11111)
	sched.RegisterPGID(g2.RunID, 22222)

	rec := &recordingThrottleAdapter{}
	wd := NewWatchdog(sched, rec)

	// Critical pressure: MUST pause Slot 2 (22222) and NEVER touch Slot 1 (11111).
	wd.Evaluate(osadapter.MemorySnapshot{Pressure: osadapter.PressureCritical})
	// Repeating critical while already paused must NOT double-pause or touch Slot 1.
	wd.Evaluate(osadapter.MemorySnapshot{Pressure: osadapter.PressureCritical})
	// Normal pressure: MUST resume Slot 2 (22222).
	wd.Evaluate(osadapter.MemorySnapshot{Pressure: osadapter.PressureNormal})

	if len(rec.events) != 2 {
		t.Fatalf("throttle events = %+v, want exactly [pause 22222, resume 22222]", rec.events)
	}
	if rec.events[0] != (throttleEvent{pgid: 22222, tier: osadapter.TierPause}) {
		t.Errorf("event[0] = %+v, want pause 22222", rec.events[0])
	}
	if rec.events[1] != (throttleEvent{pgid: 22222, tier: osadapter.TierResume}) {
		t.Errorf("event[1] = %+v, want resume 22222", rec.events[1])
	}
}

func TestJobserverFIFOSeedsTokens(t *testing.T) {
	t.Parallel()

	fifoPath := filepath.Join(shortTempDir(t), "jobserver.fifo")
	js, err := StartJobserver(fifoPath, 4)
	if err != nil {
		t.Fatalf("StartJobserver failed: %v", err)
	}
	t.Cleanup(func() { _ = js.Close() })

	if js.Tokens() != 4 || js.Path() != fifoPath {
		t.Fatalf("unexpected jobserver: tokens=%d path=%q", js.Tokens(), js.Path())
	}

	buf := make([]byte, 4)
	n, err := js.rwFile.Read(buf)
	if err != nil || n != 4 {
		t.Fatalf("reading seeded tokens = (%d, %v), want (4, nil)", n, err)
	}
}
