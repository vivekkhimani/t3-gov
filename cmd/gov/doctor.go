package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/vivekkhimani/t3-gov/internal/config"
	"github.com/vivekkhimani/t3-gov/internal/core"
	"github.com/vivekkhimani/t3-gov/internal/osadapter"
	"github.com/vivekkhimani/t3-gov/internal/telemetry"
)

func runDoctor(ctx context.Context, args []string, stdout, stderr io.Writer, adapter osadapter.OSAdapter) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "output doctor report as JSON")
	fixHygiene := fs.Bool("fix-hygiene", false, "opt-in: create .metadata_never_index and Time Machine exclusions on worktree roots (macOS)")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	report, err := telemetry.RunDoctor(ctx, telemetry.DoctorDeps{
		OSAdapter: adapter,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gov doctor: %v\n", err)
		return 1
	}

	if *fixHygiene {
		applyHygieneFixes(ctx, stdout, stderr, report.Hygiene)
		return 0
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			_, _ = fmt.Fprintf(stderr, "gov doctor: encoding json: %v\n", err)
			return 1
		}
		return 0
	}

	renderDoctorReport(ctx, stdout, report)
	return 0
}

func renderDoctorReport(ctx context.Context, w io.Writer, r telemetry.DoctorReport) {
	st := styleFor(w)

	_, _ = fmt.Fprintf(w, "%s %s\n",
		st.bold("gov doctor"),
		st.dim(fmt.Sprintf("(read-only · scanned %d processes in %dms)", r.TotalProcesses, r.ScanDurationMS)))
	_, _ = fmt.Fprintf(w, "Memory:   %s  used=%.2f / %.2f GB · avail=%.2f GB · swap=%.2f GB · pressure=%s\n",
		st.ramBar(r.Memory.UsedBytes, r.Memory.TotalBytes, 14),
		r.Memory.UsedGB(), r.Memory.TotalGB(), r.Memory.AvailableGB(), r.Memory.SwapUsedGB(),
		st.pressure(r.Memory.Pressure))
	_, _ = fmt.Fprintf(w, "Tracked:  %d dev/harness processes · %s RSS",
		r.TrackedProcesses, st.bold(telemetry.FormatBytes(r.TrackedRSSBytes)))
	if len(r.Containers) > 0 {
		_, _ = fmt.Fprintf(w, " · %d running container(s)", len(r.Containers))
	}
	_, _ = fmt.Fprintln(w)

	renderGovernorProbe(ctx, w, st)

	if len(r.ByHarness) > 0 {
		_, _ = fmt.Fprintln(w, "\n"+st.bold("BY HARNESS"))
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "HARNESS\tPROCS\tRSS\tCPU%")
		for _, g := range r.ByHarness {
			_, _ = fmt.Fprintf(tw, "%s\t%d\t%s\t%.1f%%\n",
				g.Key, g.Processes, telemetry.FormatBytes(g.RSSBytes), g.CPUPercent)
		}
		_ = tw.Flush()
	}

	if len(r.ByRole) > 0 {
		_, _ = fmt.Fprintln(w, "\n"+st.bold("BY ROLE"))
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "ROLE\tPROCS\tRSS\tCPU%")
		for _, g := range r.ByRole {
			_, _ = fmt.Fprintf(tw, "%s\t%d\t%s\t%.1f%%\n",
				g.Key, g.Processes, telemetry.FormatBytes(g.RSSBytes), g.CPUPercent)
		}
		_ = tw.Flush()
	}

	if len(r.ByWorktree) > 0 {
		_, _ = fmt.Fprintln(w, "\n"+st.bold("TOP WORKTREES"))
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "WORKTREE\tHARNESS\tBRANCH\tPROCS\tRSS")
		limit := min(len(r.ByWorktree), 10)
		for _, g := range r.ByWorktree[:limit] {
			branch := g.Branch
			if branch == "" {
				branch = "-"
			}
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\n",
				g.Key, g.Harness, branch, g.Processes, telemetry.FormatBytes(g.RSSBytes))
		}
		_ = tw.Flush()
	}

	if len(r.TopProcesses) > 0 {
		_, _ = fmt.Fprintln(w, "\n"+st.bold("TOP PROCESSES"))
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "PID\tHARNESS\tROLE\tRSS\tCPU%\tCOMMAND")
		for _, p := range r.TopProcesses {
			_, _ = fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%.1f%%\t%s\n",
				p.PID, p.Harness, p.Role, telemetry.FormatBytes(p.RSSBytes), p.CPUPercent, shortenCmd(p.Command, 64))
		}
		_ = tw.Flush()
	}

	_, _ = fmt.Fprintln(w, "\n"+st.bold("FINDINGS"))
	if len(r.Findings) == 0 {
		_, _ = fmt.Fprintln(w, "  "+st.green("No RAM waste or hygiene issues detected."))
		return
	}

	for _, f := range r.Findings {
		badge := formatSeverityBadge(st, f.Severity)
		savings := ""
		if f.EstSavingsBytes > 0 {
			savings = " " + st.cyan("(est. savings: "+telemetry.FormatBytes(f.EstSavingsBytes)+")")
		}
		_, _ = fmt.Fprintf(w, "  %s %s%s\n", badge, st.bold(f.Title), savings)
		_, _ = fmt.Fprintf(w, "         %s\n", f.Detail)
		_, _ = fmt.Fprintf(w, "         %s %s\n", st.dim("->"), f.Recommendation)
	}

	if r.TotalEstSavingsBytes > 0 {
		_, _ = fmt.Fprintf(w, "\n%s %s\n",
			st.bold("Total estimated reclaimable RAM:"),
			st.cyan(telemetry.FormatBytes(r.TotalEstSavingsBytes)))
	}
}

