package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"text/tabwriter"
	"time"

	"github.com/vivekkhimani/t3-gov/internal/history"
)

func runHistory(args []string, out, stderr io.Writer) int {
	fs := flag.NewFlagSet("history", flag.ContinueOnError)
	fs.SetOutput(stderr)
	days := fs.Int("days", 7, "UTC days to show, including today (maximum 30)")
	offset := fs.Int("offset", 0, "end this many UTC days ago")
	asJSON := fs.Bool("json", false, "emit daily aggregates and totals")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "Usage: gov history [--days N] [--offset N] [--json] | enable | disable | clear")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		if len(args) != 1 {
			fs.Usage()
			return 2
		}
		if err := history.Configure(fs.Arg(0)); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
	}
	r, err := history.Read(time.Now(), *days, *offset)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	if *asJSON {
		if err := json.NewEncoder(out).Encode(r); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}
	path, _ := history.Path()
	mode := "off (gov history enable)"
	if r.Enabled {
		mode = "on"
	}
	_, _ = fmt.Fprintf(out, "Local history %s · %s through %s UTC\n%s\n", mode, r.From, r.Through, path)
	if len(r.Days) == 0 {
		_, _ = fmt.Fprintln(out, "No observations in this period.")
		return 0
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "UTC\tSETUPS\tSETUP FAIL\tMEAN SETUP\tCOMMANDS\tFAILED\tQUEUED\tWAIT\tWARN+CRIT/SAMPLES\tPEAK SWAP")
	r.Total.Date = "Total"
	for _, d := range append(r.Days, r.Total) {
		mean := "-"
		if d.Setups > 0 {
			mean = fmt.Sprintf("%.2fs", float64(d.SetupMS)/1000/float64(d.Setups))
		}
		pressure, swap := "-", "-"
		if d.Samples > 0 {
			pressure = fmt.Sprintf("%d/%d", d.Warn+d.Critical, d.Samples)
			swap = fmt.Sprintf("%d MiB", d.PeakSwapMiB)
		}
		_, _ = fmt.Fprintf(tw, "%s\t%d\t%d\t%s\t%d\t%d\t%d\t%.2fs\t%s\t%s\n", d.Date, d.Setups, d.SetupFailures, mean, d.Commands, d.Failures, d.Queued, float64(d.WaitMS)/1000, pressure, swap)
	}
	_ = tw.Flush()
	return 0
}
