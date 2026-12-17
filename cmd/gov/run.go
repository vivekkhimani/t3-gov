package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/vivekkhimani/t3-gov/internal/config"
	"github.com/vivekkhimani/t3-gov/internal/core"
	"github.com/vivekkhimani/t3-gov/internal/history"
	"github.com/vivekkhimani/t3-gov/internal/osadapter"
	"github.com/vivekkhimani/t3-gov/internal/telemetry"
)

func runWrappedCommand(ctx context.Context, args []string, stdout, stderr io.Writer, adapter osadapter.OSAdapter) (code int) {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	classFlag := fs.String("class", "default", "workload class name (e.g. backend-test, heavy-js, browser-e2e)")
	sockFlag := fs.String("socket", "", "govd Unix socket path")
	fgFlag := fs.Bool("foreground", false, "request foreground priority boost")
	harnessFlag := fs.String("harness", os.Getenv("GOV_HARNESS"), "calling harness identifier")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	cmdArgs := fs.Args()
	if len(cmdArgs) == 0 {
		_, _ = fmt.Fprintln(stderr, "Usage: gov run [--class=<name>] [--foreground] -- <command> [args...]")
		return 2
	}

	start := time.Now()
	var queued time.Time
	d := history.Daily{Commands: 1}
	defer func() {
		if code != 0 {
			d.Failures = 1
		}
		d.CommandMS = time.Since(start).Milliseconds()
		if !queued.IsZero() {
			d.Queued = 1
			if d.WaitMS == 0 {
				d.WaitMS = time.Since(queued).Milliseconds()
			}
		}
		history.Record(d)
	}()
	sockPath := *sockFlag
	if sockPath == "" {
		sockPath, _ = config.DefaultSocketPath()
	}

	cwd, _ := os.Getwd()
	wtInfo := telemetry.NewGitWorktreeResolver()(cwd)
	cmdLine := strings.Join(cmdArgs, " ")

	// Dial govd; if govd is not running, fall back cleanly to direct setpgid execution
	// so developer workflows never break when the daemon is stopped.
	dialCtx, dialCancel := context.WithTimeout(ctx, 250*time.Millisecond)
	client, dialErr := core.Dial(dialCtx, sockPath)
	dialCancel()

	var grant *core.LeaseGrant
	if dialErr == nil {
		defer func() { _ = client.Close() }()

		treeSHA := readQuickGitTreeSHA(ctx, cwd)
		lreq := core.LeaseRequest{
			Worktree:   wtInfo.Name,
			Repo:       wtInfo.Repo,
			Harness:    *harnessFlag,
			SessionPID: os.Getppid(),
			Class:      *classFlag,
			Command:    cmdLine,
			CmdSig:     deriveCmdSignature(*classFlag, cmdArgs),
			TreeSHA:    treeSHA,
			Foreground: *fgFlag,
		}
		rawParams, _ := core.MarshalPayload(lreq)
		if err := client.Send(core.RPCRequest{ID: "lease", Method: core.MethodAcquireLease, Params: rawParams}); err != nil {
			_, _ = fmt.Fprintf(stderr, "gov run: request failed: %v; retry when govd is available\n", err)
			return 1
		}
		for grant == nil {
			resp, err := client.Recv()
			if err != nil {
				_, _ = fmt.Fprintf(stderr, "gov run: lost connection before grant: %v; command did not start\n", err)
				return 1
			}
			if resp.ID != "lease" {
				_, _ = fmt.Fprintln(stderr, "gov run: unexpected lease response ID")
				return 1
			}
			switch resp.Type {
			case "queued":
				if queued.IsZero() {
					queued = time.Now()
				}
				var q core.QueuedNotice
				if json.Unmarshal(resp.Result, &q) == nil {
					_, _ = fmt.Fprintf(stderr, "[gov] queued pos=%d eta=%ds (%s)\n", q.Position, q.ETASec, q.Reason)
				}
			case "dedup":
				return streamDedupClient(client, stdout, stderr)
			case "granted":
				var g core.LeaseGrant
				if json.Unmarshal(resp.Result, &g) != nil || g.RunID == "" || g.Class != lreq.Class || g.Slot < 1 {
					_, _ = fmt.Fprintln(stderr, "gov run: invalid grant")
					return 1
				}
				grant = &g
				if !queued.IsZero() {
					d.WaitMS = time.Since(queued).Milliseconds()
					d.Queued = 1
					queued = time.Time{}
				}
			case "error":
				_, _ = fmt.Fprintf(stderr, "gov run: lease rejected: %s\n", resp.Error)
				return 1
			default:
				_, _ = fmt.Fprintf(stderr, "gov run: unexpected lease response %q\n", resp.Type)
				return 1
			}
		}
	}
	if grant != nil && len(grant.RewriteFlags) > 0 {
		cmdArgs = applyFlagRewrites(cmdArgs, grant.RewriteFlags)
	}

	return execInProcessGroup(ctx, cmdArgs, grant, client, stdout, stderr, adapter)
}

