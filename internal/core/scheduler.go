package core

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vivekkhimani/t3-gov/internal/config"
	"github.com/vivekkhimani/t3-gov/internal/osadapter"
)

// LeaseRequest is sent by `gov run` over govd.sock to request admission.
type LeaseRequest struct {
	Worktree   string `json:"wt"`
	Repo       string `json:"repo"`
	Harness    string `json:"harness"`
	SessionPID int    `json:"session_pid"`
	Class      string `json:"class"`
	Command    string `json:"cmd"`
	CmdSig     string `json:"cmd_sig,omitempty"`
	TreeSHA    string `json:"tree_sha,omitempty"`
	EnvHash    string `json:"env_hash,omitempty"`
	EstRAMMB   int    `json:"est_ram_mb,omitempty"`
	Foreground bool   `json:"foreground,omitempty"`
}

// QueuedNotice is streamed every ~5s while a caller waits for a slot or RAM headroom.
type QueuedNotice struct {
	Position int    `json:"position"`
	HolderWT string `json:"holder_wt,omitempty"`
	ETASec   int    `json:"eta_sec"`
	Reason   string `json:"reason"`
}

// LeaseGrant is returned when govd atomically admits the caller and reserves RAM.
type LeaseGrant struct {
	RunID         string            `json:"run_id"`
	Class         string            `json:"class"`
	Slot          int               `json:"slot"` // 1 = primary (full speed), >=2 = overflow
	Tier          string            `json:"tier"` // "normal" | "background"
	ReservedRAMMB int               `json:"reserved_ram_mb"`
	EnvOverrides  map[string]string `json:"env_overrides,omitempty"`
	RewriteFlags  map[string]string `json:"rewrite_flags,omitempty"`
	JobserverFIFO string            `json:"jobserver_fifo,omitempty"`
}

// DedupAttached tells the client it coalesced onto an existing in-flight run.
type DedupAttached struct {
	RunID string `json:"run_id"`
}

// LeaseRelease is sent by `gov run` on normal completion.
type LeaseRelease struct {
	RunID     string `json:"run_id"`
	ExitCode  int    `json:"exit_code"`
	PeakRSSMB int    `json:"peak_rss_mb"`
}

// PGIDRegistration records the child process group created by `gov run`.
type PGIDRegistration struct {
	RunID string `json:"run_id"`
	PGID  int    `json:"pgid"`
}

// ActiveLease tracks an admitted in-flight run inside the scheduler.
type ActiveLease struct {
	RunID       string
	ConnID      uint64
	Class       string
	Worktree    string
	Repo        string
	StatsKey    string
	Slot        int
	Tier        osadapter.ThrottleTier
	ReservedMB  int
	PGID        int
	Paused      bool
	DedupActive bool
	StartedAt   time.Time
	EstDurSec   float64
}

type waiter struct {
	seq        uint64
	connID     uint64
	req        LeaseRequest
	statsKey   string
	estRAMMB   int
	estDurSec  float64
	foreground bool
	enqueuedAt time.Time
	grantedCh  chan *ActiveLease
}

// Scheduler implements Slice 4's anti-TOCTOU RAM ledger, weighted per-class
// slot queue (with foreground priority boost), peak-RSS learner, and run dedup.
type Scheduler struct {
	mu            sync.Mutex
	getConfig     func() config.Config
	getMemory     func() osadapter.MemorySnapshot
	learner       *RSSLearner
	dedup         *DedupRegistry
	jobserverFIFO func() string

	active     map[string]*ActiveLease // runID -> lease
	byConn     map[uint64]string       // connID -> runID
	classCount map[string]int          // class -> active count
	reservedMB int
	queue      []*waiter
	nextSeq    atomic.Uint64
	nextRunID  atomic.Uint64
	queueTick  time.Duration
}

// NewScheduler creates a Scheduler wired to config, memory, learner, and dedup.
func NewScheduler(
	getConfig func() config.Config,
	getMemory func() osadapter.MemorySnapshot,
	learner *RSSLearner,
	dedup *DedupRegistry,
) *Scheduler {
	if learner == nil {
		learner = NewRSSLearner("")
	}
	if dedup == nil {
		dedup = NewDedupRegistry()
	}
	return &Scheduler{
		getConfig:  getConfig,
		getMemory:  getMemory,
		learner:    learner,
		dedup:      dedup,
		active:     make(map[string]*ActiveLease),
		byConn:     make(map[uint64]string),
		classCount: make(map[string]int),
		queueTick:  5 * time.Second,
	}
}

