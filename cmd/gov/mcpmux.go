package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/vivekkhimani/t3-gov/internal/mcpmux"
)

func runMCPMux(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mcp-mux", flag.ContinueOnError)
	fs.SetOutput(stderr)
	sockFlag := fs.String("socket", "", "override Unix socket path for this MCP backend")
	serveOnly := fs.Bool("serve", false, "run as the persistent mux daemon for the backend command")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	cmdArgs := fs.Args()
	if len(cmdArgs) == 0 {
		_, _ = fmt.Fprintln(stderr, "Usage: gov mcp-mux [--socket=<path>] [--serve] -- <mcp-command> [args...]")
		return 2
	}

	sockPath := *sockFlag
	if sockPath == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "gov mcp-mux: resolving home dir: %v\n", err)
			return 1
		}
		sockPath = mcpmux.SocketPathForCommand(filepath.Join(home, ".local", "run"), cmdArgs)
	}

	runCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *serveOnly {
		srv, err := mcpmux.NewServer(sockPath, cmdArgs)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "gov mcp-mux: %v\n", err)
			return 1
		}
		if err := srv.Start(runCtx); err != nil {
			_, _ = fmt.Fprintf(stderr, "gov mcp-mux: %v\n", err)
			return 1
		}
		<-runCtx.Done()
		_ = srv.Close()
		return 0
	}

	// Fast path: attach to an existing shared mux server if already listening.
	if err := mcpmux.BridgeStdio(runCtx, sockPath, stdin, stdout); err == nil {
		return 0
	}

	// No server running yet — start one in-process and serve this session + any peers.
	srv, err := mcpmux.NewServer(sockPath, cmdArgs)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gov mcp-mux: %v\n", err)
		return 1
	}
	if err := srv.Start(runCtx); err != nil {
		// Another session may have raced and bound the socket first; retry attach once.
		time.Sleep(50 * time.Millisecond)
		if bridgeErr := mcpmux.BridgeStdio(runCtx, sockPath, stdin, stdout); bridgeErr == nil {
			return 0
		}
		_, _ = fmt.Fprintf(stderr, "gov mcp-mux: %v\n", err)
		return 1
	}
	defer func() { _ = srv.Close() }()

	if err := mcpmux.BridgeStdio(runCtx, sockPath, stdin, stdout); err != nil && runCtx.Err() == nil {
		_, _ = fmt.Fprintf(stderr, "gov mcp-mux: bridge error: %v\n", err)
		return 1
	}
	return 0
}
