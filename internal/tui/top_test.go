package tui

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/vivekkhimani/t3-gov/internal/osadapter"
	"github.com/vivekkhimani/t3-gov/internal/telemetry"
)

func sampleSnapshot() Snapshot {
	return Snapshot{
		Memory: osadapter.MemorySnapshot{
			TotalBytes:     16 * 1024 * 1024 * 1024,
			UsedBytes:      12 * 1024 * 1024 * 1024,
			AvailableBytes: 4 * 1024 * 1024 * 1024,
			SwapUsedBytes:  6 * 1024 * 1024 * 1024,
			Pressure:       osadapter.PressureWarn,
		},
		Processes: []telemetry.AttributedProcess{
			{
				Process:  telemetry.Process{PID: 100, RSSBytes: 600 * 1024 * 1024, CPUPercent: 15.0},
				Harness:  telemetry.HarnessT3Code,
				Role:     telemetry.RoleAgent,
				Worktree: telemetry.WorktreeInfo{Root: "/wt/a", Repo: "acme-app", Name: "wt-a", Branch: "feat/a"},
			},
			{
				Process:  telemetry.Process{PID: 101, RSSBytes: 300 * 1024 * 1024, CPUPercent: 120.0},
				Harness:  telemetry.HarnessT3Code,
				Role:     telemetry.RoleTestRunner,
				Worktree: telemetry.WorktreeInfo{Root: "/wt/a", Repo: "acme-app", Name: "wt-a", Branch: "feat/a"},
			},
			{
				Process:  telemetry.Process{PID: 200, RSSBytes: 200 * 1024 * 1024, CPUPercent: 240.0},
				Harness:  telemetry.HarnessClaudeCode,
				Role:     telemetry.RoleLSP,
				Worktree: telemetry.WorktreeInfo{Root: "/wt/b", Repo: "acme-app", Name: "wt-b", Branch: "fix/b"},
			},
		},
		CapturedAt:   time.Now(),
		ScanDuration: 42 * time.Millisecond,
	}
}

func TestModelKeybindingsAndGrouping(t *testing.T) {
	t.Parallel()

	m := NewModel()
	m.Color = false
	m.Last = sampleSnapshot()

	// Default: group by worktree, sort by RAM -> wt-a (900MB) first.
	rows := m.BuildRows()
	if len(rows) != 2 || rows[0].Key != "acme-app/wt-a" {
		t.Fatalf("default rows = %+v, want acme-app/wt-a first", rows)
	}
	if !strings.Contains(rows[0].TopRoles, "agent(1)") || !strings.Contains(rows[0].TopRoles, "test-runner(1)") {
		t.Errorf("unexpected TopRoles: %q", rows[0].TopRoles)
	}

	// [s] switches to CPU sort -> wt-b (240%) jumps ahead of wt-a (135%).
	if quit := m.HandleKey('s'); quit {
		t.Fatal("s should not quit")
	}
	rows = m.BuildRows()
	if rows[0].Key != "acme-app/wt-b" {
		t.Fatalf("after [s] sort by CPU, rows[0] = %+v, want acme-app/wt-b", rows[0])
	}

	// [g] switches to group by harness.
	m.HandleKey('g')
	if m.Group != GroupByHarness {
		t.Fatalf("Group = %v, want GroupByHarness", m.Group)
	}
	rows = m.BuildRows()
	if len(rows) != 2 {
		t.Fatalf("harness rows = %d, want 2", len(rows))
	}

	// [g] switches to group by role.
	m.HandleKey('g')
	if m.Group != GroupByRole {
		t.Fatalf("Group = %v, want GroupByRole", m.Group)
	}
	rows = m.BuildRows()
	if len(rows) != 3 {
		t.Fatalf("role rows = %d, want 3", len(rows))
	}

	// [g] cycles back to worktree.
	m.HandleKey('g')
	if m.Group != GroupByWorktree {
		t.Fatalf("Group = %v, want GroupByWorktree", m.Group)
	}

	// [f] interactive filter.
	m.HandleKey('f')
	for _, ch := range []byte("fix/bx") {
		m.HandleKey(ch)
	}
	m.HandleKey(127) // backspace removes 'x'
	m.HandleKey('\n')
	if m.EditingFilter || m.Filter != "fix/b" {
		t.Fatalf("filter state = (%v, %q), want (false, fix/b)", m.EditingFilter, m.Filter)
	}
	rows = m.BuildRows()
	if len(rows) != 1 || rows[0].Key != "acme-app/wt-b" {
		t.Fatalf("filtered rows = %+v, want only acme-app/wt-b", rows)
	}

	// [q] quits.
	if !m.HandleKey('q') {
		t.Fatal("q should return quit=true")
	}
}

type fakeProvider struct {
	snap Snapshot
}

func (f fakeProvider) Fetch(context.Context) (Snapshot, error) {
	return f.snap, nil
}

func TestRunOnceRendersHeaderAndTable(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	err := Run(context.Background(), fakeProvider{snap: sampleSnapshot()}, RunOptions{
		Once:   true,
		Stdout: &buf,
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}

	out := buf.String()
	for _, want := range []string{
		"gov top",
		"Memory: 12.00 / 16.00 GB",
		"Pressure: warn",
		"Swap: 6.00 GB",
		"Active harnesses: claude-code, t3code",
		"acme-app/wt-a",
		"[s] sort:ram  [g] group:worktree  [f] filter  [q] quit",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("frame missing %q:\n%s", want, out)
		}
	}
}