// SetJobserverFIFOProvider wires the POSIX make jobserver path (Slice 5).
func (s *Scheduler) SetJobserverFIFOProvider(fn func() string) {
	s.mu.Lock()
	s.jobserverFIFO = fn
	s.mu.Unlock()
}

// Dedup returns the underlying DedupRegistry for output mirroring.
func (s *Scheduler) Dedup() *DedupRegistry {
	return s.dedup
}

// Acquire either attaches to an identical in-flight dedup run or atomically admits
// (or queues) req. While queued, onQueued is called immediately and every 5s.
func (s *Scheduler) Acquire(
	ctx context.Context,
	connID uint64,
	req LeaseRequest,
	onQueued func(QueuedNotice),
) (*LeaseGrant, *DedupSubscription, error) {
	cfg := s.getConfig()
	clsCfg, hasClass := cfg.Classes[req.Class]

	// 1. Check identical-run deduplication before touching slots or RAM.
	if hasClass && clsCfg.Dedup && req.TreeSHA != "" {
		dk := DedupKey{
			Repo:    req.Repo,
			TreeSHA: req.TreeSHA,
			Command: req.Command,
			EnvHash: req.EnvHash,
		}
		if sub, ok := s.dedup.TryAttach(dk); ok {
			return nil, sub, nil
		}
	}

	cmdSig := req.CmdSig
	if cmdSig == "" {
		cmdSig = req.Command
	}
	statsKey := StatsKey(req.Repo, req.Class, cmdSig)
	fallbackRAM := req.EstRAMMB
	if fallbackRAM <= 0 && hasClass {
		fallbackRAM = clsCfg.EstRAMMB
	}
	if fallbackRAM <= 0 {
		fallbackRAM = 512
	}
	estRAMMB, estDurSec := s.learner.Estimate(statsKey, fallbackRAM)

	s.mu.Lock()
	// Re-check dedup under lock to eliminate any race between two simultaneous bursts.
	if hasClass && clsCfg.Dedup && req.TreeSHA != "" {
		dk := DedupKey{
			Repo:    req.Repo,
			TreeSHA: req.TreeSHA,
			Command: req.Command,
			EnvHash: req.EnvHash,
		}
		if sub, ok := s.dedup.TryAttach(dk); ok {
			s.mu.Unlock()
			return nil, sub, nil
		}
	}

	if ok, _ := s.canAdmitLocked(cfg, req.Class, estRAMMB); ok && len(s.queue) == 0 {
		lease := s.admitLocked(cfg, connID, req, statsKey, estRAMMB, estDurSec)
		grant := s.buildGrantLocked(cfg, lease)
		s.mu.Unlock()
		return grant, nil, nil
	}

	w := &waiter{
		seq:        s.nextSeq.Add(1),
		connID:     connID,
		req:        req,
		statsKey:   statsKey,
		estRAMMB:   estRAMMB,
		estDurSec:  estDurSec,
		foreground: req.Foreground && cfg.Host.ForegroundPriority,
		enqueuedAt: time.Now(),
		grantedCh:  make(chan *ActiveLease, 1),
	}
	s.enqueueLocked(w)
	notice := s.noticeForLocked(cfg, w)
	tickDur := s.queueTick
	s.mu.Unlock()

	if onQueued != nil {
		onQueued(notice)
	}

	ticker := time.NewTicker(tickDur)
	defer ticker.Stop()

	for {
		select {
		case lease := <-w.grantedCh:
			s.mu.Lock()
			grant := s.buildGrantLocked(s.getConfig(), lease)
			s.mu.Unlock()
			return grant, nil, nil
		case <-ctx.Done():
			s.removeWaiter(w)
			return nil, nil, ctx.Err()
		case <-ticker.C:
			s.mu.Lock()
			s.promoteLocked()
			// Check if promotion just granted our waiter.
			select {
			case lease := <-w.grantedCh:
				grant := s.buildGrantLocked(s.getConfig(), lease)
				s.mu.Unlock()
				return grant, nil, nil
			default:
			}
			n := s.noticeForLocked(s.getConfig(), w)
			s.mu.Unlock()
			if onQueued != nil {
				onQueued(n)
			}
		}
	}
}

