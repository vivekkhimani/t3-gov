// Command fleetd retains a diagnostic entry point for the retired fleet prototype.
//
// Local-only users never build or run fleetd; cmd/gov remains 100% free of cloud/fleet imports.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
)

var (
	version   = "dev"
	commit    = "none"
	buildDate = "unknown"
)

func main() {
	os.Exit(mainExit())
}

func mainExit() int {
	return run(context.Background(), os.Args[1:], os.Stdout, os.Stderr)
}

func run(_ context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printUsage(stdout)
		return 0
	}
	switch args[0] {
	case "version":
		return runVersion(args[1:], stdout, stderr)
	case "hub", "worker":
		_, _ = fmt.Fprintln(stderr, "fleetd: automated dispatch and host shutdown are disabled. Use T3 linked environments for delegation.")
		return 2
	default:
		_, _ = fmt.Fprintf(stderr, "fleetd: unknown command %q\n\n", args[0])
		printUsage(stderr)
		return 2
	}
}

func printUsage(w io.Writer) {
	_, _ = fmt.Fprint(w, `fleetd — experimental cloud prototype

Usage:
  fleetd <command> [flags]

Commands:
  version   Print build metadata

Experimental hub and worker commands are disabled pending end-to-end validation.
`)
}

func runVersion(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "Emit JSON output")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	info := map[string]string{
		"binary":     "fleetd",
		"version":    version,
		"commit":     commit,
		"build_date": buildDate,
		"os":         runtime.GOOS,
		"arch":       runtime.GOARCH,
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(info)
		return 0
	}
	_, _ = fmt.Fprintf(stdout, "fleetd %s (%s) %s/%s built %s\n", version, commit, runtime.GOOS, runtime.GOARCH, buildDate)
	return 0
}