func renderGovernorProbe(ctx context.Context, w io.Writer, st ansiStyle) {
	sockPath, _ := config.DefaultSocketPath()
	daemonState := st.yellow("stopped") + " (run `gov daemon start`)"
	if sockPath != "" {
		qCtx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
		snap, rtt, err := core.QuerySnapshot(qCtx, sockPath)
		cancel()
		if err == nil {
			daemonState = fmt.Sprintf("%s (pid=%d · leases=%d · queued=%d · rtt=%s)",
				st.green("running"), snap.PID, snap.ActiveLeases, snap.QueuedCount, rtt.Round(100*time.Microsecond))
		}
	}

	home, _ := os.UserHomeDir()
	var wired []string
	if fileContains(filepath.Join(home, ".claude", "settings.json"), "gov hook pre-tool") {
		wired = append(wired, "claude")
	}
	if fileContains(filepath.Join(home, ".gemini", "config", "hooks.json"), "gov hook pre-tool") {
		wired = append(wired, "antigravity")
	}
	if _, err := os.Stat(filepath.Join(home, ".codex", "rules", "gov.rules")); err == nil {
		wired = append(wired, "codex")
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "share", "gov", "shims", "pytest")); err == nil {
		wired = append(wired, "cursor-shims")
	}

	hooksText := st.yellow("none") + " (run `gov install --harness all`)"
	if len(wired) > 0 {
		hooksText = st.green(strings.Join(wired, ", "))
	}

	_, _ = fmt.Fprintf(w, "Governor: %s · Hooks: %s\n", daemonState, hooksText)
}

func fileContains(path, needle string) bool {
	//nolint:gosec // read-only probe of user hook config files
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return strings.Contains(string(raw), needle)
}

func formatSeverityBadge(st ansiStyle, sev telemetry.Severity) string {
	switch sev {
	case telemetry.SeverityHigh:
		return st.red("[HIGH]")
	case telemetry.SeverityWarn:
		return st.yellow("[WARN]")
	case telemetry.SeverityInfo:
		return st.cyan("[INFO]")
	default:
		return "[" + strings.ToUpper(string(sev)) + "]"
	}
}

func shortenCmd(cmd string, maxLen int) string {
	cmd = strings.TrimSpace(cmd)
	if len(cmd) <= maxLen {
		return cmd
	}
	return cmd[:maxLen-3] + "..."
}

func applyHygieneFixes(ctx context.Context, stdout, stderr io.Writer, h telemetry.HygieneCheck) {
	st := styleFor(stdout)
	if runtime.GOOS != "darwin" {
		_, _ = fmt.Fprintln(stdout, "gov doctor --fix-hygiene: macOS Spotlight/Time Machine exclusions are only applicable on darwin.")
		return
	}
	fixed := 0
	for _, dir := range h.SpotlightUnexcluded {
		marker := filepath.Join(dir, ".metadata_never_index")
		if err := os.WriteFile(marker, nil, 0o600); err != nil {
			_, _ = fmt.Fprintf(stderr, "gov doctor: failed creating %s: %v\n", marker, err)
			continue
		}
		_, _ = fmt.Fprintf(stdout, "%s created %s (disabled Spotlight indexing)\n", st.green("fixed"), marker)
		fixed++
	}
	for _, dir := range h.TimeMachineUnexcluded {
		cmd := exec.CommandContext(ctx, "tmutil", "addexclusion", dir)
		if out, err := cmd.CombinedOutput(); err != nil {
			_, _ = fmt.Fprintf(stderr, "gov doctor: tmutil addexclusion %s failed: %v (%s)\n", dir, err, strings.TrimSpace(string(out)))
			continue
		}
		_, _ = fmt.Fprintf(stdout, "%s excluded %s from Time Machine backups\n", st.green("fixed"), dir)
		fixed++
	}
	if fixed == 0 {
		_, _ = fmt.Fprintln(stdout, st.green("All detected worktree roots are already excluded from Spotlight and Time Machine."))
	}
}