// RegisterPGID records the child process group ID for an active lease.
func (s *Scheduler) RegisterPGID(runID string, pgid int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	lease, ok := s.active[runID]
	if !ok {
		return false
	}
	lease.PGID = pgid
	return true
}

// Release frees the slot and RAM reservation, records peak RSS in the EMA learner,
// finishes any dedup flight, and promotes waiting callers.
func (s *Scheduler) Release(rel LeaseRelease) (*ActiveLease, bool) {
	s.mu.Lock()
	lease, ok := s.active[rel.RunID]
	if !ok {
		s.mu.Unlock()
		return nil, false
	}
	s.removeActiveLocked(lease)
	s.promoteLocked()
	s.mu.Unlock()

	if lease.DedupActive {
		s.dedup.Finish(lease.RunID, rel.ExitCode)
	}
	if rel.PeakRSSMB > 0 {
		_ = s.learner.Observe(lease.StatsKey, rel.PeakRSSMB, time.Since(lease.StartedAt))
	}
	return lease, true
}

// ReleaseByConn releases any active lease owned by connID (e.g. on socket EOF)
// and returns the released lease so the reaper can terminate -pgid.
func (s *Scheduler) ReleaseByConn(connID uint64) (*ActiveLease, bool) {
	s.mu.Lock()
	runID, ok := s.byConn[connID]
	if !ok {
		// Also purge any queued waiter belonging to this disconnected connection.
		s.removeWaitersByConnLocked(connID)
		s.mu.Unlock()
		return nil, false
	}
	lease := s.active[runID]
	s.removeActiveLocked(lease)
	s.promoteLocked()
	s.mu.Unlock()

	if lease != nil && lease.DedupActive {
		s.dedup.Finish(lease.RunID, 130)
	}
	return lease, lease != nil
}

// WakeQueue re-evaluates queued waiters (e.g. after memory pressure drops from critical to normal).
func (s *Scheduler) WakeQueue() {
	s.mu.Lock()
	s.promoteLocked()
	s.mu.Unlock()
}

// Stats returns live counts for DaemonSnapshot.
func (s *Scheduler) Stats() (activeLeases, queuedCount, reservedRAMMB int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.active), len(s.queue), s.reservedMB
}

// QueuedSummary describes one waiting caller in DaemonSnapshot.
type QueuedSummary struct {
	Position   int    `json:"position"`
	Class      string `json:"class"`
	Worktree   string `json:"worktree,omitempty"`
	Foreground bool   `json:"foreground,omitempty"`
	WaitSec    int64  `json:"wait_sec"`
}

// LeaseSummary describes one active lease in DaemonSnapshot.
type LeaseSummary struct {
	RunID      string `json:"run_id"`
	Class      string `json:"class"`
	Worktree   string `json:"worktree,omitempty"`
	Slot       int    `json:"slot"`
	Tier       string `json:"tier"`
	PGID       int    `json:"pgid,omitempty"`
	ReservedMB int    `json:"reserved_mb"`
	Paused     bool   `json:"paused,omitempty"`
	ElapsedSec int64  `json:"elapsed_sec"`
}

// DetailsSnapshot returns sorted active leases and queued waiters for `gov status` and `gov top`.
func (s *Scheduler) DetailsSnapshot() ([]LeaseSummary, []QueuedSummary) {
	s.mu.Lock()
	defer s.mu.Unlock()

	leases := make([]LeaseSummary, 0, len(s.active))
	for _, l := range s.active {
		leases = append(leases, LeaseSummary{
			RunID:      l.RunID,
			Class:      l.Class,
			Worktree:   l.Worktree,
			Slot:       l.Slot,
			Tier:       string(l.Tier),
			PGID:       l.PGID,
			ReservedMB: l.ReservedMB,
			Paused:     l.Paused,
			ElapsedSec: int64(time.Since(l.StartedAt).Seconds()),
		})
	}

	queue := make([]QueuedSummary, 0, len(s.queue))
	for i, w := range s.queue {
		queue = append(queue, QueuedSummary{
			Position:   i + 1,
			Class:      w.req.Class,
			Worktree:   w.req.Worktree,
			Foreground: w.foreground,
			WaitSec:    int64(time.Since(w.enqueuedAt).Seconds()),
		})
	}
	return leases, queue
}

