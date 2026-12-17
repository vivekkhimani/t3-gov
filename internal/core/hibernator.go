package core

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// DevServerSpec describes a tracked per-worktree dev server managed by Hibernator.
type DevServerSpec struct {
	Key         string            // e.g. "wt-a.frontend"
	Worktree    string            // worktree slug
	Dir         string            // working directory
	Command     []string          // e.g. ["npm", "run", "dev"]
	Env         map[string]string // worktree env vars (PORT, DATABASE_URL, ...)
	TargetAddr  string            // e.g. "127.0.0.1:13001"
	WakeTimeout time.Duration     // max wait for TCP readiness after wake (default 15s)
}

// DevServerStatus reports live state for a tracked dev server.
type DevServerStatus struct {
	Key        string    `json:"key"`
	Worktree   string    `json:"worktree"`
	TargetAddr string    `json:"target_addr"`
	Running    bool      `json:"running"`
	PGID       int       `json:"pgid,omitempty"`
	LastHit    time.Time `json:"last_hit"`
}

type trackedServer struct {
	spec    DevServerSpec
	pgid    int
	running bool
	lastHit time.Time
	doneCh  chan struct{}
	wakeMu  sync.Mutex // serializes concurrent wake-on-hit requests for this server
}

// Hibernator tracks worktree dev servers, stops idle ones after idleTTL (keeping DBs warm),
// and transparently wakes hibernated servers on first incoming proxy request.
type Hibernator struct {
	mu      sync.Mutex
	idleTTL time.Duration
	now     func() time.Time
	servers map[string]*trackedServer
}

// NewHibernator creates a Hibernator with idleTTL (defaults to 20m).
func NewHibernator(idleTTL time.Duration) *Hibernator {
	if idleTTL <= 0 {
		idleTTL = 20 * time.Minute
	}
	return &Hibernator{
		idleTTL: idleTTL,
		now:     time.Now,
		servers: make(map[string]*trackedServer),
	}
}

// Register adds or updates a dev server definition (initially hibernated until EnsureAwake or Touch).
func (h *Hibernator) Register(spec DevServerSpec) {
	if spec.WakeTimeout <= 0 {
		spec.WakeTimeout = 15 * time.Second
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if cur, ok := h.servers[spec.Key]; ok {
		cur.spec = spec
		return
	}
	h.servers[spec.Key] = &trackedServer{
		spec:    spec,
		lastHit: h.now(),
	}
}

// Touch records HTTP activity for key so it stays awake.
func (h *Hibernator) Touch(key string) {
	h.mu.Lock()
	if ts, ok := h.servers[key]; ok {
		ts.lastHit = h.now()
	}
	h.mu.Unlock()
}

// EnsureAwake starts the dev server if hibernated, waits until TargetAddr accepts TCP
// connections (up to WakeTimeout), and updates LastHit. Concurrent callers share one wake.
func (h *Hibernator) EnsureAwake(ctx context.Context, key string) (string, error) {
	h.mu.Lock()
	ts, ok := h.servers[key]
	if !ok {
		h.mu.Unlock()
		return "", fmt.Errorf("hibernator: unknown server %q", key)
	}
	ts.lastHit = h.now()
	if ts.running {
		addr := ts.spec.TargetAddr
		h.mu.Unlock()
		return addr, nil
	}
	h.mu.Unlock()

	ts.wakeMu.Lock()
	defer ts.wakeMu.Unlock()

	h.mu.Lock()
	if ts.running {
		ts.lastHit = h.now()
		addr := ts.spec.TargetAddr
		h.mu.Unlock()
		return addr, nil
	}
	spec := ts.spec
	h.mu.Unlock()

	if len(spec.Command) == 0 {
		return "", fmt.Errorf("hibernator: server %q has empty command", key)
	}

	cmd := exec.Command(spec.Command[0], spec.Command[1:]...) //nolint:noctx // managed via PGID lifecycle, outlives wake HTTP request
	if spec.Dir != "" {
		cmd.Dir = spec.Dir
	}
	env := os.Environ()
	for k, v := range spec.Env {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("hibernator: starting %s: %w", key, err)
	}

	pgid := cmd.Process.Pid
	doneCh := make(chan struct{})

	h.mu.Lock()
	ts.pgid = pgid
	ts.running = true
	ts.lastHit = h.now()
	ts.doneCh = doneCh
	h.mu.Unlock()

	go func() {
		_ = cmd.Wait()
		close(doneCh)
		h.mu.Lock()
		if ts.pgid == pgid {
			ts.running = false
			ts.pgid = 0
		}
		h.mu.Unlock()
	}()

	if err := waitForTCP(ctx, spec.TargetAddr, spec.WakeTimeout, doneCh); err != nil {
		_ = h.Hibernate(key)
		return "", fmt.Errorf("hibernator: waiting for %s (%s): %w", key, spec.TargetAddr, err)
	}
	return spec.TargetAddr, nil
}

// Hibernate stops a single tracked dev server cleanly via -pgid reaping.
func (h *Hibernator) Hibernate(key string) error {
	h.mu.Lock()
	ts, ok := h.servers[key]
	if !ok || !ts.running || ts.pgid <= 0 {
		h.mu.Unlock()
		return nil
	}
	pgid := ts.pgid
	doneCh := ts.doneCh
	ts.running = false
	ts.pgid = 0
	h.mu.Unlock()

	err := ReapPGID(pgid, DefaultReapGrace)
	if doneCh != nil {
		select {
		case <-doneCh:
		case <-time.After(4 * time.Second):
		}
	}
	return err
}

// SweepIdle hibernates all running dev servers whose LastHit is older than idleTTL.
// Returns the keys that were hibernated.
func (h *Hibernator) SweepIdle() []string {
	now := h.now()
	h.mu.Lock()
	var stale []string
	for key, ts := range h.servers {
		if ts.running && now.Sub(ts.lastHit) >= h.idleTTL {
			stale = append(stale, key)
		}
	}
	h.mu.Unlock()

	var stopped []string
	for _, key := range stale {
		if err := h.Hibernate(key); err == nil {
			stopped = append(stopped, key)
		}
	}
	return stopped
}

// Status returns a snapshot of all registered dev servers.
func (h *Hibernator) Status() []DevServerStatus {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]DevServerStatus, 0, len(h.servers))
	for _, ts := range h.servers {
		out = append(out, DevServerStatus{
			Key:        ts.spec.Key,
			Worktree:   ts.spec.Worktree,
			TargetAddr: ts.spec.TargetAddr,
			Running:    ts.running,
			PGID:       ts.pgid,
			LastHit:    ts.lastHit,
		})
	}
	return out
}

// StopAll hibernates every running dev server (called on daemon shutdown).
func (h *Hibernator) StopAll() {
	h.mu.Lock()
	keys := make([]string, 0, len(h.servers))
	for k, ts := range h.servers {
		if ts.running {
			keys = append(keys, k)
		}
	}
	h.mu.Unlock()
	for _, k := range keys {
		_ = h.Hibernate(k)
	}
}

func waitForTCP(ctx context.Context, addr string, timeout time.Duration, exited <-chan struct{}) error {
	deadline := time.Now().Add(timeout)
	var d net.Dialer
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-exited:
			return fmt.Errorf("process exited before listening on %s", addr)
		default:
		}
		dialCtx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
		conn, err := d.DialContext(dialCtx, "tcp", addr)
		cancel()
		if err == nil {
			_ = conn.Close()
			return nil
		}
		time.Sleep(40 * time.Millisecond)
	}
	return fmt.Errorf("timed out after %v waiting for %s", timeout, addr)
}
