package telemetry

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vivekkhimani/t3-gov/internal/osadapter"
)

// Severity ranks a doctor finding.
type Severity string

const (
	SeverityHigh Severity = "high"
	SeverityWarn Severity = "warn"
	SeverityInfo Severity = "info"
)

// ContainerInfo describes a running Docker/OrbStack container.
type ContainerInfo struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Image   string `json:"image"`
	Status  string `json:"status"`
	Service string `json:"service,omitempty"` // postgres | clickhouse | valkey | redis | mysql | mongo
}

// GroupSummary aggregates resource consumption by harness, role, or worktree.
type GroupSummary struct {
	Key        string  `json:"key"`
	Harness    string  `json:"harness,omitempty"`
	Branch     string  `json:"branch,omitempty"`
	Processes  int     `json:"processes"`
	RSSBytes   uint64  `json:"rss_bytes"`
	CPUPercent float64 `json:"cpu_percent"`
}

// Finding represents one concrete RAM waste or hygiene observation from gov doctor.
type Finding struct {
	Severity        Severity `json:"severity"`
	Category        string   `json:"category"`
	Title           string   `json:"title"`
	Detail          string   `json:"detail"`
	Recommendation  string   `json:"recommendation"`
	EstSavingsBytes uint64   `json:"est_savings_bytes,omitempty"`
}

// HygieneCheck captures host-specific read-only hygiene signals (macOS Spotlight/TM/OrbStack).
type HygieneCheck struct {
	GOOS                  string   `json:"goos"`
	HasOrbStack           bool     `json:"has_orbstack"`
	HasDockerDesktop      bool     `json:"has_docker_desktop"`
	WorktreeDirs          []string `json:"worktree_dirs,omitempty"`
	WorktreeCount         int      `json:"worktree_count"`
	SpotlightUnexcluded   []string `json:"spotlight_unexcluded,omitempty"`
	TimeMachineUnexcluded []string `json:"time_machine_unexcluded,omitempty"`
}

// DoctorReport is the complete read-only output of `gov doctor`.
type DoctorReport struct {
	Memory               osadapter.MemorySnapshot `json:"memory"`
	ScanDurationMS       int64                    `json:"scan_duration_ms"`
	TotalProcesses       int                      `json:"total_processes"`
	TrackedProcesses     int                      `json:"tracked_processes"`
	TrackedRSSBytes      uint64                   `json:"tracked_rss_bytes"`
	ByHarness            []GroupSummary           `json:"by_harness"`
	ByRole               []GroupSummary           `json:"by_role"`
	ByWorktree           []GroupSummary           `json:"by_worktree"`
	TopProcesses         []AttributedProcess      `json:"top_processes,omitempty"`
	Containers           []ContainerInfo          `json:"containers,omitempty"`
	Hygiene              HygieneCheck             `json:"hygiene"`
	Findings             []Finding                `json:"findings"`
	TotalEstSavingsBytes uint64                   `json:"total_est_savings_bytes"`
}

// DoctorDeps allows injecting live host probes or fakes in unit tests.
type DoctorDeps struct {
	OSAdapter osadapter.OSAdapter
	Scanner   *Scanner
	RunCmd    func(ctx context.Context, name string, args ...string) (string, error)
	GOOS      string
	HomeDir   string
}

// RunDoctor executes a strictly read-only host audit in parallel to stay well under 1.5s.
func RunDoctor(ctx context.Context, deps DoctorDeps) (DoctorReport, error) {
	start := time.Now()

	adapter := deps.OSAdapter
	if adapter == nil {
		adapter = osadapter.New()
	}
	scanner := deps.Scanner
	if scanner == nil {
		scanner = DefaultScanner()
	}
	runCmd := deps.RunCmd
	if runCmd == nil {
		runCmd = defaultRunCmd
	}
	goos := deps.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	homeDir := deps.HomeDir
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}

	var (
		memSnap    osadapter.MemorySnapshot
		memErr     error
		rawProcs   []Process
		procErr    error
		containers []ContainerInfo
		wg         sync.WaitGroup
	)

	wg.Add(3)
	go func() {
		defer wg.Done()
		mCtx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
		defer cancel()
		memSnap, memErr = adapter.MemoryState(mCtx)
	}()

	go func() {
		defer wg.Done()
		pCtx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
		defer cancel()
		rawProcs, procErr = scanner.Scan(pCtx)
	}()

	go func() {
		defer wg.Done()
		dCtx, cancel := context.WithTimeout(ctx, 700*time.Millisecond)
		defer cancel()
		containers = scanDockerContainers(dCtx, runCmd)
	}()

	wg.Wait()

	if memErr != nil {
		return DoctorReport{}, fmt.Errorf("reading memory state: %w", memErr)
	}
	if procErr != nil {
		return DoctorReport{}, fmt.Errorf("scanning processes: %w", procErr)
	}

	attributed := Classify(rawProcs, NewGitWorktreeResolver())
	hygiene := inspectHygiene(ctx, goos, homeDir, attributed, runCmd)

	report := Analyze(memSnap, attributed, containers, hygiene)
	report.ScanDurationMS = time.Since(start).Milliseconds()
	return report, nil
}

