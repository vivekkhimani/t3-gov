package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/vivekkhimani/t3-gov/internal/config"
	"github.com/vivekkhimani/t3-gov/internal/core"
	"github.com/vivekkhimani/t3-gov/internal/history"
	"github.com/vivekkhimani/t3-gov/internal/osadapter"
)

func runDaemon(ctx context.Context, args []string, stdout, stderr io.Writer, adapter osadapter.OSAdapter) int {
	if len(args) < 1 {
		_, _ = fmt.Fprintln(stderr, "Usage: gov daemon <start|stop|status|run> [flags]")
		return 2
	}

	sub := args[0]
	subArgs := args[1:]

	switch sub {
	case "run":
		return runDaemonForeground(ctx, subArgs, stdout, stderr, adapter)
	case "start":
		return runDaemonStart(ctx, subArgs, stdout, stderr, adapter)
	case "stop":
		return runDaemonStop(ctx, subArgs, stdout, stderr)
	case "status":
		return runStatus(ctx, subArgs, stdout, stderr)
	default:
		_, _ = fmt.Fprintf(stderr, "gov daemon: unknown action %q (want start|stop|status|run)\n", sub)
		return 2
	}
}

func runDaemonForeground(ctx context.Context, args []string, stdout, stderr io.Writer, adapter osadapter.OSAdapter) int {
	fs := flag.NewFlagSet("daemon run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	sockFlag := fs.String("socket", "", "Unix socket path (default ~/.local/run/govd.sock)")
	pidFlag := fs.String("pid", "", "PID file path (default ~/.local/run/govd.pid)")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	userCfg, _ := config.UserConfigPath()
	cwd, _ := os.Getwd()
	repoCfg := config.FindRepoConfig(cwd)

	d, err := core.NewDaemon(core.DaemonOptions{
		SocketPath:   *sockFlag,
		PIDPath:      *pidFlag,
		ConfigLoader: config.NewLoader(userCfg, repoCfg),
		OSAdapter:    adapter,
		OnSample:     history.Sample,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gov daemon run: %v\n", err)
		return 1
	}

	runCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	_, _ = fmt.Fprintf(stdout, "govd listening on %s (pid=%d)\n", d.SocketPath(), os.Getpid())
	if err := d.Run(runCtx); err != nil {
		_, _ = fmt.Fprintf(stderr, "gov daemon run: %v\n", err)
		return 1
	}
	return 0
}

func runDaemonStart(ctx context.Context, args []string, stdout, stderr io.Writer, adapter osadapter.OSAdapter) int {
	fs := flag.NewFlagSet("daemon start", flag.ContinueOnError)
	fs.SetOutput(stderr)
	installOnly := fs.Bool("install-service", true, "install launchd/systemd user service unit")
	sockFlag := fs.String("socket", "", "Unix socket path (default ~/.local/run/govd.sock)")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	sockPath := *sockFlag
	if sockPath == "" {
		var err error
		sockPath, err = config.DefaultSocketPath()
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "gov daemon start: %v\n", err)
			return 1
		}
	}

	// If already running, report cleanly instead of failing.
	probeCtx, probeCancel := context.WithTimeout(ctx, 250*time.Millisecond)
	snap, rtt, err := core.QuerySnapshot(probeCtx, sockPath)
	probeCancel()
	if err == nil {
		_, _ = fmt.Fprintf(stdout, "govd already running (pid=%d, socket=%s, rtt=%s)\n",
			snap.PID, snap.SocketPath, rtt.Round(100*time.Microsecond))
		return 0
	}

	binPath, err := os.Executable()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gov daemon start: resolving executable: %v\n", err)
		return 1
	}
	home, _ := os.UserHomeDir()
	logPath := filepath.Join(home, ".local", "state", "gov", "govd.log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		_, _ = fmt.Fprintf(stderr, "gov daemon start: creating log dir: %v\n", err)
		return 1
	}

	if *installOnly {
		spec := osadapter.ServiceSpec{
			Name:        "dev.t3gov.govd",
			Description: "t3-gov local resource governor daemon (govd)",
			BinaryPath:  binPath,
			Args:        []string{"daemon", "run", "--socket", sockPath},
			LogPath:     logPath,
			Env:         map[string]string{"PATH": os.Getenv("PATH")},
		}
		if err := adapter.InstallService(spec); err != nil {
			_, _ = fmt.Fprintf(stderr, "gov daemon start: warning installing service: %v\n", err)
		}
	}

	// Start detached daemon process directly so startup works reliably both with and without launchctl/systemd.
	if err := startDetachedDaemon(ctx, binPath, sockPath, logPath); err != nil {
		_, _ = fmt.Fprintf(stderr, "gov daemon start: %v\n", err)
		return 1
	}

	// Wait up to 3s for govd.sock to answer snapshot RPC.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		qCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
		s, qRTT, qErr := core.QuerySnapshot(qCtx, sockPath)
		cancel()
		if qErr == nil {
			_, _ = fmt.Fprintf(stdout, "govd started (pid=%d, socket=%s, rtt=%s, log=%s)\n",
				s.PID, s.SocketPath, qRTT.Round(100*time.Microsecond), logPath)
			return 0
		}
		time.Sleep(50 * time.Millisecond)
	}

	_, _ = fmt.Fprintf(stderr, "gov daemon start: timed out waiting for %s (check %s)\n", sockPath, logPath)
	return 1
}

