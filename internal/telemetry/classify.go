package telemetry

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Harness identifies which coding harness owns a process.
type Harness string

const (
	HarnessT3Code      Harness = "t3code"
	HarnessClaudeCode  Harness = "claude-code"
	HarnessCodex       Harness = "codex"
	HarnessAntigravity Harness = "antigravity"
	HarnessCursor      Harness = "cursor"
	HarnessStandalone  Harness = "standalone"
)

// Role categorizes the resource-consumption role of a process.
type Role string

const (
	RoleMCPStdio   Role = "mcp-stdio"
	RoleLSP        Role = "lsp"
	RoleDevServer  Role = "dev-server"
	RoleBrowser    Role = "browser"
	RoleTestRunner Role = "test-runner"
	RoleDocker     Role = "docker"
	RoleAgent      Role = "agent"
	RoleOther      Role = "other"
)

// WorktreeInfo identifies the git worktree and branch for a process CWD.
type WorktreeInfo struct {
	Root   string `json:"root,omitempty"`
	Repo   string `json:"repo,omitempty"`
	Name   string `json:"name,omitempty"`
	Branch string `json:"branch,omitempty"`
}

// AttributedProcess pairs a raw Process with its inferred harness, role, and worktree.
type AttributedProcess struct {
	Process
	Harness      Harness      `json:"harness"`
	Role         Role         `json:"role"`
	Worktree     WorktreeInfo `json:"worktree,omitzero"`
	MCPSignature string       `json:"mcp_signature,omitempty"`
	Orphaned     bool         `json:"orphaned,omitempty"`
}

// WorktreeResolver maps a directory path to its git worktree metadata.
type WorktreeResolver func(dir string) WorktreeInfo

// Classify attributes every process in procs to a Harness, Role, Worktree, and orphan state.
func Classify(procs []Process, resolve WorktreeResolver) []AttributedProcess {
	if resolve == nil {
		resolve = NewGitWorktreeResolver()
	}

	byPID := make(map[int]int, len(procs))
	for i := range procs {
		byPID[procs[i].PID] = i
	}

	// Memoize harness lookup per PID so ancestor walks are O(N).
	harnessCache := make(map[int]Harness, len(procs))
	var resolveHarness func(idx int, depth int) Harness
	resolveHarness = func(idx int, depth int) Harness {
		pid := procs[idx].PID
		if h, ok := harnessCache[pid]; ok {
			return h
		}
		if depth > 32 {
			return HarnessStandalone
		}

		direct := detectDirectHarness(procs[idx].Command)
		// Check parent first so a claude/codex/agy provider spawned by `t3 serve`
		// attributes to t3code rather than masking its T3 Code parent.
		if pIdx, ok := byPID[procs[idx].PPID]; ok && procs[idx].PPID > 1 && pIdx != idx {
			parentHarness := resolveHarness(pIdx, depth+1)
			if parentHarness == HarnessT3Code {
				harnessCache[pid] = HarnessT3Code
				return HarnessT3Code
			}
			if direct != HarnessStandalone {
				harnessCache[pid] = direct
				return direct
			}
			if parentHarness != HarnessStandalone {
				harnessCache[pid] = parentHarness
				return parentHarness
			}
		}

		harnessCache[pid] = direct
		return direct
	}

	out := make([]AttributedProcess, len(procs))
	for i := range procs {
		p := procs[i]
		h := resolveHarness(i, 0)
		role := classifyRole(p.Command)

		var wt WorktreeInfo
		if p.CWD != "" {
			wt = resolve(p.CWD)
		}

		// Fall back to parsing a worktree path out of the command line if CWD was unavailable.
		if wt.Root == "" {
			if guessedDir := extractWorktreePathFromCmd(p.Command); guessedDir != "" {
				wt = resolve(guessedDir)
			}
		}

		var mcpSig string
		if role == RoleMCPStdio {
			mcpSig = normalizeMCPSignature(p.Command)
		}

		orphaned := isOrphanedProcess(p, role)

		out[i] = AttributedProcess{
			Process:      p,
			Harness:      h,
			Role:         role,
			Worktree:     wt,
			MCPSignature: mcpSig,
			Orphaned:     orphaned,
		}
	}

	return out
}