// Analyze computes all groupings, waste findings, and estimated RAM savings purely
// from collected snapshots (zero I/O, deterministic for unit testing).
func Analyze(
	mem osadapter.MemorySnapshot,
	procs []AttributedProcess,
	containers []ContainerInfo,
	hygiene HygieneCheck,
) DoctorReport {
	report := DoctorReport{
		Memory:         mem,
		TotalProcesses: len(procs),
		Containers:     containers,
		Hygiene:        hygiene,
	}

	harnessMap := make(map[string]*GroupSummary)
	roleMap := make(map[string]*GroupSummary)
	wtMap := make(map[string]*GroupSummary)

	var tracked []AttributedProcess
	for i := range procs {
		p := procs[i]
		// Track processes that belong to a coding harness or a dev/agent workload role.
		if p.Harness == HarnessStandalone && p.Role == RoleOther {
			continue
		}
		report.TrackedProcesses++
		report.TrackedRSSBytes += p.RSSBytes
		tracked = append(tracked, p)

		addGroup(harnessMap, string(p.Harness), "", "", p.RSSBytes, p.CPUPercent)
		addGroup(roleMap, string(p.Role), "", "", p.RSSBytes, p.CPUPercent)
		if p.Worktree.Root != "" {
			wtKey := p.Worktree.Repo + "/" + p.Worktree.Name
			if p.Worktree.Repo == "" || p.Worktree.Repo == p.Worktree.Name {
				wtKey = p.Worktree.Name
			}
			addGroup(wtMap, wtKey, string(p.Harness), p.Worktree.Branch, p.RSSBytes, p.CPUPercent)
		}
	}

	sort.Slice(tracked, func(i, j int) bool {
		if tracked[i].RSSBytes != tracked[j].RSSBytes {
			return tracked[i].RSSBytes > tracked[j].RSSBytes
		}
		return tracked[i].PID < tracked[j].PID
	})
	if len(tracked) > 8 {
		tracked = tracked[:8]
	}
	report.TopProcesses = tracked

	report.ByHarness = sortGroupsByRSS(harnessMap)
	report.ByRole = sortGroupsByRSS(roleMap)
	report.ByWorktree = sortGroupsByRSS(wtMap)

	var findings []Finding
	findings = append(findings, findDuplicateMCPServers(procs)...)
	findings = append(findings, findMultipleLSPs(procs)...)
	findings = append(findings, findOrphanedAndIdleWorkloads(procs)...)
	findings = append(findings, findHighProcWorktrees(report.ByWorktree)...)
	findings = append(findings, findDockerWaste(containers)...)
	findings = append(findings, findHygieneIssues(hygiene)...)

	// Sort findings: high -> warn -> info, then highest estimated savings first.
	sort.Slice(findings, func(i, j int) bool {
		ri, rj := severityRank(findings[i].Severity), severityRank(findings[j].Severity)
		if ri != rj {
			return ri < rj
		}
		if findings[i].EstSavingsBytes != findings[j].EstSavingsBytes {
			return findings[i].EstSavingsBytes > findings[j].EstSavingsBytes
		}
		return findings[i].Title < findings[j].Title
	})

	var totalSavings uint64
	for _, f := range findings {
		totalSavings += f.EstSavingsBytes
	}

	report.Findings = findings
	report.TotalEstSavingsBytes = totalSavings
	return report
}

func addGroup(m map[string]*GroupSummary, key, harness, branch string, rss uint64, cpu float64) {
	g, ok := m[key]
	if !ok {
		g = &GroupSummary{Key: key, Harness: harness, Branch: branch}
		m[key] = g
	}
	g.Processes++
	g.RSSBytes += rss
	g.CPUPercent += cpu
}