func streamDedupClient(client *core.IPCClient, stdout, stderr io.Writer) int {
	for {
		resp, err := client.Recv()
		if err != nil {
			return 1
		}
		switch resp.Type {
		case "output":
			var chunk core.OutputChunk
			if json.Unmarshal(resp.Result, &chunk) == nil {
				if chunk.Stream == "stderr" {
					_, _ = io.WriteString(stderr, chunk.Data)
				} else {
					_, _ = io.WriteString(stdout, chunk.Data)
				}
			}
		case "exit":
			var res struct {
				ExitCode int `json:"exit_code"`
			}
			if json.Unmarshal(resp.Result, &res) == nil {
				return res.ExitCode
			}
			return 0
		case "error":
			return 1
		}
	}
}

func execInProcessGroup(
	ctx context.Context,
	cmdArgs []string,
	grant *core.LeaseGrant,
	client *core.IPCClient,
	stdout, stderr io.Writer,
	adapter osadapter.OSAdapter,
) int {
	// Support shell strings passed as a single argument (e.g. `gov run -- "pytest -n auto"`).
	var cmd *exec.Cmd
	if len(cmdArgs) == 1 && strings.ContainsAny(cmdArgs[0], " \t|&;<>()$`\"'") {
		cmd = exec.CommandContext(ctx, "/bin/sh", "-c", cmdArgs[0])
	} else {
		cmd = exec.CommandContext(ctx, cmdArgs[0], cmdArgs[1:]...)
	}

	// Always set GOV_ACTIVE=1 to prevent recursive hook/shim wrapping.
	env := append(os.Environ(), "GOV_ACTIVE=1")
	if grant != nil {
		for k, v := range grant.EnvOverrides {
			env = append(env, k+"="+v)
		}
		if grant.JobserverFIFO != "" {
			makeflags := strings.TrimSpace(os.Getenv("MAKEFLAGS"))
			tokenFlag := "--jobserver-auth=fifo:" + grant.JobserverFIFO
			if !strings.Contains(makeflags, "--jobserver-auth") {
				if makeflags != "" {
					makeflags += " "
				}
				env = append(env, "MAKEFLAGS="+makeflags+tokenFlag)
			}
		}
	}
	cmd.Env = env
	cmd.Stdin = os.Stdin

	// Mirror stdout/stderr to govd for dedup subscribers when lease is active.
	if client != nil && grant != nil {
		cmd.Stdout = io.MultiWriter(stdout, &dedupWriter{client: client, runID: grant.RunID, stream: "stdout"})
		cmd.Stderr = io.MultiWriter(stderr, &dedupWriter{client: client, runID: grant.RunID, stream: "stderr"})
	} else {
		cmd.Stdout = stdout
		cmd.Stderr = stderr
	}

	// Isolate child tree in its own process group for zero-orphan reaping.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	if err := cmd.Start(); err != nil {
		_, _ = fmt.Fprintf(stderr, "gov run: starting %q: %v\n", cmdArgs[0], err)
		if client != nil && grant != nil {
			sendRelease(client, grant.RunID, 127, 0)
		}
		return 127
	}

	pgid := cmd.Process.Pid
	if client != nil && grant != nil {
		regRaw, _ := core.MarshalPayload(core.PGIDRegistration{RunID: grant.RunID, PGID: pgid})
		_ = client.Send(core.RPCRequest{ID: "pgid", Method: core.MethodRegisterPGID, Params: regRaw})
		if grant.Tier == string(osadapter.TierBackground) {
			_ = adapter.ApplyThrottle(pgid, osadapter.TierBackground)
		}
	}

	// Forward SIGINT/SIGTERM to the entire process group (-pgid).
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	doneCh := make(chan struct{})
	go func() {
		select {
		case <-sigCh:
			_ = core.ReapPGID(pgid, core.DefaultReapGrace)
		case <-doneCh:
		}
	}()

	waitErr := cmd.Wait()
	close(doneCh)
	signal.Stop(sigCh)

	exitCode := 0
	if waitErr != nil {
		var ee *exec.ExitError
		if errors.As(waitErr, &ee) {
			exitCode = ee.ExitCode()
		} else {
			exitCode = 1
		}
	}

	peakRSSMB := extractPeakRSSMB(cmd.ProcessState)
	if client != nil && grant != nil {
		sendRelease(client, grant.RunID, exitCode, peakRSSMB)
	}
	return exitCode
}

