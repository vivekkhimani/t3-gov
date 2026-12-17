package core

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/vivekkhimani/t3-gov/internal/config"

	"github.com/vivekkhimani/t3-gov/internal/osadapter"
)

// DaemonSnapshot is returned by the `snapshot` RPC (`gov status`, `gov top`).
type DaemonSnapshot struct {
	PID               int                      `json:"pid"`
	StartedAt         time.Time                `json:"started_at"`
	UptimeSec         int64                    `json:"uptime_sec"`
	SocketPath        string                   `json:"socket_path"`
	ActiveConnections int                      `json:"active_connections"`
	ActiveLeases      int                      `json:"active_leases"`
	QueuedCount       int                      `json:"queued_count"`
	ReservedRAMMB     int                      `json:"reserved_ram_mb"`
	Leases            []LeaseSummary           `json:"leases,omitempty"`
	Queue             []QueuedSummary          `json:"queue,omitempty"`
	Memory            osadapter.MemorySnapshot `json:"memory"`
	ConfigSources     []string                 `json:"config_sources,omitempty"`
	ClassCount        int                      `json:"class_count"`
	MaxRAMRatio       float64                  `json:"max_ram_ratio"`
	OverflowMode      string                   `json:"overflow_mode"`
}

// DaemonOptions configures a govd instance.
type DaemonOptions struct {
	SocketPath   string
	PIDPath      string
	StatsPath    string
	ConfigLoader *config.Loader
	OSAdapter    osadapter.OSAdapter
	MemPollEvery time.Duration
	OnReap       func(lease *ActiveLease)
	OnSample     func(osadapter.MemorySnapshot)
}

// Daemon manages the govd Unix socket server, PID file, cached memory state,
// scheduler, watchdog, jobserver, and hot-reloaded configuration.
type Daemon struct {
	opts      DaemonOptions
	server    *IPCServer
	scheduler *Scheduler
	watchdog  *Watchdog
	jobserver *Jobserver
	startedAt time.Time

	memMu      sync.RWMutex
	memSnap    osadapter.MemorySnapshot
	shutdownCh chan struct{}
	stopOnce   sync.Once
	wg         sync.WaitGroup
}

// NewDaemon constructs a govd Daemon with sensible defaults.
func NewDaemon(opts DaemonOptions) (*Daemon, error) {
	if opts.SocketPath == "" {
		p, err := config.DefaultSocketPath()
		if err != nil {
			return nil, err
		}
		opts.SocketPath = p
	}
	if opts.PIDPath == "" {
		p, err := config.DefaultPIDPath()
		if err != nil {
			return nil, err
		}
		opts.PIDPath = p
	}
	if opts.OSAdapter == nil {
		opts.OSAdapter = osadapter.New()
	}
	if opts.ConfigLoader == nil {
		userPath, _ := config.UserConfigPath()
		opts.ConfigLoader = config.NewLoader(userPath, "")
	}
	if opts.MemPollEvery <= 0 {
		opts.MemPollEvery = 1 * time.Second
	}
	if opts.StatsPath == "" {
		opts.StatsPath, _ = DefaultStatsPath()
	}
	if opts.OnReap == nil {
		opts.OnReap = func(lease *ActiveLease) {
			if lease != nil && lease.PGID > 0 {
				go func(pgid int) {
					_ = ReapPGID(pgid, DefaultReapGrace)
				}(lease.PGID)
			}
		}
	}

	d := &Daemon{
		opts:       opts,
		startedAt:  time.Now(),
		shutdownCh: make(chan struct{}),
	}
	d.scheduler = NewScheduler(
		d.currentConfig,
		d.currentMemory,
		NewRSSLearner(opts.StatsPath),
		NewDedupRegistry(),
	)
	d.watchdog = NewWatchdog(d.scheduler, opts.OSAdapter)
	d.server = NewIPCServer(opts.SocketPath, d.handleRPC, d.onConnClose)
	return d, nil
}

// Scheduler exposes the daemon's admission engine.
func (d *Daemon) Scheduler() *Scheduler {
	return d.scheduler
}

func (d *Daemon) currentConfig() config.Config {
	cfg, err := d.opts.ConfigLoader.Current()
	if err != nil {
		return config.Default()
	}
	return cfg
}

func (d *Daemon) currentMemory() osadapter.MemorySnapshot {
	d.memMu.RLock()
	defer d.memMu.RUnlock()
	return d.memSnap
}

// Start binds the Unix socket, writes the PID file, warms the memory cache,
// and begins serving requests. Call Shutdown() or cancel ctx to stop.
func (d *Daemon) Start(ctx context.Context) error {
	// Prime memory snapshot before accepting so the very first `gov status` returns in <5ms.
	primeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	if snap, err := d.opts.OSAdapter.MemoryState(primeCtx); err == nil {
		d.memMu.Lock()
		d.memSnap = snap
		d.memMu.Unlock()
	}
	cancel()

	if err := d.server.Listen(ctx); err != nil {
		return err
	}
	if d.currentConfig().Host.EnableMakeJobserver {
		fifoPath := filepath.Join(filepath.Dir(d.opts.SocketPath), "jobserver.fifo")
		if js, jsErr := StartJobserver(fifoPath, 0); jsErr == nil {
			d.jobserver = js
			d.scheduler.SetJobserverFIFOProvider(d.jobserver.Path)
		}
	}
	if err := writePIDFile(d.opts.PIDPath, os.Getpid()); err != nil {
		_ = d.jobserver.Close()
		_ = d.server.Close()
		return err
	}

	d.wg.Add(1)
	go d.memRefreshLoop(ctx)
	return nil
}