func sortGroupsByRSS(m map[string]*GroupSummary) []GroupSummary {
	out := make([]GroupSummary, 0, len(m))
	for _, g := range m {
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].RSSBytes != out[j].RSSBytes {
			return out[i].RSSBytes > out[j].RSSBytes
		}
		return out[i].Key < out[j].Key
	})
	return out
}

func severityRank(s Severity) int {
	switch s {
	case SeverityHigh:
		return 0
	case SeverityWarn:
		return 1
	case SeverityInfo:
		return 2
	default:
		return 3
	}
}

func findDuplicateMCPServers(procs []AttributedProcess) []Finding {
	type bucket struct {
		count    int
		totalRSS uint64
		maxRSS   uint64
	}
	groups := make(map[string]*bucket)
	for _, p := range procs {
		if p.Role != RoleMCPStdio || p.MCPSignature == "" {
			continue
		}
		b, ok := groups[p.MCPSignature]
		if !ok {
			b = &bucket{}
			groups[p.MCPSignature] = b
		}
		b.count++
		b.totalRSS += p.RSSBytes
		if p.RSSBytes > b.maxRSS {
			b.maxRSS = p.RSSBytes
		}
	}

	var findings []Finding
	for sig, b := range groups {
		if b.count < 2 {
			continue
		}
		savings := b.totalRSS - b.maxRSS
		sev := SeverityWarn
		if savings >= 200*1024*1024 || b.count >= 4 {
			sev = SeverityHigh
		}
		findings = append(findings, Finding{
			Severity:        sev,
			Category:        "mcp-stdio",
			Title:           fmt.Sprintf("Duplicated stdio MCP server: %s (%dx)", sig, b.count),
			Detail:          fmt.Sprintf("%d instances consuming %s total RSS", b.count, FormatBytes(b.totalRSS)),
			Recommendation:  "Share 1 persistent backend across harnesses via `gov mcp-mux` (Slice 9).",
			EstSavingsBytes: savings,
		})
	}
	return findings
}

func findMultipleLSPs(procs []AttributedProcess) []Finding {
	type bucket struct {
		count    int
		totalRSS uint64
		maxRSS   uint64
	}
	groups := make(map[string]*bucket)
	for _, p := range procs {
		if p.Role != RoleLSP {
			continue
		}
		name := normalizeLSPName(p.Command)
		b, ok := groups[name]
		if !ok {
			b = &bucket{}
			groups[name] = b
		}
		b.count++
		b.totalRSS += p.RSSBytes
		if p.RSSBytes > b.maxRSS {
			b.maxRSS = p.RSSBytes
		}
	}

	var findings []Finding
	for name, b := range groups {
		if b.count < 2 {
			continue
		}
		savings := b.totalRSS - b.maxRSS
		sev := SeverityWarn
		if b.totalRSS >= 1024*1024*1024 {
			sev = SeverityHigh
		}
		findings = append(findings, Finding{
			Severity:        sev,
			Category:        "lsp",
			Title:           fmt.Sprintf("Multiple %s language servers (%dx)", name, b.count),
			Detail:          fmt.Sprintf("%d instances using %s total RSS across worktrees", b.count, FormatBytes(b.totalRSS)),
			Recommendation:  "Close idle worktree editors or scope language servers per active session.",
			EstSavingsBytes: savings,
		})
	}
	return findings
}

func normalizeLSPName(cmd string) string {
	low := strings.ToLower(cmd)
	switch {
	case strings.Contains(low, "tsserver"):
		return "tsserver"
	case strings.Contains(low, "basedpyright"):
		return "basedpyright"
	case strings.Contains(low, "pyright"):
		return "pyright"
	case strings.Contains(low, "rust-analyzer"):
		return "rust-analyzer"
	case strings.Contains(low, "gopls"):
		return "gopls"
	case strings.Contains(low, "ty server"):
		return "ty"
	case strings.Contains(low, "clangd"):
		return "clangd"
	case strings.Contains(low, "sourcekit-lsp"):
		return "sourcekit-lsp"
	default:
		fields := strings.Fields(cmd)
		if len(fields) > 0 {
			return filepath.Base(fields[0])
		}
		return "lsp"
	}
}

