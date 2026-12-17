// Command gov is the local CLI and daemon entrypoint for t3-gov.
//
// Plane separation invariant (CLAUDE.md #2): cmd/gov MUST compile with zero
// cloud SDK or Terraform dependencies.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"time"

	"github.com/vivekkhimani/t3-gov/internal/osadapter"
)

// Populated at build time via -ldflags.
var (
	version   = "dev"
	commit    = "none"
	buildDate = "unknown"
)

type versionReport struct {
	Version    string  `json:"version"`
	Commit     string  `json:"commit"`
	BuildDate  string  `json:"build_date"`
	OS         string  `json:"os"`
	Arch       string  `json:"arch"`
	GoVersion  string  `json:"go_version"`
	TotalGB    float64 `json:"total_gb"`
	AvailGB    float64 `json:"avail_gb"`
	UsedGB     float64 `json:"used_gb"`
	SwapUsedGB float64 `json:"swap_used_gb"`
	Pressure   string  `json:"pressure"`
}

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr, osadapter.New()))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, adapter osadapter.OSAdapter) int {
	if len(args) == 0 {
		printUsage(stdout)
		return 0
	}

	sub := args[0]
	subArgs := args[1:]

	switch sub {
	case "-h", "--help", "help":
		printUsage(stdout)
		return 0
	case "version", "--version", "-v":
		return runVersion(ctx, subArgs, stdout, stderr, adapter)
	case "history":
		return runHistory(subArgs, stdout, stderr)
	case "doctor":
		return runDoctor(ctx, subArgs, stdout, stderr, adapter)
	case "init":
		return runInit(subArgs, stdout, stderr)
	case "top":
		return runTop(ctx, subArgs, stdout, stderr, adapter)
	case "daemon":
		return runDaemon(ctx, subArgs, stdout, stderr, adapter)
	case "status":
		return runStatus(ctx, subArgs, stdout, stderr)
	case "run":
		return runWrappedCommand(ctx, subArgs, stdout, stderr, adapter)
	case "reap":
		return runReap(ctx, subArgs, stdout, stderr)
	case "hook":
		return runHook(subArgs, os.Stdin, stdout, stderr)
	case "install":
		return runInstall(subArgs, stdout, stderr)
	case "wt":
		return runWorktree(ctx, subArgs, stdout, stderr)
	case "mcp-mux":
		return runMCPMux(ctx, subArgs, os.Stdin, stdout, stderr)
	default:
		_, _ = fmt.Fprintf(stderr, "gov: unknown subcommand %q\n\n", sub)
		printUsage(stderr)
		return 2
	}
}

func runVersion(ctx context.Context, args []string, stdout, stderr io.Writer, adapter osadapter.OSAdapter) int {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "output version and host memory state as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	memCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	snap, err := adapter.MemoryState(memCtx)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gov version: reading host memory state: %v\n", err)
		return 1
	}

	report := versionReport{
		Version:    version,
		Commit:     commit,
		BuildDate:  buildDate,
		OS:         runtime.GOOS,
		Arch:       runtime.GOARCH,
		GoVersion:  runtime.Version(),
		TotalGB:    round2(snap.TotalGB()),
		AvailGB:    round2(snap.AvailableGB()),
		UsedGB:     round2(snap.UsedGB()),
		SwapUsedGB: round2(snap.SwapUsedGB()),
		Pressure:   string(snap.Pressure),
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			_, _ = fmt.Fprintf(stderr, "gov version: encoding json: %v\n", err)
			return 1
		}
		return 0
	}

	_, _ = fmt.Fprintf(stdout, "gov %s (%s/%s, %s, commit=%s)\n",
		report.Version, report.OS, report.Arch, report.GoVersion, report.Commit)
	_, _ = fmt.Fprintf(stdout, "memory: avail=%.2f GB / total=%.2f GB (used=%.2f GB, swap_used=%.2f GB, pressure=%s)\n",
		report.AvailGB, report.TotalGB, report.UsedGB, report.SwapUsedGB, report.Pressure)
	return 0
}

func printUsage(w io.Writer) {
	_, _ = fmt.Fprint(w, `gov — shared development services and host diagnostics for T3 Code worktrees

Usage:
  gov <command> [flags]

Commands:
  version    Print version, OS/arch, and live host memory state
  history    Local daily measurements (enable|disable|clear, --days N --offset N --json)
  doctor     Read-only process attribution and RAM waste audit (--fix-hygiene to exclude worktrees)
  init       Auto-detect stack (Compose, Node, Python, Go, Rust, Rails) and scaffold gov.toml
  top        Live TUI grouped by harness, session, and worktree
  daemon     Manage govd local resource governor daemon (start|stop|status|run)
  status     Query live govd daemon status (<5ms over govd.sock)
  run        Execute a command under a govd lease & setpgid process group
  reap       Inspect (--dry-run) or terminate (--apply) PPID=1 dev orphans
  hook       <10ms PreToolUse command classifier/rewriter (pre-tool)
  install    Idempotently wire harness hooks, execpolicy rules, and PATH shims
  wt         Prepare and use checkout resources (up|exec|env|list|down --destroy)
  mcp-mux    Multiplex stateless stdio MCP servers across harnesses (1 backend -> N clients)
`)
}

func round2(v float64) float64 {
	return float64(int64(v*100+0.5)) / 100
}
