package core

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vivekkhimani/t3-gov/internal/config"
	"github.com/vivekkhimani/t3-gov/internal/osadapter"
)

func TestSchedulerBurstZeroOverAdmission(t *testing.T) {
	t.Parallel()

	cfg := config.Default()
	cfg.Host.MaxReservedRAMRatio = 0.75
	cfg.Classes["backend-test"] = config.ClassConfig{
		Match:         []string{"pytest"},
		MaxConcurrent: 2,
		EstRAMMB:      2000,
		Dedup:         false,
	}

	mem := osadapter.MemorySnapshot{
		TotalBytes:     16 * 1024 * 1024 * 1024, // 16 GB; 75% budget = 12288 MB
		UsedBytes:      6 * 1024 * 1024 * 1024,  // 6144 MB baseline -> room for 3x 2000 MB, capped at 2 by class
		AvailableBytes: 10 * 1024 * 1024 * 1024,
		Pressure:       osadapter.PressureNormal,
	}

	sched := NewScheduler(
		func() config.Config { return cfg },
		func() osadapter.MemorySnapshot { return mem },
		NewRSSLearner(""),
		NewDedupRegistry(),
	)
	sched.queueTick = 20 * time.Millisecond

	const burst = 10
	var (
		inFlight    atomic.Int32
		maxInFlight atomic.Int32
		wg          sync.WaitGroup
	)

	for i := range burst {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			grant, sub, err := sched.Acquire(ctx, uint64(idx+1), LeaseRequest{
				Worktree: fmt.Sprintf("wt-%d", idx),
				Repo:     "acme-app",
				Class:    "backend-test",
				Command:  fmt.Sprintf("pytest tests/t%d.py", idx),
			}, nil)
			if err != nil {
				t.Errorf("caller %d acquire failed: %v", idx, err)
				return
			}
			if sub != nil {
				t.Errorf("caller %d unexpectedly deduped", idx)
				return
			}

			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}

			time.Sleep(15 * time.Millisecond)
			inFlight.Add(-1)
			sched.Release(LeaseRelease{RunID: grant.RunID, ExitCode: 0, PeakRSSMB: 1800})
		}(i)
	}
	wg.Wait()

	if got := maxInFlight.Load(); got > 2 {
		t.Fatalf("over-admission detected: max concurrent = %d, want <= 2", got)
	}
	active, queued, reserved := sched.Stats()
	if active != 0 || queued != 0 || reserved != 0 {
		t.Fatalf("leaked ledger state after burst: active=%d queued=%d reserved=%d", active, queued, reserved)
	}
}

func TestSchedulerForegroundPriorityAndAntiTOCTOURAMBudget(t *testing.T) {
	t.Parallel()

	cfg := config.Default()
	cfg.Host.ForegroundPriority = true
	cfg.Classes["heavy-js"] = config.ClassConfig{
		Match:         []string{"next build"},
		MaxConcurrent: 1,
		EstRAMMB:      2000,
	}

	mem := osadapter.MemorySnapshot{
		TotalBytes:     16 * 1024 * 1024 * 1024,
		UsedBytes:      8 * 1024 * 1024 * 1024,
		AvailableBytes: 8 * 1024 * 1024 * 1024,
		Pressure:       osadapter.PressureNormal,
	}

	sched := NewScheduler(
		func() config.Config { return cfg },
		func() osadapter.MemorySnapshot { return mem },
		NewRSSLearner(""),
		NewDedupRegistry(),
	)
	sched.queueTick = 10 * time.Millisecond

	ctx := context.Background()
	holder, _, err := sched.Acquire(ctx, 1, LeaseRequest{
		Worktree: "wt-holder",
		Class:    "heavy-js",
		Command:  "next build",
	}, nil)
	if err != nil {
		t.Fatalf("holder acquire: %v", err)
	}

	orderCh := make(chan string, 2)
	bgQueued := make(chan struct{}, 1)
	fgQueued := make(chan struct{}, 1)

	// Background waiter enqueues FIRST.
	go func() {
		g, _, acqErr := sched.Acquire(ctx, 2, LeaseRequest{
			Worktree:   "wt-bg",
			Class:      "heavy-js",
			Command:    "next build",
			Foreground: false,
		}, func(QueuedNotice) {
			select {
			case bgQueued <- struct{}{}:
			default:
			}
		})
		if acqErr == nil {
			orderCh <- "bg"
			sched.Release(LeaseRelease{RunID: g.RunID})
		}
	}()
	<-bgQueued

	// Foreground waiter enqueues SECOND, but must jump ahead of background waiter.
	go func() {
		g, _, acqErr := sched.Acquire(ctx, 3, LeaseRequest{
			Worktree:   "wt-fg",
			Class:      "heavy-js",
			Command:    "next build",
			Foreground: true,
		}, func(QueuedNotice) {
			select {
			case fgQueued <- struct{}{}:
			default:
			}
		})
		if acqErr == nil {
			orderCh <- "fg"
			sched.Release(LeaseRelease{RunID: g.RunID})
		}
	}()
	<-fgQueued

	// Release holder -> foreground waiter must be promoted first.
	sched.Release(LeaseRelease{RunID: holder.RunID})

	first := <-orderCh
	second := <-orderCh
	if first != "fg" || second != "bg" {
		t.Fatalf("promotion order = [%s, %s], want [fg, bg]", first, second)
	}
}