func findOrphanedAndIdleWorkloads(procs []AttributedProcess) []Finding {
	var (
		findings    []Finding
		orphanCount int
		orphanRSS   uint64
		devCount    int
		devRSS      uint64
		devMaxRSS   uint64
		browserCnt  int
		browserRSS  uint64
	)

	for _, p := range procs {
		if p.Orphaned {
			orphanCount++
			orphanRSS += p.RSSBytes
		}
		switch p.Role {
		case RoleDevServer:
			devCount++
			devRSS += p.RSSBytes
			if p.RSSBytes > devMaxRSS {
				devMaxRSS = p.RSSBytes
			}
		case RoleBrowser:
			browserCnt++
			browserRSS += p.RSSBytes
		case RoleMCPStdio, RoleLSP, RoleTestRunner, RoleDocker, RoleAgent, RoleOther:
		}
	}

	if orphanCount > 0 {
		findings = append(findings, Finding{
			Severity:        SeverityHigh,
			Category:        "orphans",
			Title:           fmt.Sprintf("%d orphaned dev/browser/MCP processes (PPID=1)", orphanCount),
			Detail:          fmt.Sprintf("Reparented processes still holding %s RSS after parent exit", FormatBytes(orphanRSS)),
			Recommendation:  "Run commands under `gov run` (`setpgid` process-group reaper, Slice 5) so interrupted turns leave zero orphans.",
			EstSavingsBytes: orphanRSS,
		})
	}

	if devCount >= 2 {
		findings = append(findings, Finding{
			Severity:        SeverityWarn,
			Category:        "dev-servers",
			Title:           fmt.Sprintf("%d concurrent dev servers running", devCount),
			Detail:          fmt.Sprintf("Dev servers consuming %s RSS across worktrees", FormatBytes(devRSS)),
			Recommendation:  "Enable `idle_dev_server_ttl` + wake-on-hit `*.localhost` proxy (Slice 8) to hibernate idle servers.",
			EstSavingsBytes: devRSS - devMaxRSS,
		})
	}

	if browserCnt >= 2 || browserRSS >= 400*1024*1024 {
		sev := SeverityWarn
		if browserRSS >= 1024*1024*1024 {
			sev = SeverityHigh
		}
		findings = append(findings, Finding{
			Severity:        sev,
			Category:        "browser",
			Title:           fmt.Sprintf("%d headless browser/Playwright processes (%s)", browserCnt, FormatBytes(browserRSS)),
			Detail:          fmt.Sprintf("Headless browser instances holding %s RSS", FormatBytes(browserRSS)),
			Recommendation:  "Cap concurrent Playwright suites via `classes.browser-e2e.max_concurrent = 1` in gov.toml.",
			EstSavingsBytes: browserRSS / 2,
		})
	}

	return findings
}

func findHighProcWorktrees(worktrees []GroupSummary) []Finding {
	var findings []Finding
	for _, wt := range worktrees {
		if wt.Processes < 20 {
			continue
		}
		findings = append(findings, Finding{
			Severity:       SeverityWarn,
			Category:       "worktree-procs",
			Title:          fmt.Sprintf("High process count in worktree %s (%d procs)", wt.Key, wt.Processes),
			Detail:         fmt.Sprintf("%d live processes (%s RSS) under %s — often lingering background shells/watchers", wt.Processes, FormatBytes(wt.RSSBytes), wt.Harness),
			Recommendation: "Inspect with `gov top` and run `gov reap` (or settle the thread) to clean up idle subshells.",
		})
	}
	return findings
}

