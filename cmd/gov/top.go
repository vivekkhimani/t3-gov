package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/vivekkhimani/t3-gov/internal/osadapter"
	"github.com/vivekkhimani/t3-gov/internal/tui"
)

func runTop(ctx context.Context, args []string, stdout, stderr io.Writer, adapter osadapter.OSAdapter) int {
	fs := flag.NewFlagSet("top", flag.ContinueOnError)
	fs.SetOutput(stderr)
	interval := fs.Duration("interval", 2*time.Second, "refresh interval (e.g. 2s)")
	once := fs.Bool("once", false, "render a single frame and exit")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	provider := &tui.StandaloneProvider{
		OSAdapter: adapter,
	}

	err := tui.Run(ctx, provider, tui.RunOptions{
		Interval: *interval,
		Once:     *once,
		Stdin:    os.Stdin,
		Stdout:   stdout,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gov top: %v\n", err)
		return 1
	}
	return 0
}
