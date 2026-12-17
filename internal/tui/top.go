// Package tui implements the read-only live terminal UI for `gov top`.
package tui

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/vivekkhimani/t3-gov/internal/config"
	"github.com/vivekkhimani/t3-gov/internal/core"
	"github.com/vivekkhimani/t3-gov/internal/osadapter"
	"github.com/vivekkhimani/t3-gov/internal/telemetry"
)

// GroupMode selects how `gov top` aggregates rows.
type GroupMode int

const (
	GroupByWorktree GroupMode = iota
	GroupByHarness
	GroupByRole
)

func (g GroupMode) String() string {
	switch g {
	case GroupByWorktree:
		return "worktree"
	case GroupByHarness:
		return "harness"
	case GroupByRole:
		return "role"
	default:
		return "worktree"
	}
}

// SortMode selects row ordering in `gov top`.
type SortMode int

const (
	SortByRAM SortMode = iota
	SortByCPU
)

func (s SortMode) String() string {
	switch s {
	case SortByRAM:
		return "ram"
	case SortByCPU:
		return "cpu"
	default:
		return "ram"
	}
}

// Snapshot holds one read-only refresh frame for `gov top`.
type Snapshot struct {
	Memory          osadapter.MemorySnapshot
	Processes       []telemetry.AttributedProcess
	CapturedAt      time.Time
	ScanDuration    time.Duration
	DaemonConnected bool
	ActiveLeases    int
	QueuedCount     int
	ReservedRAMMB   int
	Leases          []core.LeaseSummary
}

// Provider fetches live snapshots for `gov top` (standalone scanner or govd.sock).
type Provider interface {
	Fetch(ctx context.Context) (Snapshot, error)
}

// StandaloneProvider collects snapshots directly via OSAdapter + telemetry.Scanner,
// and enriches them with live govd lease/queue state whenever govd.sock is reachable.
type StandaloneProvider struct {
	OSAdapter    osadapter.OSAdapter
	Scanner      *telemetry.Scanner
	DaemonSocket string
}

// Fetch performs a read-only process and memory scan (plus optional govd.sock query).
func (p *StandaloneProvider) Fetch(ctx context.Context) (Snapshot, error) {
	start := time.Now()
	adapter := p.OSAdapter
	if adapter == nil {
		adapter = osadapter.New()
	}
	scanner := p.Scanner
	if scanner == nil {
		scanner = telemetry.DefaultScanner()
	}

	mem, err := adapter.MemoryState(ctx)
	if err != nil {
		return Snapshot{}, fmt.Errorf("memory state: %w", err)
	}
	raw, err := scanner.Scan(ctx)
	if err != nil {
		return Snapshot{}, fmt.Errorf("process scan: %w", err)
	}

	attributed := telemetry.Classify(raw, telemetry.NewGitWorktreeResolver())
	snap := Snapshot{
		Memory:       mem,
		Processes:    attributed,
		CapturedAt:   time.Now(),
		ScanDuration: time.Since(start),
	}

	sockPath := p.DaemonSocket
	if sockPath == "" {
		sockPath, _ = config.DefaultSocketPath()
	}
	if sockPath != "" {
		qCtx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
		if dSnap, _, qErr := core.QuerySnapshot(qCtx, sockPath); qErr == nil {
			snap.DaemonConnected = true
			snap.ActiveLeases = dSnap.ActiveLeases
			snap.QueuedCount = dSnap.QueuedCount
			snap.ReservedRAMMB = dSnap.ReservedRAMMB
			snap.Leases = dSnap.Leases
		}
		cancel()
	}

	return snap, nil
}

// Row represents one aggregated line in the `gov top` table.
type Row struct {
	Key        string
	Harness    string
	Branch     string
	RSSBytes   uint64
	CPUPercent float64
	Procs      int
	TopRoles   string
}

// Model holds the interactive state of `gov top` (pure, testable without a TTY).
type Model struct {
	Group         GroupMode
	Sort          SortMode
	Filter        string
	EditingFilter bool
	Width         int
	Height        int
	Color         bool
	Last          Snapshot
	LastErr       error
}

// NewModel creates a default `gov top` state.
func NewModel() *Model {
	return &Model{
		Group:  GroupByWorktree,
		Sort:   SortByRAM,
		Width:  110,
		Height: 30,
		Color:  true,
	}
}