func findDockerWaste(containers []ContainerInfo) []Finding {
	if len(containers) == 0 {
		return nil
	}

	var findings []Finding
	serviceCounts := make(map[string]int)
	var perWorktreeDBs []string

	for _, c := range containers {
		if c.Service != "" {
			serviceCounts[c.Service]++
			lowName := strings.ToLower(c.Name)
			if strings.Contains(lowName, "t3-") || strings.Contains(lowName, "agent-") || strings.Contains(lowName, "wt-") {
				perWorktreeDBs = append(perWorktreeDBs, c.Name)
			}
		}
	}

	for svc, count := range serviceCounts {
		if count < 2 {
			continue
		}
		perInstance := estimatedContainerSavingsBytes(svc)
		savings := uint64(count-1) * perInstance
		findings = append(findings, Finding{
			Severity:        SeverityHigh,
			Category:        "docker",
			Title:           fmt.Sprintf("Duplicated %s containers (%dx)", svc, count),
			Detail:          fmt.Sprintf("%d running %s containers across stacks", count, svc),
			Recommendation:  "Consolidate onto 1x shared data plane via `gov wt up` (`pg-template` / `clickhouse-db` / `valkey-prefix`, Slice 7).",
			EstSavingsBytes: savings,
		})
	}

	if len(perWorktreeDBs) > 0 && len(findings) == 0 {
		findings = append(findings, Finding{
			Severity:       SeverityInfo,
			Category:       "docker",
			Title:          fmt.Sprintf("Per-worktree data-plane container detected (%d)", len(perWorktreeDBs)),
			Detail:         "Running worktree container(s): " + strings.Join(perWorktreeDBs, ", "),
			Recommendation: "Replace per-worktree compose DBs with 1x shared Postgres template clone (`gov wt up`, Slice 7).",
		})
	}

	if len(containers) >= 8 {
		findings = append(findings, Finding{
			Severity:       SeverityWarn,
			Category:       "docker",
			Title:          fmt.Sprintf("%d running containers", len(containers)),
			Detail:         "High local container count increases memory overhead and port-collision risk across worktrees",
			Recommendation: "Keep only 1x shared data plane running in OrbStack via `plugins.compose-shared`.",
		})
	}

	return findings
}

func estimatedContainerSavingsBytes(service string) uint64 {
	const mb = 1024 * 1024
	switch service {
	case "clickhouse":
		return 512 * mb
	case "postgres", "mysql", "mongo":
		return 256 * mb
	case "valkey", "redis":
		return 64 * mb
	default:
		return 128 * mb
	}
}

func findHygieneIssues(h HygieneCheck) []Finding {
	if h.GOOS != "darwin" {
		return nil
	}

	var findings []Finding
	if len(h.SpotlightUnexcluded) > 0 {
		sev := SeverityWarn
		if h.WorktreeCount >= 10 {
			sev = SeverityHigh
		}
		findings = append(findings, Finding{
			Severity:       sev,
			Category:       "macos-hygiene",
			Title:          fmt.Sprintf("Spotlight indexing active on %d worktree root(s) (%d worktrees)", len(h.SpotlightUnexcluded), h.WorktreeCount),
			Detail:         "Missing `.metadata_never_index` in: " + strings.Join(h.SpotlightUnexcluded, ", "),
			Recommendation: "Disable Spotlight on worktrees: `touch <worktree-root>/.metadata_never_index`.",
		})
	}

	if len(h.TimeMachineUnexcluded) > 0 {
		findings = append(findings, Finding{
			Severity:       SeverityInfo,
			Category:       "macos-hygiene",
			Title:          fmt.Sprintf("Time Machine not excluding %d worktree root(s)", len(h.TimeMachineUnexcluded)),
			Detail:         "Unexcluded directories: " + strings.Join(h.TimeMachineUnexcluded, ", "),
			Recommendation: "Exclude ephemeral worktrees from backups: `tmutil addexclusion <worktree-root>`.",
		})
	}

	if !h.HasOrbStack && h.HasDockerDesktop {
		findings = append(findings, Finding{
			Severity:       SeverityWarn,
			Category:       "macos-hygiene",
			Title:          "Docker Desktop detected without OrbStack",
			Detail:         "Docker Desktop reserves a static VM RAM slice; OrbStack dynamically returns unused RAM to macOS",
			Recommendation: "Consider OrbStack (`brew install --cask orbstack`) for lower steady-state RAM usage.",
		})
	}

	return findings
}

func scanDockerContainers(
	ctx context.Context,
	run func(ctx context.Context, name string, args ...string) (string, error),
) []ContainerInfo {
	out, err := run(ctx, "docker", "ps", "--format", "{{.ID}}\t{{.Names}}\t{{.Image}}\t{{.Status}}")
	if err != nil {
		return nil
	}
	return ParseDockerPS(out)
}

// ParseDockerPS parses tab-separated `docker ps --format` output.
func ParseDockerPS(out string) []ContainerInfo {
	var containers []ContainerInfo
	for raw := range strings.SplitSeq(out, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 4 {
			continue
		}
		c := ContainerInfo{
			ID:      parts[0],
			Name:    parts[1],
			Image:   parts[2],
			Status:  parts[3],
			Service: classifyContainerService(parts[1], parts[2]),
		}
		containers = append(containers, c)
	}
	return containers
}