func TestSchedulerDedupCoalescingAndOutputMirroring(t *testing.T) {
	t.Parallel()

	cfg := config.Default()
	cfg.Classes["heavy-js"] = config.ClassConfig{
		Match:         []string{"npm run lint"},
		MaxConcurrent: 1,
		EstRAMMB:      1500,
		Dedup:         true,
	}

	sched := NewScheduler(
		func() config.Config { return cfg },
		func() osadapter.MemorySnapshot {
			return osadapter.MemorySnapshot{TotalBytes: 16 << 30, AvailableBytes: 8 << 30, Pressure: osadapter.PressureNormal}
		},
		NewRSSLearner(""),
		NewDedupRegistry(),
	)

	req := LeaseRequest{
		Worktree: "wt-a",
		Repo:     "acme-app",
		Class:    "heavy-js",
		Command:  "npm run lint",
		TreeSHA:  "abc123deadbeef",
		EnvHash:  "env1",
	}

	ctx := context.Background()
	grant1, sub1, err := sched.Acquire(ctx, 1, req, nil)
	if err != nil || sub1 != nil || grant1 == nil {
		t.Fatalf("primary acquire failed: grant=%v sub=%v err=%v", grant1, sub1, err)
	}

	// Publish one chunk BEFORE second caller attaches (tests backlog replay).
	sched.Dedup().Publish(grant1.RunID, OutputChunk{Stream: "stdout", Data: "line-1\n"})

	grant2, sub2, err := sched.Acquire(ctx, 2, req, nil)
	if err != nil || grant2 != nil || sub2 == nil {
		t.Fatalf("second caller should have dedup-attached: grant=%v sub=%v err=%v", grant2, sub2, err)
	}
	if sub2.RunID != grant1.RunID {
		t.Fatalf("dedup RunID = %q, want %q", sub2.RunID, grant1.RunID)
	}

	// Live chunk + exit.
	sched.Dedup().Publish(grant1.RunID, OutputChunk{Stream: "stderr", Data: "warn-2\n"})
	sched.Release(LeaseRelease{RunID: grant1.RunID, ExitCode: 0, PeakRSSMB: 900})

	var chunks []string
	exitCode := -1
	for ev := range sub2.Events {
		if ev.Chunk != nil {
			chunks = append(chunks, ev.Chunk.Stream+":"+ev.Chunk.Data)
		}
		if ev.Done {
			exitCode = ev.ExitCode
		}
	}

	if exitCode != 0 {
		t.Fatalf("exitCode = %d, want 0", exitCode)
	}
	if len(chunks) != 2 || chunks[0] != "stdout:line-1\n" || chunks[1] != "stderr:warn-2\n" {
		t.Fatalf("mirrored chunks = %v, want [stdout:line-1\\n stderr:warn-2\\n]", chunks)
	}
}

func TestRSSLearnerEMAConvergenceAndPersistence(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "stats.json")
	l := NewRSSLearner(path)
	key := StatsKey("acme-app", "backend-test", "pytest")

	ram0, _ := l.Estimate(key, 2000)
	if ram0 != 2000 {
		t.Fatalf("initial fallback estimate = %d, want 2000", ram0)
	}

	if err := l.Observe(key, 1000, 10*time.Second); err != nil {
		t.Fatalf("Observe 1 failed: %v", err)
	}
	if err := l.Observe(key, 1200, 12*time.Second); err != nil {
		t.Fatalf("Observe 2 failed: %v", err)
	}

	// Reload from disk into a fresh learner to verify persistence.
	reloaded := NewRSSLearner(path)
	ram, dur := reloaded.Estimate(key, 2000)
	if ram != 1070 {
		t.Fatalf("reloaded EMA peak RSS = %d, want 1070", ram)
	}
	if dur < 10.5 || dur > 11.0 {
		t.Fatalf("reloaded EMA duration = %.2f, want ~10.7", dur)
	}
}
