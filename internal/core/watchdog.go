package core

import (
	"sort"

	"github.com/vivekkhimani/t3-gov/internal/osadapter"
)

// Watchdog evaluates live host memory pressure and pauses/resumes overflow
// background slots (Slot >= 2). Slot 1 is NEVER demoted or paused.
type Watchdog struct {
	scheduler *Scheduler
	adapter   osadapter.OSAdapter
}

// NewWatchdog constructs a memory-pressure Watchdog.
func NewWatchdog(scheduler *Scheduler, adapter osadapter.OSAdapter) *Watchdog {
	return &Watchdog{
		scheduler: scheduler,
		adapter:   adapter,
	}
}

// Evaluate applies one memory-pressure decision step.
// On critical pressure: pauses the newest active overflow slot (Slot >= 2, PGID > 0).
// On normal pressure: resumes all paused overflow slots.
func (w *Watchdog) Evaluate(snap osadapter.MemorySnapshot) {
	if w.scheduler == nil || w.adapter == nil {
		return
	}

	leases := w.scheduler.ActiveLeasesSnapshot()

	switch snap.Pressure {
	case osadapter.PressureCritical:
		// Candidate pool: overflow slots (Slot >= 2) with a registered PGID and not yet paused.
		var candidates []ActiveLease
		for _, l := range leases {
			if l.Slot >= 2 && l.PGID > 0 && !l.Paused {
				candidates = append(candidates, l)
			}
		}
		if len(candidates) == 0 {
			return
		}
		// Pause the most recently started overflow slot first (lowest priority).
		sort.Slice(candidates, func(i, j int) bool {
			return candidates[i].StartedAt.After(candidates[j].StartedAt)
		})
		victim := candidates[0]
		if err := w.adapter.ApplyThrottle(victim.PGID, osadapter.TierPause); err == nil {
			w.scheduler.SetPaused(victim.RunID, true)
		}

	case osadapter.PressureNormal:
		for _, l := range leases {
			if l.Paused && l.PGID > 0 {
				if err := w.adapter.ApplyThrottle(l.PGID, osadapter.TierResume); err == nil {
					w.scheduler.SetPaused(l.RunID, false)
				}
			}
		}

	case osadapter.PressureWarn:
		// Keep paused jobs paused during warn; avoid thrashing until pressure returns to normal.
	}
}