// HandleKey updates the model for one keypress and returns true if the user requested quit.
func (m *Model) HandleKey(b byte) (quit bool) {
	if m.EditingFilter {
		switch b {
		case 27: // Esc: cancel filter editing & clear filter
			m.EditingFilter = false
			m.Filter = ""
		case '\r', '\n': // Enter: confirm filter
			m.EditingFilter = false
		case 127, 8: // Backspace
			if len(m.Filter) > 0 {
				m.Filter = m.Filter[:len(m.Filter)-1]
			}
		case 3: // Ctrl-C
			return true
		default:
			if b >= 32 && b < 127 && len(m.Filter) < 48 {
				m.Filter += string(b)
			}
		}
		return false
	}

	switch b {
	case 'q', 'Q', 3: // q or Ctrl-C
		return true
	case 's', 'S':
		if m.Sort == SortByRAM {
			m.Sort = SortByCPU
		} else {
			m.Sort = SortByRAM
		}
	case 'g', 'G':
		m.Group = (m.Group + 1) % 3
	case 'f', 'F', '/':
		m.EditingFilter = true
	case 27: // Esc clears active filter
		m.Filter = ""
	}
	return false
}

// BuildRows groups, filters, and sorts the latest snapshot according to the Model state.
func (m *Model) BuildRows() []Row {
	type acc struct {
		key      string
		harness  string
		branch   string
		rss      uint64
		cpu      float64
		procs    int
		roles    map[telemetry.Role]int
		harnsSet map[telemetry.Harness]struct{}
	}

	groups := make(map[string]*acc)
	for i := range m.Last.Processes {
		p := m.Last.Processes[i]
		if p.Harness == telemetry.HarnessStandalone && p.Role == telemetry.RoleOther {
			continue
		}

		var key, harness, branch string
		switch m.Group {
		case GroupByWorktree:
			if p.Worktree.Root != "" {
				if p.Worktree.Repo != "" && p.Worktree.Repo != p.Worktree.Name {
					key = p.Worktree.Repo + "/" + p.Worktree.Name
				} else {
					key = p.Worktree.Name
				}
				branch = p.Worktree.Branch
			} else {
				key = "(" + string(p.Harness) + ")"
				branch = "-"
			}
			harness = string(p.Harness)
		case GroupByHarness:
			key = string(p.Harness)
			harness = string(p.Harness)
			branch = "-"
		case GroupByRole:
			key = string(p.Role)
			harness = string(p.Harness)
			branch = "-"
		}

		g, ok := groups[key]
		if !ok {
			g = &acc{
				key:      key,
				harness:  harness,
				branch:   branch,
				roles:    make(map[telemetry.Role]int),
				harnsSet: make(map[telemetry.Harness]struct{}),
			}
			groups[key] = g
		}
		g.rss += p.RSSBytes
		g.cpu += p.CPUPercent
		g.procs++
		g.roles[p.Role]++
		g.harnsSet[p.Harness] = struct{}{}
		if g.branch == "" || g.branch == "-" {
			if branch != "" {
				g.branch = branch
			}
		}
	}

	filterLow := strings.ToLower(strings.TrimSpace(m.Filter))
	rows := make([]Row, 0, len(groups))
	for _, g := range groups {
		harnessCol := g.harness
		if m.Group == GroupByRole && len(g.harnsSet) > 1 {
			harnessCol = fmt.Sprintf("%d harnesses", len(g.harnsSet))
		}
		topRoles := formatTopRoles(g.roles, 3)

		if filterLow != "" {
			haystack := strings.ToLower(g.key + " " + harnessCol + " " + g.branch + " " + topRoles)
			if !strings.Contains(haystack, filterLow) {
				continue
			}
		}

		rows = append(rows, Row{
			Key:        g.key,
			Harness:    harnessCol,
			Branch:     g.branch,
			RSSBytes:   g.rss,
			CPUPercent: g.cpu,
			Procs:      g.procs,
			TopRoles:   topRoles,
		})
	}

	sort.Slice(rows, func(i, j int) bool {
		if m.Sort == SortByCPU {
			if rows[i].CPUPercent != rows[j].CPUPercent {
				return rows[i].CPUPercent > rows[j].CPUPercent
			}
		}
		if rows[i].RSSBytes != rows[j].RSSBytes {
			return rows[i].RSSBytes > rows[j].RSSBytes
		}
		return rows[i].Key < rows[j].Key
	})
	return rows
}

func formatTopRoles(counts map[telemetry.Role]int, limit int) string {
	type rc struct {
		role  telemetry.Role
		count int
	}
	list := make([]rc, 0, len(counts))
	for r, c := range counts {
		list = append(list, rc{role: r, count: c})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].count != list[j].count {
			return list[i].count > list[j].count
		}
		return list[i].role < list[j].role
	})
	if len(list) > limit {
		list = list[:limit]
	}
	parts := make([]string, len(list))
	for i, item := range list {
		parts[i] = fmt.Sprintf("%s(%d)", item.role, item.count)
	}
	return strings.Join(parts, ", ")
}