func sendRelease(client *core.IPCClient, runID string, exitCode, peakRSSMB int) {
	relRaw, _ := core.MarshalPayload(core.LeaseRelease{
		RunID:     runID,
		ExitCode:  exitCode,
		PeakRSSMB: peakRSSMB,
	})
	_, _ = client.Call(core.RPCRequest{ID: "rel", Method: core.MethodReleaseLease, Params: relRaw})
}

func extractPeakRSSMB(ps *os.ProcessState) int {
	if ps == nil {
		return 0
	}
	ru, ok := ps.SysUsage().(*syscall.Rusage)
	if !ok || ru == nil || ru.Maxrss <= 0 {
		return 0
	}
	// Darwin reports Rusage.Maxrss in bytes; Linux reports it in KiB.
	if runtime.GOOS == "darwin" {
		return int(ru.Maxrss / (1024 * 1024))
	}
	return int(ru.Maxrss / 1024)
}

func deriveCmdSignature(class string, cmdArgs []string) string {
	if len(cmdArgs) == 0 {
		return class
	}
	// When invoked via `sh -c "<compound cmd>"`, derive a stable signature from the inner command
	// so unrelated shell-wrapped commands don't share one `sh` EMA bucket.
	if (cmdArgs[0] == "sh" || cmdArgs[0] == "/bin/sh") && len(cmdArgs) >= 3 && cmdArgs[1] == "-c" {
		inner := cmdArgs[2]
		if idx := strings.LastIndex(inner, "&&"); idx >= 0 {
			inner = strings.TrimSpace(inner[idx+2:])
		}
		fields := strings.Fields(inner)
		if len(fields) > 0 {
			return filepath.Base(fields[0])
		}
	}
	return filepath.Base(cmdArgs[0])
}

func applyFlagRewrites(args []string, rewrites map[string]string) []string {
	joined := strings.Join(args, " ")
	changed := false
	for oldFlag, newFlag := range rewrites {
		if strings.Contains(joined, oldFlag) {
			joined = strings.ReplaceAll(joined, oldFlag, newFlag)
			changed = true
		}
	}
	if !changed {
		return args
	}
	if len(args) == 1 {
		return []string{joined}
	}
	return strings.Fields(joined)
}

func readQuickGitTreeSHA(ctx context.Context, dir string) string {
	if dir == "" {
		return ""
	}
	tCtx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	// Use HEAD commit + dirty status check; only dedup clean working trees so edits never coalesce falsely.
	headOut, err := exec.CommandContext(tCtx, "git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		return ""
	}
	statusOut, err := exec.CommandContext(tCtx, "git", "-C", dir, "status", "--porcelain").Output()
	if err != nil || len(bytes.TrimSpace(statusOut)) > 0 {
		return ""
	}
	return strings.TrimSpace(string(headOut)) + ":" + filepath.Base(dir)
}

type dedupWriter struct {
	client *core.IPCClient
	runID  string
	stream string
}

func (w *dedupWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	raw, _ := core.MarshalPayload(map[string]string{
		"run_id": w.runID,
		"stream": w.stream,
		"data":   string(p),
	})
	_ = w.client.Send(core.RPCRequest{Method: core.MethodPublishOutput, Params: raw})
	return len(p), nil
}