func detectDirectHarness(cmd string) Harness {
	fields := strings.Fields(cmd)
	if len(fields) == 0 {
		return HarnessStandalone
	}
	bin := filepath.Base(fields[0])
	lowBin := strings.ToLower(bin)
	lowCmd := strings.ToLower(cmd)

	// Exclude macOS system services (e.g. CursorUIViewService.xpc).
	if strings.HasPrefix(cmd, "/System/Library/") || strings.HasPrefix(cmd, "/usr/libexec/") {
		return HarnessStandalone
	}

	// T3 Code server/launcher/resource-monitor.
	if lowBin == "t3" || lowBin == "t3-resource-monitor" ||
		strings.Contains(lowCmd, "/.t3/runtime/") ||
		strings.Contains(lowCmd, "/t3code") {
		return HarnessT3Code
	}

	// Antigravity (`agy acp`, `antigravity-acp`, `antigravity`).
	if lowBin == "agy" || lowBin == "antigravity" || lowBin == "antigravity-acp" ||
		strings.Contains(lowCmd, "antigravity-acp") ||
		strings.Contains(lowCmd, "/antigravity/") {
		return HarnessAntigravity
	}

	// Claude Code (`claude`, `.claude/shell-snapshots`, `claude-code`).
	if lowBin == "claude" || lowBin == "claude-code" ||
		strings.Contains(lowCmd, "/.claude/shell-snapshots/") ||
		strings.Contains(lowCmd, "/@anthropic-ai/claude-code") {
		return HarnessClaudeCode
	}

	// Codex CLI (`codex`, `codex-code-mode-host`, `@openai/codex`).
	if lowBin == "codex" || strings.HasPrefix(lowBin, "codex-") ||
		strings.Contains(lowCmd, "/.codex/") ||
		strings.Contains(lowCmd, "/@openai/codex") {
		return HarnessCodex
	}

	// Cursor IDE (explicitly match app bundle or CLI, never CursorUIViewService).
	if strings.Contains(cmd, "/Applications/Cursor.app/") ||
		lowBin == "cursor" || lowBin == "cursor-agent" ||
		strings.Contains(lowCmd, "/.cursor/") {
		return HarnessCursor
	}

	return HarnessStandalone
}

func classifyRole(cmd string) Role {
	fields := strings.Fields(cmd)
	if len(fields) == 0 {
		return RoleOther
	}
	lowBin := strings.ToLower(filepath.Base(fields[0]))
	lowCmd := strings.ToLower(cmd)

	// Ignore macOS system frameworks/XPC services so they never pollute dev metrics.
	if strings.HasPrefix(cmd, "/System/Library/") || strings.HasPrefix(cmd, "/usr/libexec/") {
		return RoleOther
	}

	// 1. MCP stdio servers (must be checked before LSP so `gopls mcp` is categorized as mcp-stdio).
	if isMCPStdioCommand(lowBin, lowCmd, fields) {
		return RoleMCPStdio
	}

	// 2. Language servers (LSP).
	if isLSPCommand(lowBin, lowCmd) {
		return RoleLSP
	}

	// 3. Headless browsers / Playwright.
	if isBrowserCommand(lowBin, lowCmd) {
		return RoleBrowser
	}

	// 4. Test runners.
	if isTestRunnerCommand(lowBin, lowCmd) {
		return RoleTestRunner
	}

	// 5. Dev servers.
	if isDevServerCommand(lowBin, lowCmd) {
		return RoleDevServer
	}

	// 6. Docker / OrbStack daemons & CLI builds.
	if isDockerCommand(lowBin, lowCmd) {
		return RoleDocker
	}

	// 7. Coding harness / agent processes themselves.
	if detectDirectHarness(cmd) != HarnessStandalone {
		return RoleAgent
	}

	return RoleOther
}

func isMCPStdioCommand(lowBin, lowCmd string, fields []string) bool {
	if lowBin == "gopls" && len(fields) >= 2 && strings.EqualFold(fields[1], "mcp") {
		return true
	}
	mcpMarkers := []string{
		"mcp-server",
		"-mcp",
		"mcp_server",
		"@modelcontextprotocol/",
		"@upstash/context7-mcp",
		"chrome-devtools-mcp",
		"playwright-mcp",
		"terraform-mcp-server",
		"mcp-remote",
	}
	for _, m := range mcpMarkers {
		if strings.Contains(lowCmd, m) {
			return true
		}
	}
	// Match `... mcp` or `... mcp --stdio` without matching random paths containing "mcp".
	for i := 1; i < len(fields); i++ {
		if strings.EqualFold(fields[i], "mcp") {
			return true
		}
	}
	return false
}