// RenderFrame renders one complete screen into a single string (written atomically
// to stdout for zero-flicker updates).
func (m *Model) RenderFrame() string {
	var buf bytes.Buffer

	mem := m.Last.Memory
	harnesses := activeHarnesses(m.Last.Processes)
	harnessText := "none"
	if len(harnesses) > 0 {
		harnessText = strings.Join(harnesses, ", ")
	}

	bold, dim, reset := "", "", ""
	pressureBadge := string(mem.Pressure)
	if m.Color {
		bold = "\x1b[1m"
		dim = "\x1b[2m"
		reset = "\x1b[0m"
		switch mem.Pressure {
		case osadapter.PressureCritical:
			pressureBadge = "\x1b[1;31mcritical\x1b[0m"
		case osadapter.PressureWarn:
			pressureBadge = "\x1b[1;33mwarn\x1b[0m"
		case osadapter.PressureNormal:
			pressureBadge = "\x1b[1;32mnormal\x1b[0m"
		}
	}

	modeTag := "standalone"
	if m.Last.DaemonConnected {
		modeTag = fmt.Sprintf("govd · leases=%d queued=%d reserved=%dMB",
			m.Last.ActiveLeases, m.Last.QueuedCount, m.Last.ReservedRAMMB)
	}

	fmt.Fprintf(&buf, "%sgov top%s  %s%s · scan %dms%s\n",
		bold, reset, dim, modeTag, m.Last.ScanDuration.Milliseconds(), reset)
	fmt.Fprintf(&buf, "Memory: %.2f / %.2f GB (avail %.2f GB) · Pressure: %s · Swap: %.2f GB\n",
		mem.UsedGB(), mem.TotalGB(), mem.AvailableGB(), pressureBadge, mem.SwapUsedGB())
	fmt.Fprintf(&buf, "Active harnesses: %s\n", harnessText)

	if len(m.Last.Leases) > 0 {
		var parts []string
		for _, l := range m.Last.Leases {
			state := l.Tier
			if l.Paused {
				state = "PAUSED"
			}
			wt := l.Worktree
			if wt == "" {
				wt = "-"
			}
			parts = append(parts, fmt.Sprintf("%s[%s slot=%d %s %dMB %ds]", l.Class, wt, l.Slot, state, l.ReservedMB, l.ElapsedSec))
		}
		fmt.Fprintf(&buf, "Governed runs: %s\n", strings.Join(parts, " · "))
	}

	if m.LastErr != nil {
		fmt.Fprintf(&buf, "Last refresh error: %v\n", m.LastErr)
	}

	// Table header
	firstCol := strings.ToUpper(m.Group.String())
	fmt.Fprintf(&buf, "\n%s%-34s  %-12s  %-22s  %9s  %6s  %5s  %s%s\n",
		bold, firstCol, "HARNESS", "BRANCH", "RSS", "CPU%", "PROCS", "TOP ROLES", reset)

	rows := m.BuildRows()
	maxRows := max(m.Height-8, 5)
	if len(rows) > maxRows {
		rows = rows[:maxRows]
	}

	if len(rows) == 0 {
		fmt.Fprintln(&buf, "  (no matching tracked harness or dev processes)")
	}
	for _, r := range rows {
		fmt.Fprintf(&buf, "%-34s  %-12s  %-22s  %9s  %5.1f%%  %5d  %s\n",
			truncate(r.Key, 34),
			truncate(r.Harness, 12),
			truncate(r.Branch, 22),
			telemetry.FormatBytes(r.RSSBytes),
			r.CPUPercent,
			r.Procs,
			truncate(r.TopRoles, 30),
		)
	}

	// Footer / controls
	filterStatus := ""
	if m.EditingFilter {
		filterStatus = fmt.Sprintf("  |  Filter: %s_", m.Filter)
	} else if m.Filter != "" {
		filterStatus = fmt.Sprintf("  |  Filter: %q (Esc clear)", m.Filter)
	}
	fmt.Fprintf(&buf, "\n%s[s] sort:%s  [g] group:%s  [f] filter  [q] quit%s%s\n",
		dim, m.Sort, m.Group, filterStatus, reset)

	return buf.String()
}

func activeHarnesses(procs []telemetry.AttributedProcess) []string {
	set := make(map[telemetry.Harness]struct{})
	for _, p := range procs {
		if p.Harness != telemetry.HarnessStandalone {
			set[p.Harness] = struct{}{}
		}
	}
	out := make([]string, 0, len(set))
	for h := range set {
		out = append(out, string(h))
	}
	sort.Strings(out)
	return out
}

func truncate(s string, maxLen int) string {
	if maxLen <= 3 || len(s) <= maxLen {
		return s
	}
	return s[:maxLen-3] + "..."
}

// RunOptions configures the interactive `gov top` loop.
type RunOptions struct {
	Interval time.Duration
	Once     bool
	Stdin    *os.File
	Stdout   io.Writer
}