// Run starts the daemon and blocks until ctx is canceled or a shutdown RPC arrives.
func (d *Daemon) Run(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	if err := d.Start(runCtx); err != nil {
		return err
	}

	select {
	case <-runCtx.Done():
	case <-d.shutdownCh:
		cancel()
	}

	return d.Shutdown()
}

// Shutdown gracefully stops the IPC server, background loops, and removes the PID file.
func (d *Daemon) Shutdown() error {
	var err error
	d.stopOnce.Do(func() {
		close(d.shutdownCh)
		err = d.server.Close()
		d.wg.Wait()
		_ = d.jobserver.Close()
		_ = os.Remove(d.opts.PIDPath)
	})
	return err
}

// SocketPath returns the bound Unix socket path.
func (d *Daemon) SocketPath() string {
	return d.opts.SocketPath
}

// Snapshot builds a point-in-time status snapshot without blocking on OS syscalls.
func (d *Daemon) Snapshot() DaemonSnapshot {
	d.memMu.RLock()
	mem := d.memSnap
	d.memMu.RUnlock()

	cfg, err := d.opts.ConfigLoader.Current()
	if err != nil {
		cfg = config.Default()
	}

	activeLeases, queuedCount, reservedMB := d.scheduler.Stats()
	leases, queue := d.scheduler.DetailsSnapshot()

	return DaemonSnapshot{
		PID:               os.Getpid(),
		StartedAt:         d.startedAt,
		UptimeSec:         int64(time.Since(d.startedAt).Seconds()),
		SocketPath:        d.opts.SocketPath,
		ActiveConnections: d.server.ActiveConnections(),
		ActiveLeases:      activeLeases,
		QueuedCount:       queuedCount,
		ReservedRAMMB:     reservedMB,
		Leases:            leases,
		Queue:             queue,
		Memory:            mem,
		ConfigSources:     cfg.Sources,
		ClassCount:        len(cfg.Classes),
		MaxRAMRatio:       cfg.Host.MaxReservedRAMRatio,
		OverflowMode:      cfg.Host.OverflowMode,
	}
}

func (d *Daemon) memRefreshLoop(ctx context.Context) {
	defer d.wg.Done()
	ticker := time.NewTicker(d.opts.MemPollEvery)
	defer ticker.Stop()
	var nextSample time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.shutdownCh:
			return
		case <-ticker.C:
			pollCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
			snap, err := d.opts.OSAdapter.MemoryState(pollCtx)
			cancel()
			if err == nil {
				d.memMu.Lock()
				d.memSnap = snap
				d.memMu.Unlock()
				d.watchdog.Evaluate(snap)
				d.scheduler.WakeQueue()
				if now := time.Now(); d.opts.OnSample != nil && !now.Before(nextSample) {
					d.opts.OnSample(snap)
					nextSample = now.Add(time.Minute)
				}
			}
		}
	}
}

func (d *Daemon) handleRPC(_ context.Context, conn *ClientConn, req RPCRequest) {
	switch req.Method {
	case MethodPing:
		_ = conn.Send(RPCResponse{ID: req.ID, Type: "ok", Result: json.RawMessage(`{"pong":true}`)})
	case MethodSnapshot:
		snap := d.Snapshot()
		raw, err := json.Marshal(snap)
		if err != nil {
			_ = conn.Send(RPCResponse{ID: req.ID, Type: "error", Error: err.Error()})
			return
		}
		_ = conn.Send(RPCResponse{ID: req.ID, Type: "ok", Result: raw})
	case MethodShutdown:
		_ = conn.Send(RPCResponse{ID: req.ID, Type: "ok", Result: json.RawMessage(`{"stopping":true}`)})
		d.requestShutdown()
	case MethodAcquireLease:
		var lreq LeaseRequest
		if err := json.Unmarshal(req.Params, &lreq); err != nil {
			_ = conn.Send(RPCResponse{ID: req.ID, Type: "error", Error: fmt.Sprintf("invalid acquire_lease params: %v", err)})
			return
		}
		d.wg.Add(1)
		go func() {
			defer d.wg.Done()
			d.serveAcquireLease(conn, req.ID, lreq)
		}()
	case MethodRegisterPGID:
		var reg PGIDRegistration
		if err := json.Unmarshal(req.Params, &reg); err != nil {
			_ = conn.Send(RPCResponse{ID: req.ID, Type: "error", Error: fmt.Sprintf("invalid register_pgid params: %v", err)})
			return
		}
		if !d.scheduler.RegisterPGID(reg.RunID, reg.PGID) {
			_ = conn.Send(RPCResponse{ID: req.ID, Type: "error", Error: fmt.Sprintf("unknown run_id %q", reg.RunID)})
			return
		}
		_ = conn.Send(RPCResponse{ID: req.ID, Type: "ok"})
	case MethodPublishOutput:
		var payload struct {
			RunID  string `json:"run_id"`
			Stream string `json:"stream"`
			Data   string `json:"data"`
		}
		if err := json.Unmarshal(req.Params, &payload); err == nil {
			d.scheduler.Dedup().Publish(payload.RunID, OutputChunk{Stream: payload.Stream, Data: payload.Data})
		}
	case MethodReleaseLease:
		var rel LeaseRelease
		if err := json.Unmarshal(req.Params, &rel); err != nil {
			_ = conn.Send(RPCResponse{ID: req.ID, Type: "error", Error: fmt.Sprintf("invalid release_lease params: %v", err)})
			return
		}
		d.scheduler.Release(rel)
		_ = conn.Send(RPCResponse{ID: req.ID, Type: "ok"})
	default:
		_ = conn.Send(RPCResponse{ID: req.ID, Type: "error", Error: fmt.Sprintf("unknown method %q", req.Method)})
	}
}