func isLSPCommand(lowBin, lowCmd string) bool {
	// Skip gopls telemetry child helper from double-counting as a full LSP.
	if lowBin == "gopls" && strings.Contains(lowCmd, "telemetry") {
		return false
	}
	lspBins := []string{
		"gopls",
		"rust-analyzer",
		"pyright-langserver",
		"basedpyright-langserver",
		"clangd",
		"sourcekit-lsp",
		"terraform-ls",
		"typescript-language-server",
	}
	if slices.Contains(lspBins, lowBin) {
		return true
	}
	lspMarkers := []string{
		"tsserver.js",
		"pyright-langserver",
		"basedpyright-langserver",
		"typescript-language-server",
		"rust-analyzer",
		"ty server",
		"ruff server",
		"eslint_d",
	}
	for _, m := range lspMarkers {
		if strings.Contains(lowCmd, m) {
			return true
		}
	}
	return false
}

func isBrowserCommand(lowBin, lowCmd string) bool {
	if strings.Contains(lowCmd, "ms-playwright") || strings.Contains(lowCmd, "playwright") {
		return true
	}
	if strings.Contains(lowCmd, "--headless") &&
		(strings.Contains(lowCmd, "chrom") || strings.Contains(lowCmd, "webkit") || strings.Contains(lowCmd, "firefox")) {
		return true
	}
	if strings.Contains(lowBin, "headless_shell") || lowBin == "chrome-headless-shell" {
		return true
	}
	return false
}

func isTestRunnerCommand(lowBin, lowCmd string) bool {
	testBins := []string{"pytest", "vitest", "jest", "playwright"}
	if slices.Contains(testBins, lowBin) {
		return true
	}
	testMarkers := []string{
		" pytest",
		"/pytest",
		" vitest",
		"/vitest",
		" jest",
		"/jest",
		"test-storybook",
		"go test",
		"cargo test",
	}
	for _, m := range testMarkers {
		if strings.Contains(lowCmd, m) {
			return true
		}
	}
	return false
}

func isDevServerCommand(lowBin, lowCmd string) bool {
	devBins := []string{"uvicorn", "gunicorn", "next-server", "vite", "storybook"}
	if slices.Contains(devBins, lowBin) {
		return true
	}
	devMarkers := []string{
		"next dev",
		"next-server",
		"bin/next dev",
		"vite ",
		"/vite",
		"uvicorn ",
		"/uvicorn",
		"storybook dev",
		"start-storybook",
		"webpack-dev-server",
		"turbopack",
	}
	for _, m := range devMarkers {
		if strings.Contains(lowCmd, m) {
			return true
		}
	}
	return false
}

func isDockerCommand(lowBin, lowCmd string) bool {
	if lowBin == "orbstack" || lowBin == "dockerd" || lowBin == "containerd" || lowBin == "com.docker.backend" {
		return true
	}
	if strings.Contains(lowCmd, "/applications/orbstack.app/") ||
		strings.Contains(lowCmd, "/applications/docker.app/") ||
		strings.Contains(lowCmd, "orbstack helper") {
		return true
	}
	return false
}

func isOrphanedProcess(p Process, role Role) bool {
	if p.PPID != 1 {
		return false
	}
	switch role {
	case RoleDevServer, RoleBrowser, RoleTestRunner, RoleMCPStdio:
		return true
	case RoleLSP, RoleDocker, RoleAgent, RoleOther:
		return false
	default:
		return false
	}
}

// normalizeMCPSignature reduces an MCP stdio command to a stable server identity
// so identical servers across sessions can be grouped for mcp-mux savings math.
func normalizeMCPSignature(cmd string) string {
	fields := strings.Fields(cmd)
	if len(fields) == 0 {
		return ""
	}
	bin := filepath.Base(fields[0])
	// For wrappers like node/npx/uvx/python, keep the package or script name.
	if bin == "node" || bin == "npx" || bin == "uvx" || bin == "python" || bin == "python3" {
		for _, tok := range fields[1:] {
			if strings.HasPrefix(tok, "-") {
				continue
			}
			// Drop version suffixes like @1.2.3 on npm packages while preserving @scope/pkg.
			if strings.HasPrefix(tok, "@") {
				if idx := strings.LastIndex(tok, "@"); idx > 0 {
					tok = tok[:idx]
				}
				return bin + " " + tok
			}
			return bin + " " + filepath.Base(tok)
		}
	}
	if len(fields) >= 2 && !strings.HasPrefix(fields[1], "-") {
		return bin + " " + fields[1]
	}
	return bin
}