// Run executes `gov top` in either single-frame (`Once`) or full-screen interactive mode,
// cleanly restoring terminal state on quit or Ctrl-C.
func Run(ctx context.Context, provider Provider, opts RunOptions) error {
	if opts.Interval <= 0 {
		opts.Interval = 2 * time.Second
	}
	if opts.Stdout == nil {
		opts.Stdout = os.Stdout
	}
	if opts.Stdin == nil {
		opts.Stdin = os.Stdin
	}

	model := NewModel()
	model.Width, model.Height = detectTermSize()

	snap, err := provider.Fetch(ctx)
	if err != nil {
		return err
	}
	model.Last = snap

	if opts.Once || !isTerminal(opts.Stdin) {
		outFile, ok := opts.Stdout.(*os.File)
		model.Color = ok && isTerminal(outFile)
		_, writeErr := io.WriteString(opts.Stdout, model.RenderFrame())
		return writeErr
	}

	runCtx, cancel := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer cancel()

	restoreTerm := enterRawMode()
	defer restoreTerm()

	// Enter alternate screen buffer and hide cursor.
	_, _ = io.WriteString(opts.Stdout, "\x1b[?1049h\x1b[?25l")
	defer func() {
		_, _ = io.WriteString(opts.Stdout, "\x1b[?25h\x1b[?1049l")
	}()

	draw := func() {
		model.Width, model.Height = detectTermSize()
		// Move cursor home + clear to end of screen in a single write (zero flicker).
		frame := "\x1b[H" + model.RenderFrame() + "\x1b[J"
		_, _ = io.WriteString(opts.Stdout, frame)
	}
	draw()

	keyCh := make(chan byte, 16)
	go readKeys(runCtx, opts.Stdin, keyCh)

	ticker := time.NewTicker(opts.Interval)
	defer ticker.Stop()

	for {
		select {
		case <-runCtx.Done():
			return nil
		case b, ok := <-keyCh:
			if !ok {
				return nil
			}
			if model.HandleKey(b) {
				return nil
			}
			draw()
		case <-ticker.C:
			refreshCtx, refreshCancel := context.WithTimeout(runCtx, 1500*time.Millisecond)
			nextSnap, fetchErr := provider.Fetch(refreshCtx)
			refreshCancel()
			if fetchErr != nil {
				model.LastErr = fetchErr
			} else {
				model.Last = nextSnap
				model.LastErr = nil
			}
			draw()
		}
	}
}

func readKeys(ctx context.Context, stdin *os.File, ch chan<- byte) {
	defer close(ch)
	var buf [1]byte
	for {
		if ctx.Err() != nil {
			return
		}
		n, err := stdin.Read(buf[:])
		if err != nil {
			return
		}
		if n == 0 {
			continue
		}
		select {
		case ch <- buf[0]:
		case <-ctx.Done():
			return
		}
	}
}

func isTerminal(f *os.File) bool {
	if f == nil {
		return false
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}

func enterRawMode() func() {
	tty, err := os.Open("/dev/tty")
	if err != nil {
		return func() {}
	}
	defer func() { _ = tty.Close() }()

	saveCmd := exec.CommandContext(context.Background(), "stty", "-g")
	saveCmd.Stdin = tty
	savedBytes, err := saveCmd.Output()
	if err != nil {
		return func() {}
	}
	saved := strings.TrimSpace(string(savedBytes))

	// cbreak + -echo delivers single keys immediately while preserving Ctrl-C signals;
	// time 1 (100ms read timeout) lets the key reader goroutine observe ctx cancellation cleanly.
	rawCmd := exec.CommandContext(context.Background(), "stty", "cbreak", "-echo", "min", "0", "time", "1")
	rawCmd.Stdin = tty
	_ = rawCmd.Run()

	return func() {
		restoreTTY, openErr := os.Open("/dev/tty")
		if openErr != nil {
			return
		}
		defer func() { _ = restoreTTY.Close() }()
		restoreCmd := exec.CommandContext(context.Background(), "stty", saved)
		restoreCmd.Stdin = restoreTTY
		_ = restoreCmd.Run()
	}
}

func detectTermSize() (width, height int) {
	width, height = 110, 30
	tty, err := os.Open("/dev/tty")
	if err != nil {
		return width, height
	}
	defer func() { _ = tty.Close() }()

	cmd := exec.CommandContext(context.Background(), "stty", "size")
	cmd.Stdin = tty
	out, err := cmd.Output()
	if err != nil {
		return width, height
	}
	fields := strings.Fields(string(out))
	if len(fields) != 2 {
		return width, height
	}
	if h, err := strconv.Atoi(fields[0]); err == nil && h > 5 {
		height = h
	}
	if w, err := strconv.Atoi(fields[1]); err == nil && w > 40 {
		width = w
	}
	return width, height
}
