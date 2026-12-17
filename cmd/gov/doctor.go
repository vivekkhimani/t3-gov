package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/vivekkhimani/t3-gov/internal/osadapter"
	"github.com/vivekkhimani/t3-gov/internal/telemetry"
)

func runDoctor(ctx context.Context, args []string, stdout, stderr io.Writer, adapter osadapter.OSAdapter) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "output doctor report as JSON")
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

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			_, _ = fmt.Fprintf(stderr, "gov doctor: encoding json: %v\n", err)
			return 1
		}
		return 0
	}

	renderDoctorReport(stdout, report)
	return 0
}

func renderDoctorReport(w io.Writer, r telemetry.DoctorReport) {
	_, _ = fmt.Fprintf(w, "gov doctor (read-only · scanned %d processes in %dms)\n",
		r.TotalProcesses, r.ScanDurationMS)
	_, _ = fmt.Fprintf(w, "Host Memory: used=%.2f GB / total=%.2f GB · avail=%.2f GB · swap_used=%.2f GB · pressure=%s\n",
		r.Memory.UsedGB(), r.Memory.TotalGB(), r.Memory.AvailableGB(), r.Memory.SwapUsedGB(), r.Memory.Pressure)
	_, _ = fmt.Fprintf(w, "Tracked Dev/Harness Footprint: %d processes · %s RSS",
		r.TrackedProcesses, telemetry.FormatBytes(r.TrackedRSSBytes))
	if len(r.Containers) > 0 {
		_, _ = fmt.Fprintf(w, " · %d running container(s)", len(r.Containers))
	}
	_, _ = fmt.Fprintln(w)

	if len(r.ByHarness) > 0 {
		_, _ = fmt.Fprintln(w, "\nBY HARNESS")
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "HARNESS\tPROCS\tRSS\tCPU%")
		for _, g := range r.ByHarness {
			_, _ = fmt.Fprintf(tw, "%s\t%d\t%s\t%.1f%%\n",
				g.Key, g.Processes, telemetry.FormatBytes(g.RSSBytes), g.CPUPercent)
		}
		_ = tw.Flush()
	}

	if len(r.ByRole) > 0 {
		_, _ = fmt.Fprintln(w, "\nBY ROLE")
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "ROLE\tPROCS\tRSS\tCPU%")
		for _, g := range r.ByRole {
			_, _ = fmt.Fprintf(tw, "%s\t%d\t%s\t%.1f%%\n",
				g.Key, g.Processes, telemetry.FormatBytes(g.RSSBytes), g.CPUPercent)
		}
		_ = tw.Flush()
	}

	if len(r.ByWorktree) > 0 {
		_, _ = fmt.Fprintln(w, "\nTOP WORKTREES")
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

	_, _ = fmt.Fprintln(w, "\nFINDINGS")
	if len(r.Findings) == 0 {
		_, _ = fmt.Fprintln(w, "  No RAM waste or hygiene issues detected.")
		return
	}

	for _, f := range r.Findings {
		tag := strings.ToUpper(string(f.Severity))
		savings := ""
		if f.EstSavingsBytes > 0 {
			savings = fmt.Sprintf(" (est. savings: %s)", telemetry.FormatBytes(f.EstSavingsBytes))
		}
		_, _ = fmt.Fprintf(w, "  [%s] %s%s\n", tag, f.Title, savings)
		_, _ = fmt.Fprintf(w, "         %s\n", f.Detail)
		_, _ = fmt.Fprintf(w, "         -> %s\n", f.Recommendation)
	}

	if r.TotalEstSavingsBytes > 0 {
		_, _ = fmt.Fprintf(w, "\nTotal estimated reclaimable RAM: %s\n", telemetry.FormatBytes(r.TotalEstSavingsBytes))
	}
}