// ActiveLeasesSnapshot returns copies of all currently active leases (used by Watchdog in Slice 5).
func (s *Scheduler) ActiveLeasesSnapshot() []ActiveLease {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ActiveLease, 0, len(s.active))
	for _, l := range s.active {
		out = append(out, *l)
	}
	return out
}

// SetPaused updates a lease's pause state (called by Watchdog on SIGSTOP/SIGCONT).
func (s *Scheduler) SetPaused(runID string, paused bool) {
	s.mu.Lock()
	if l, ok := s.active[runID]; ok {
		l.Paused = paused
	}
	s.mu.Unlock()
}

func (s *Scheduler) canAdmitLocked(cfg config.Config, class string, estRAMMB int) (bool, string) {
	maxConc := 2
	if cls, ok := cfg.Classes[class]; ok && cls.MaxConcurrent > 0 {
		maxConc = cls.MaxConcurrent
	}
	if s.classCount[class] >= maxConc {
		return false, fmt.Sprintf("class %s at max_concurrent=%d", class, maxConc)
	}

	mem := s.getMemory()
	if mem.Pressure == osadapter.PressureCritical {
		return false, "host memory pressure is critical"
	}

	// Anti-TOCTOU RAM ledger check: atomically verify (used + reserved + est) <= max_ratio * total.
	if mem.TotalBytes > 0 {
		totalMB := mem.TotalBytes / (1024 * 1024)
		usedMB := mem.UsedBytes / (1024 * 1024)
		budgetMB := uint64(float64(totalMB) * cfg.Host.MaxReservedRAMRatio)
		needMB := usedMB + uint64(max(s.reservedMB, 0)) + uint64(max(estRAMMB, 0))
		// Always allow at least 1 active run globally if pressure is not critical,
		// so a busy laptop with baseline OS usage never deadlocks completely.
		if len(s.active) > 0 && needMB > budgetMB {
			return false, fmt.Sprintf("ram budget exceeded (%d+%d+%d MB > %d MB)", usedMB, s.reservedMB, estRAMMB, budgetMB)
		}
	}

	return true, ""
}

func (s *Scheduler) admitLocked(
	cfg config.Config,
	connID uint64,
	req LeaseRequest,
	statsKey string,
	estRAMMB int,
	estDurSec float64,
) *ActiveLease {
	runID := fmt.Sprintf("run-%d", s.nextRunID.Add(1))
	slot := s.classCount[req.Class] + 1
	tier := osadapter.TierNormal
	if slot >= 2 && cfg.Host.OverflowMode != "none" {
		tier = osadapter.TierBackground
	}

	dedupActive := false
	if cls, ok := cfg.Classes[req.Class]; ok && cls.Dedup && req.TreeSHA != "" {
		s.dedup.Register(DedupKey{
			Repo:    req.Repo,
			TreeSHA: req.TreeSHA,
			Command: req.Command,
			EnvHash: req.EnvHash,
		}, runID)
		dedupActive = true
	}

	lease := &ActiveLease{
		RunID:       runID,
		ConnID:      connID,
		Class:       req.Class,
		Worktree:    req.Worktree,
		Repo:        req.Repo,
		StatsKey:    statsKey,
		Slot:        slot,
		Tier:        tier,
		ReservedMB:  estRAMMB,
		DedupActive: dedupActive,
		StartedAt:   time.Now(),
		EstDurSec:   estDurSec,
	}

	s.active[runID] = lease
	if connID > 0 {
		s.byConn[connID] = runID
	}
	s.classCount[req.Class]++
	s.reservedMB += estRAMMB
	return lease
}

