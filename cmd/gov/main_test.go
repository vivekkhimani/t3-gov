package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/vivekkhimani/t3-gov/internal/osadapter"
)

type fakeOSAdapter struct {
	snap osadapter.MemorySnapshot
	err  error
}

func (f fakeOSAdapter) MemoryState(context.Context) (osadapter.MemorySnapshot, error) {
	return f.snap, f.err
}

func (fakeOSAdapter) ApplyThrottle(int, osadapter.ThrottleTier) error {
	return osadapter.ErrNotImplemented
}

func (fakeOSAdapter) CowClone(string, string) error {
	return osadapter.ErrNotImplemented
}

func (fakeOSAdapter) InstallService(osadapter.ServiceSpec) error {
	return osadapter.ErrNotImplemented
}

func TestVersionOutput(t *testing.T) {
	t.Parallel()

	adapter := fakeOSAdapter{
		snap: osadapter.MemorySnapshot{
			TotalBytes:     16 * 1024 * 1024 * 1024,
			AvailableBytes: 5 * 1024 * 1024 * 1024,
			UsedBytes:      11 * 1024 * 1024 * 1024,
			SwapUsedBytes:  2 * 1024 * 1024 * 1024,
			Pressure:       osadapter.PressureWarn,
			CapturedAt:     time.Now(),
		},
	}

	t.Run("human readable", func(t *testing.T) {
		t.Parallel()
		var out, errBuf bytes.Buffer
		code := run(context.Background(), []string{"version"}, &out, &errBuf, adapter)
		if code != 0 {
			t.Fatalf("exit code = %d, stderr = %q", code, errBuf.String())
		}
		got := out.String()
		for _, want := range []string{"gov ", "avail=5.00 GB", "total=16.00 GB", "pressure=warn"} {
			if !strings.Contains(got, want) {
				t.Errorf("output %q missing %q", got, want)
			}
		}
	})

	t.Run("json", func(t *testing.T) {
		t.Parallel()
		var out, errBuf bytes.Buffer
		code := run(context.Background(), []string{"version", "--json"}, &out, &errBuf, adapter)
		if code != 0 {
			t.Fatalf("exit code = %d, stderr = %q", code, errBuf.String())
		}
		var rep versionReport
		if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
			t.Fatalf("invalid json %q: %v", out.String(), err)
		}
		if rep.TotalGB != 16 || rep.AvailGB != 5 || rep.Pressure != "warn" {
			t.Fatalf("unexpected report: %+v", rep)
		}
	})
}

func TestSubcommandRouting(t *testing.T) {
	t.Parallel()

	adapter := fakeOSAdapter{}

	for _, sub := range []string{"doctor", "top", "daemon", "hook", "run", "wt", "install", "mcp-mux"} {
		t.Run("stub "+sub, func(t *testing.T) {
			t.Parallel()
			var out, errBuf bytes.Buffer
			code := run(context.Background(), []string{sub}, &out, &errBuf, adapter)
			if code != 1 {
				t.Fatalf("subcommand %q exit code = %d, want 1", sub, code)
			}
			if !strings.Contains(errBuf.String(), "not yet implemented") {
				t.Fatalf("stderr = %q, want not yet implemented message", errBuf.String())
			}
		})
	}

	t.Run("unknown command", func(t *testing.T) {
		t.Parallel()
		var out, errBuf bytes.Buffer
		code := run(context.Background(), []string{"nope"}, &out, &errBuf, adapter)
		if code != 2 {
			t.Fatalf("exit code = %d, want 2", code)
		}
	})
}

// TestZeroCloudSDKImports enforces CLAUDE.md Non-Negotiable #2:
// cmd/gov MUST compile with zero cloud SDK, Terraform, or internal/fleet dependencies.
func TestZeroCloudSDKImports(t *testing.T) {
	t.Parallel()

	out, err := exec.CommandContext(t.Context(), "go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatalf("go list -deps . failed: %v", err)
	}

	forbiddenPrefixes := []string{
		"github.com/aws/",
		"github.com/hashicorp/terraform",
		"github.com/vivekkhimani/t3-gov/internal/fleet",
		"cloud.google.com/",
		"github.com/Azure/",
	}

	for pkg := range strings.SplitSeq(string(out), "\n") {
		pkg = strings.TrimSpace(pkg)
		if pkg == "" {
			continue
		}
		for _, prefix := range forbiddenPrefixes {
			if strings.HasPrefix(pkg, prefix) {
				t.Errorf("CLAUDE.md #2 plane separation violation: cmd/gov imports forbidden package %q", pkg)
			}
		}
	}
}
