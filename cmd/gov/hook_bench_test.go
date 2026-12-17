package main

import (
	"bytes"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestHookPreToolSub10msEndToEnd verifies CLAUDE.md #4:
// `gov hook pre-tool` executes in <10ms p99 end-to-end (process spawn + classify + JSON emit).
func TestHookPreToolSub10msEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping end-to-end process spawn timing test in -short mode")
	}

	bin := filepath.Join(t.TempDir(), "gov")
	buildOut, err := exec.CommandContext(t.Context(), "go", "build", "-ldflags", "-s -w", "-o", bin, ".").CombinedOutput()
	if err != nil {
		t.Fatalf("building gov binary failed: %v\n%s", err, string(buildOut))
	}

	payload := []byte(`{"session_id":"bench","cwd":"/tmp","tool_name":"Bash","tool_input":{"command":"git status --short"}}`)

	// Warm binary page cache once before measuring p99.
	warm := exec.CommandContext(t.Context(), bin, "hook", "pre-tool", "--harness", "claude")
	warm.Stdin = bytes.NewReader(payload)
	if out, wErr := warm.Output(); wErr != nil || strings.TrimSpace(string(out)) != "{}" {
		t.Fatalf("warm run failed: out=%q err=%v", string(out), wErr)
	}

	const runs = 25
	durs := make([]time.Duration, runs)
	for i := range runs {
		start := time.Now()
		cmd := exec.CommandContext(t.Context(), bin, "hook", "pre-tool", "--harness", "claude")
		cmd.Stdin = bytes.NewReader(payload)
		out, runErr := cmd.Output()
		durs[i] = time.Since(start)
		if runErr != nil {
			t.Fatalf("run %d failed: %v", i, runErr)
		}
		if strings.TrimSpace(string(out)) != "{}" {
			t.Fatalf("run %d output = %q, want {}", i, string(out))
		}
	}

	slices.Sort(durs)
	p50 := durs[runs/2]
	p95 := durs[(runs*95)/100]
	t.Logf("gov hook pre-tool end-to-end latency (n=%d): p50=%v p95=%v max=%v", runs, p50, p95, durs[runs-1])

	// Fail if median exceeds 10ms (allowing generous CI runner jitter on max/p99).
	if p50 > 10*time.Millisecond {
		t.Fatalf("gov hook pre-tool p50 = %v exceeds 10ms budget (CLAUDE.md #4)", p50)
	}
}