func (d *Daemon) serveAcquireLease(conn *ClientConn, reqID string, lreq LeaseRequest) {
	acqCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-conn.Done():
			cancel()
		case <-d.shutdownCh:
			cancel()
		case <-acqCtx.Done():
		}
	}()

	grant, sub, err := d.scheduler.Acquire(acqCtx, conn.ID, lreq, func(n QueuedNotice) {
		raw, _ := MarshalPayload(n)
		_ = conn.Send(RPCResponse{ID: reqID, Type: "queued", Result: raw})
	})
	if err != nil {
		_ = conn.Send(RPCResponse{ID: reqID, Type: "error", Error: err.Error()})
		return
	}

	if sub != nil {
		defer sub.Cancel()
		raw, _ := MarshalPayload(DedupAttached{RunID: sub.RunID})
		_ = conn.Send(RPCResponse{ID: reqID, Type: "dedup", Result: raw})
		for {
			select {
			case <-conn.Done():
				return
			case <-d.shutdownCh:
				return
			case ev, ok := <-sub.Events:
				if !ok {
					return
				}
				if ev.Chunk != nil {
					cRaw, _ := MarshalPayload(ev.Chunk)
					_ = conn.Send(RPCResponse{ID: reqID, Type: "output", Result: cRaw})
				}
				if ev.Done {
					eRaw, _ := MarshalPayload(map[string]int{"exit_code": ev.ExitCode})
					_ = conn.Send(RPCResponse{ID: reqID, Type: "exit", Result: eRaw})
					return
				}
			}
		}
	}

	raw, _ := MarshalPayload(grant)
	_ = conn.Send(RPCResponse{ID: reqID, Type: "granted", Result: raw})
}

func (d *Daemon) onConnClose(connID uint64) {
	if lease, ok := d.scheduler.ReleaseByConn(connID); ok && lease != nil && d.opts.OnReap != nil {
		d.opts.OnReap(lease)
	}
}

func (d *Daemon) requestShutdown() {
	select {
	case <-d.shutdownCh:
	default:
		// Signal Run() without racing Shutdown()'s stopOnce.
		go func() {
			_ = d.Shutdown()
		}()
	}
}

func writePIDFile(path string, pid int) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("creating pid dir: %w", err)
	}
	return os.WriteFile(path, []byte(strconv.Itoa(pid)+"\n"), 0o600)
}

// QuerySnapshot dials socketPath and returns the daemon's live snapshot plus RTT.
func QuerySnapshot(ctx context.Context, socketPath string) (DaemonSnapshot, time.Duration, error) {
	start := time.Now()
	client, err := Dial(ctx, socketPath)
	if err != nil {
		return DaemonSnapshot{}, 0, err
	}
	defer func() { _ = client.Close() }()

	resp, err := client.Call(RPCRequest{ID: "1", Method: MethodSnapshot})
	if err != nil {
		return DaemonSnapshot{}, 0, fmt.Errorf("querying snapshot: %w", err)
	}
	if resp.Type == "error" {
		return DaemonSnapshot{}, 0, fmt.Errorf("daemon error: %s", resp.Error)
	}

	var snap DaemonSnapshot
	if err := json.Unmarshal(resp.Result, &snap); err != nil {
		return DaemonSnapshot{}, 0, fmt.Errorf("decoding snapshot: %w", err)
	}
	return snap, time.Since(start), nil
}

// RequestShutdown dials socketPath and asks govd to shut down cleanly.
func RequestShutdown(ctx context.Context, socketPath string) error {
	client, err := Dial(ctx, socketPath)
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()

	resp, err := client.Call(RPCRequest{ID: "1", Method: MethodShutdown})
	if err != nil {
		return err
	}
	if resp.Type == "error" {
		return fmt.Errorf("shutdown failed: %s", resp.Error)
	}
	return nil
}
