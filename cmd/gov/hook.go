package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/vivekkhimani/t3-gov/internal/config"
	"github.com/vivekkhimani/t3-gov/internal/harness"
)

func runHook(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) < 1 || args[0] != "pre-tool" {
		_, _ = fmt.Fprintln(stderr, "Usage: gov hook pre-tool --harness <claude|codex|antigravity|cursor>")
		return 2
	}

	fs := flag.NewFlagSet("hook pre-tool", flag.ContinueOnError)
	fs.SetOutput(stderr)
	harnessFlag := fs.String("harness", "claude", "harness wire format: claude|codex|antigravity|cursor")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}

	raw, err := io.ReadAll(io.LimitReader(stdin, 512*1024))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gov hook: reading stdin: %v\n", err)
		return 1
	}

	hName := harness.HarnessName(*harnessFlag)
	req, err := harness.ParseHookInput(hName, raw)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gov hook: %v\n", err)
		return 1
	}

	// Ultra-fast path: skip filesystem config walk entirely for trivial light commands
	// or already-governed commands so p99 stays well under 10ms.
	var cfg config.Config
	if config.IsFastPass(req.Command) {
		cfg = config.Config{Version: 1}
	} else {
		dir := req.CWD
		if dir == "" {
			dir, _ = os.Getwd()
		}
		loaded, loadErr := config.LoadForDir(dir)
		if loadErr != nil {
			cfg = config.Default()
		} else {
			cfg = loaded
		}
	}

	wire, _, err := harness.EvaluateHook(hName, cfg, req)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gov hook: %v\n", err)
		return 1
	}

	_, _ = stdout.Write(append(wire, '\n'))
	return 0
}