func startDetachedDaemon(ctx context.Context, binPath, sockPath, logPath string) error {
	//nolint:gosec // logPath is created inside ~/.local/state/gov
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("opening log %s: %w", logPath, err)
	}
	defer func() { _ = logFile.Close() }()

	// If on macOS/Linux, launch a detached background process in its own session so it outlives the CLI.
	_ = ctx
	cmd := exec.Command(binPath, "daemon", "run", "--socket", sockPath) //nolint:noctx // detached daemon outlives caller context
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Stdin = nil
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("spawning govd: %w", err)
	}
	return cmd.Process.Release()
}

func runDaemonStop(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("daemon stop", flag.ContinueOnError)
	fs.SetOutput(stderr)
	sockFlag := fs.String("socket", "", "Unix socket path (default ~/.local/run/govd.sock)")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	sockPath := *sockFlag
	if sockPath == "" {
		var err error
		sockPath, err = config.DefaultSocketPath()
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "gov daemon stop: %v\n", err)
			return 1
		}
	}

	stopCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := core.RequestShutdown(stopCtx, sockPath); err != nil {
		_, _ = fmt.Fprintf(stderr, "gov daemon stop: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "govd stopped (%s)\n", sockPath)
	return 0
}

func runStatus(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	sockFlag := fs.String("socket", "", "Unix socket path (default ~/.local/run/govd.sock)")
	asJSON := fs.Bool("json", false, "output daemon status as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	sockPath := *sockFlag
	if sockPath == "" {
		var err error
		sockPath, err = config.DefaultSocketPath()
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "gov status: %v\n", err)
			return 1
		}
	}

	qCtx, cancel := context.WithTimeout(ctx, 1*time.Second)
	defer cancel()
	snap, rtt, err := core.QuerySnapshot(qCtx, sockPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "govd is not running at %s (%v)\nRun `gov daemon start` to start it.\n", sockPath, err)
		return 1
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(snap); err != nil {
			_, _ = fmt.Fprintf(stderr, "gov status: encoding json: %v\n", err)
			return 1
		}
		return 0
	}

	st := styleFor(stdout)
	_, _ = fmt.Fprintf(stdout, "%s %s · pid=%d · uptime=%ds · rtt=%s\n",
		st.bold("govd"), st.green("running"), snap.PID, snap.UptimeSec, rtt.Round(100*time.Microsecond))
	_, _ = fmt.Fprintf(stdout, "socket:   %s\n", snap.SocketPath)
	_, _ = fmt.Fprintf(stdout, "memory:   %s  used=%.2f / %.2f GB (avail=%.2f GB, swap=%.2f GB, pressure=%s)\n",
		st.ramBar(snap.Memory.UsedBytes, snap.Memory.TotalBytes, 14),
		snap.Memory.UsedGB(), snap.Memory.TotalGB(), snap.Memory.AvailableGB(), snap.Memory.SwapUsedGB(),
		st.pressure(snap.Memory.Pressure))
	_, _ = fmt.Fprintf(stdout, "governor: leases=%d · queued=%d · reserved_ram=%d MB · classes=%d · overflow=%s · max_ram_ratio=%.2f\n",
		snap.ActiveLeases, snap.QueuedCount, snap.ReservedRAMMB, snap.ClassCount, snap.OverflowMode, snap.MaxRAMRatio)

	if len(snap.Leases) > 0 {
		_, _ = fmt.Fprintln(stdout, "\n"+st.bold("ACTIVE LEASES"))
		tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "RUN\tCLASS\tSLOT\tTIER\tPGID\tWORKTREE\tRAM\tELAPSED\tSTATE")
		for _, l := range snap.Leases {
			wt := l.Worktree
			if wt == "" {
				wt = "-"
			}
			state := "running"
			if l.Paused {
				state = "paused"
			}
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%d\t%s\t%d MB\t%ds\t%s\n",
				l.RunID, l.Class, l.Slot, l.Tier, l.PGID, wt, l.ReservedMB, l.ElapsedSec, state)
		}
		_ = tw.Flush()
	}

	if len(snap.Queue) > 0 {
		_, _ = fmt.Fprintln(stdout, "\n"+st.bold("WAITING QUEUE"))
		tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "POS\tCLASS\tWORKTREE\tPRIORITY\tWAIT")
		for _, q := range snap.Queue {
			wt := q.Worktree
			if wt == "" {
				wt = "-"
			}
			prio := "normal"
			if q.Foreground {
				prio = "foreground"
			}
			_, _ = fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%ds\n", q.Position, q.Class, wt, prio, q.WaitSec)
		}
		_ = tw.Flush()
	}
	return 0
}