func classifyContainerService(name, image string) string {
	combined := strings.ToLower(name + " " + image)
	switch {
	case strings.Contains(combined, "postgres"):
		return "postgres"
	case strings.Contains(combined, "clickhouse"):
		return "clickhouse"
	case strings.Contains(combined, "valkey"):
		return "valkey"
	case strings.Contains(combined, "redis"):
		return "redis"
	case strings.Contains(combined, "mysql") || strings.Contains(combined, "mariadb"):
		return "mysql"
	case strings.Contains(combined, "mongo"):
		return "mongo"
	default:
		return ""
	}
}

func inspectHygiene(
	ctx context.Context,
	goos, homeDir string,
	procs []AttributedProcess,
	run func(ctx context.Context, name string, args ...string) (string, error),
) HygieneCheck {
	h := HygieneCheck{GOOS: goos}
	if goos != "darwin" {
		return h
	}

	if _, err := exec.LookPath("orb"); err == nil {
		h.HasOrbStack = true
	} else if _, err := os.Stat("/Applications/OrbStack.app"); err == nil {
		h.HasOrbStack = true
	}
	if _, err := os.Stat("/Applications/Docker.app"); err == nil {
		h.HasDockerDesktop = true
	}

	dirSet := make(map[string]struct{})
	addIfDir := func(p string) {
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			dirSet[filepath.Clean(p)] = struct{}{}
		}
	}

	if homeDir != "" {
		addIfDir(filepath.Join(homeDir, ".t3", "worktrees"))
		addIfDir(filepath.Join(homeDir, ".claude", "worktrees"))
	}
	for _, p := range procs {
		if p.Worktree.Root == "" {
			continue
		}
		if before, _, ok := strings.Cut(p.Worktree.Root, "/worktrees/"); ok {
			addIfDir(before + "/worktrees")
		}
		addIfDir(filepath.Join(p.Worktree.Root, ".claude", "worktrees"))
	}

	dirs := make([]string, 0, len(dirSet))
	for d := range dirSet {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	h.WorktreeDirs = dirs

	// Count immediate worktrees (1 or 2 levels deep for ~/.t3/worktrees/<repo>/<wt>).
	for _, d := range dirs {
		h.WorktreeCount += countWorktrees(d)
		if _, err := os.Stat(filepath.Join(d, ".metadata_never_index")); err != nil {
			h.SpotlightUnexcluded = append(h.SpotlightUnexcluded, d)
		}
	}

	// Run tmutil checks concurrently with a tight timeout so hygiene never stalls doctor.
	if len(dirs) > 0 {
		tmCtx, cancel := context.WithTimeout(ctx, 600*time.Millisecond)
		defer cancel()

		var (
			mu sync.Mutex
			wg sync.WaitGroup
		)
		for _, d := range dirs {
			wg.Add(1)
			go func(dir string) {
				defer wg.Done()
				out, err := run(tmCtx, "tmutil", "isexcluded", dir)
				if err != nil {
					return
				}
				if strings.Contains(out, "[Included]") {
					mu.Lock()
					h.TimeMachineUnexcluded = append(h.TimeMachineUnexcluded, dir)
					mu.Unlock()
				}
			}(d)
		}
		wg.Wait()
		sort.Strings(h.TimeMachineUnexcluded)
	}

	return h
}

func countWorktrees(root string) int {
	entries, err := os.ReadDir(root)
	if err != nil {
		return 0
	}
	count := 0
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		sub := filepath.Join(root, e.Name())
		// If this child itself has .git, it is a worktree (e.g. .claude/worktrees/<wt>).
		if _, err := os.Stat(filepath.Join(sub, ".git")); err == nil {
			count++
			continue
		}
		// Otherwise check one level deeper (e.g. ~/.t3/worktrees/<repo>/<wt>).
		nested, err := os.ReadDir(sub)
		if err != nil {
			continue
		}
		for _, ne := range nested {
			if ne.IsDir() && !strings.HasPrefix(ne.Name(), ".") {
				count++
			}
		}
	}
	return count
}

// FormatBytes renders byte counts concisely in human-readable units.
func FormatBytes(b uint64) string {
	const (
		kiB = 1024
		miB = 1024 * kiB
		giB = 1024 * miB
	)
	switch {
	case b >= giB:
		return fmt.Sprintf("%.2f GB", float64(b)/float64(giB))
	case b >= miB:
		return fmt.Sprintf("%.1f MB", float64(b)/float64(miB))
	case b >= kiB:
		return fmt.Sprintf("%.0f KB", float64(b)/float64(kiB))
	default:
		return fmt.Sprintf("%d B", b)
	}
}