func (s *Scheduler) buildGrantLocked(cfg config.Config, lease *ActiveLease) *LeaseGrant {
	env := make(map[string]string)
	var rewrites map[string]string

	if cls, ok := cfg.Classes[lease.Class]; ok {
		maps.Copy(env, cls.Env)
		// Apply overflow throttling env & flag rewrites ONLY on Slot 2+ so Slot 1 runs at full speed.
		if lease.Slot >= 2 {
			maps.Copy(env, cls.OverflowEnv)
			if len(cls.OverflowRewriteFlags) > 0 {
				rewrites = make(map[string]string, len(cls.OverflowRewriteFlags))
				maps.Copy(rewrites, cls.OverflowRewriteFlags)
			}
		}
	}

	var fifo string
	if cfg.Host.EnableMakeJobserver && s.jobserverFIFO != nil {
		fifo = s.jobserverFIFO()
	}

	return &LeaseGrant{
		RunID:         lease.RunID,
		Class:         lease.Class,
		Slot:          lease.Slot,
		Tier:          string(lease.Tier),
		ReservedRAMMB: lease.ReservedMB,
		EnvOverrides:  env,
		RewriteFlags:  rewrites,
		JobserverFIFO: fifo,
	}
}

func (s *Scheduler) enqueueLocked(w *waiter) {
	// Foreground waiters jump ahead of background waiters while preserving FIFO within each tier.
	if w.foreground {
		idx := len(s.queue)
		for i, cur := range s.queue {
			if !cur.foreground {
				idx = i
				break
			}
		}
		s.queue = append(s.queue, nil)
		copy(s.queue[idx+1:], s.queue[idx:])
		s.queue[idx] = w
		return
	}
	s.queue = append(s.queue, w)
}

func (s *Scheduler) removeWaiter(target *waiter) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, w := range s.queue {
		if w == target {
			s.queue = append(s.queue[:i], s.queue[i+1:]...)
			return
		}
	}
}

func (s *Scheduler) removeWaitersByConnLocked(connID uint64) {
	if connID == 0 {
		return
	}
	n := 0
	for _, w := range s.queue {
		if w.connID != connID {
			s.queue[n] = w
			n++
		}
	}
	s.queue = s.queue[:n]
}

func (s *Scheduler) removeActiveLocked(lease *ActiveLease) {
	if lease == nil {
		return
	}
	delete(s.active, lease.RunID)
	if lease.ConnID > 0 && s.byConn[lease.ConnID] == lease.RunID {
		delete(s.byConn, lease.ConnID)
	}
	if s.classCount[lease.Class] > 0 {
		s.classCount[lease.Class]--
	}
	s.reservedMB = max(s.reservedMB-lease.ReservedMB, 0)
}

func (s *Scheduler) promoteLocked() {
	cfg := s.getConfig()
	i := 0
	for i < len(s.queue) {
		w := s.queue[i]
		if ok, _ := s.canAdmitLocked(cfg, w.req.Class, w.estRAMMB); ok {
			s.queue = append(s.queue[:i], s.queue[i+1:]...)
			lease := s.admitLocked(cfg, w.connID, w.req, w.statsKey, w.estRAMMB, w.estDurSec)
			w.grantedCh <- lease
			continue
		}
		i++
	}
}

func (s *Scheduler) noticeForLocked(cfg config.Config, w *waiter) QueuedNotice {
	pos := 1
	for i, cur := range s.queue {
		if cur == w {
			pos = i + 1
			break
		}
	}
	_, reason := s.canAdmitLocked(cfg, w.req.Class, w.estRAMMB)

	var holderWT string
	var minRemSec float64
	for _, l := range s.active {
		if l.Class == w.req.Class || holderWT == "" {
			rem := max(l.EstDurSec-time.Since(l.StartedAt).Seconds(), 1)
			if holderWT == "" || rem < minRemSec {
				holderWT = l.Worktree
				minRemSec = rem
			}
		}
	}
	if minRemSec <= 0 {
		minRemSec = 10
	}

	return QueuedNotice{
		Position: pos,
		HolderWT: holderWT,
		ETASec:   int(minRemSec) * pos,
		Reason:   reason,
	}
}

// MarshalPayload encodes any RPC payload struct to json.RawMessage.
func MarshalPayload(v any) (json.RawMessage, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return raw, nil
}
