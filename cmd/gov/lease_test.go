package main

import (
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/vivekkhimani/t3-gov/internal/core"
	"github.com/vivekkhimani/t3-gov/internal/osadapter"
)

func TestMissingGrantNeverExecutes(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	for _, reply := range []string{"queued", "error", "granted", "unexpected"} {
		t.Run(reply, func(t *testing.T) {
			//nolint:usetesting // macOS temp paths exceed the Unix socket path limit
			dir, err := os.MkdirTemp("/tmp", "lease-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(dir)
			path := filepath.Join(dir, "gov.sock")
			ln, err := new(net.ListenConfig).Listen(t.Context(), "unix", path)
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			done := make(chan error, 1)
			go func() {
				c, err := ln.Accept()
				if err != nil {
					done <- err
					return
				}
				defer c.Close()
				var req core.RPCRequest
				if err := json.NewDecoder(c).Decode(&req); err != nil {
					done <- err
					return
				}
				done <- json.NewEncoder(c).Encode(core.RPCResponse{ID: req.ID, Type: reply, Result: json.RawMessage("{}")})
			}()
			var out, stderr bytes.Buffer
			code := runWrappedCommand(t.Context(), []string{"--socket", path, "--", "echo", "started"}, &out, &stderr, osadapter.New())
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if code == 0 || out.Len() != 0 || stderr.Len() == 0 {
				t.Fatalf("exit %d output %q error %q", code, out.String(), stderr.String())
			}
		})
	}
}
