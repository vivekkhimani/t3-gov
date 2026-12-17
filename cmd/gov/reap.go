package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"text/tabwriter"

	"github.com/vivekkhimani/t3-gov/internal/core"
	"github.com/vivekkhimani/t3-gov/internal/telemetry"
)

func runReap(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("reap", flag.ContinueOnError)
	fs.SetOutput(stderr)
	apply := fs.Bool("apply", false, "send SIGTERM -> 3s -> SIGKILL to matched orphaned process groups (default is dry-run)")
	targetPGID := fs.Int("pgid", 0, "explicitly reap a single process group ID")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	st := styleFor(stdout)

	if *targetPGID > 0 {
		if !*apply {
			_, _ = fmt.Fprintf(stdout, "%s would reap process group -%d (re-run with --apply to execute)\n",
				st.yellow("[dry-run]"), *targetPGID)
			return 0
		}
		if err := core.ReapPGID(*targetPGID, core.DefaultReapGrace); err != nil {
			_, _ = fmt.Fprintf(stderr, "gov reap: pgid %d: %v\n", *targetPGID, err)
			return 1
		}
		_, _ = fmt.Fprintf(stdout, "%s reaped process group -%d\n", st.green("[reaped]"), *targetPGID)
		return 0
	}

	raw, err := telemetry.DefaultScanner().Scan(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gov reap: scanning processes: %v\n", err)
		return 1
	}
	attributed := telemetry.Classify(raw, telemetry.NewGitWorktreeResolver())

	var orphans []telemetry.AttributedProcess
	var totalRSS uint64
	for _, p := range attributed {
		if p.Orphaned {
			orphans = append(orphans, p)
			totalRSS += p.RSSBytes
		}
	}

	if len(orphans) == 0 {
		_, _ = fmt.Fprintln(stdout, st.green("No orphaned dev/browser/test/MCP processes (PPID=1) found."))
		return 0
	}

	_, _ = fmt.Fprintf(stdout, "Found %d orphaned process(es) holding %s RSS:\n\n",
		len(orphans), st.bold(telemetry.FormatBytes(totalRSS)))
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "PID\tPGID\tROLE\tRSS\tCOMMAND")
	for _, o := range orphans {
		_, _ = fmt.Fprintf(tw, "%d\t%d\t%s\t%s\t%s\n",
			o.PID, o.PGID, o.Role, telemetry.FormatBytes(o.RSSBytes), shortenCmd(o.Command, 64))
	}
	_ = tw.Flush()

	if !*apply {
		_, _ = fmt.Fprintln(stdout, "\n"+st.dim("Dry run only. Re-run with `gov reap --apply` to terminate these orphaned process groups."))
		return 0
	}

	seenPGID := make(map[int]struct{})
	reaped := 0
	for _, o := range orphans {
		pgid := o.PGID
		if pgid <= 1 {
			pgid = o.PID
		}
		if _, done := seenPGID[pgid]; done {
			continue
		}
		seenPGID[pgid] = struct{}{}
		if err := core.ReapPGID(pgid, core.DefaultReapGrace); err != nil {
			_, _ = fmt.Fprintf(stderr, "gov reap: failed to reap pgid %d: %v\n", pgid, err)
			continue
		}
		reaped++
	}
	_, _ = fmt.Fprintf(stdout, "\n%s terminated %d orphaned process group(s) (reclaimed ~%s)\n",
		st.green("Done:"), reaped, telemetry.FormatBytes(totalRSS))
	return 0
}