func extractWorktreePathFromCmd(cmd string) string {
	for tok := range strings.FieldsSeq(cmd) {
		if !strings.HasPrefix(tok, "/") {
			continue
		}
		if strings.Contains(tok, "/worktrees/") {
			if idx := strings.Index(tok, "/worktrees/"); idx >= 0 {
				rest := tok[idx+len("/worktrees/"):]
				parts := strings.Split(rest, "/")
				if len(parts) >= 2 {
					// e.g. ~/.t3/worktrees/<repo>/<wt-slug>/...
					return tok[:idx+len("/worktrees/")] + parts[0] + "/" + parts[1]
				}
				if len(parts) == 1 && parts[0] != "" {
					// e.g. repo/.claude/worktrees/<wt-slug>
					return tok[:idx+len("/worktrees/")] + parts[0]
				}
			}
		}
	}
	return ""
}

// NewGitWorktreeResolver creates a memoized pure-Go git worktree resolver
// that walks upward for `.git` without spawning git subprocesses.
func NewGitWorktreeResolver() WorktreeResolver {
	cache := make(map[string]WorktreeInfo)
	return func(dir string) WorktreeInfo {
		if dir == "" {
			return WorktreeInfo{}
		}
		clean := filepath.Clean(dir)
		if info, ok := cache[clean]; ok {
			return info
		}
		info := resolveGitWorktree(clean)
		cache[clean] = info
		return info
	}
}

func resolveGitWorktree(startDir string) WorktreeInfo {
	curr := startDir
	for range 20 {
		gitPath := filepath.Join(curr, ".git")
		fi, err := os.Stat(gitPath)
		if err == nil {
			branch := readGitHeadBranch(gitPath, fi.IsDir())
			name := filepath.Base(curr)
			repo := name
			if !fi.IsDir() {
				if parentRepo := inferRepoFromWorktreeGitFile(gitPath); parentRepo != "" {
					repo = parentRepo
				}
			}
			return WorktreeInfo{
				Root:   curr,
				Repo:   repo,
				Name:   name,
				Branch: branch,
			}
		}
		parent := filepath.Dir(curr)
		if parent == curr {
			break
		}
		curr = parent
	}
	return WorktreeInfo{}
}

func readGitHeadBranch(gitPath string, isDir bool) string {
	var headPath string
	if isDir {
		headPath = filepath.Join(gitPath, "HEAD")
	} else {
		//nolint:gosec // read-only inspection of local worktree .git pointer file
		raw, err := os.ReadFile(gitPath)
		if err != nil {
			return ""
		}
		gitDir, ok := parseGitDirPointer(string(raw), filepath.Dir(gitPath))
		if !ok {
			return ""
		}
		headPath = filepath.Join(gitDir, "HEAD")
	}

	//nolint:gosec // read-only inspection of local git HEAD file
	headRaw, err := os.ReadFile(headPath)
	if err != nil {
		return ""
	}
	return parseGitHead(string(headRaw))
}

func inferRepoFromWorktreeGitFile(gitFilePath string) string {
	//nolint:gosec // read-only inspection of local worktree .git pointer file
	raw, err := os.ReadFile(gitFilePath)
	if err != nil {
		return ""
	}
	gitDir, ok := parseGitDirPointer(string(raw), filepath.Dir(gitFilePath))
	if !ok {
		return ""
	}
	// Linked worktree gitdir typically looks like /path/to/<repo>/.git/worktrees/<wt>
	if before, _, found := strings.Cut(gitDir, string(filepath.Separator)+".git"+string(filepath.Separator)+"worktrees"); found {
		return filepath.Base(before)
	}
	return ""
}

func parseGitDirPointer(content, baseDir string) (string, bool) {
	line := strings.TrimSpace(content)
	dir, ok := strings.CutPrefix(line, "gitdir:")
	if !ok {
		return "", false
	}
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return "", false
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Clean(filepath.Join(baseDir, dir))
	}
	return dir, true
}

func parseGitHead(content string) string {
	line := strings.TrimSpace(content)
	if ref, ok := strings.CutPrefix(line, "ref:"); ok {
		ref = strings.TrimSpace(ref)
		return strings.TrimPrefix(ref, "refs/heads/")
	}
	if len(line) >= 7 {
		return line[:7]
	}
	return line
}
