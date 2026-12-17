package telemetry

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/vivekkhimani/t3-gov/internal/osadapter"
)

const samplePSFixture = `  681     1   681  21856   0.0 /Applications/OrbStack.app/Contents/MacOS/OrbStack
  823     1   823   8784   0.0 /System/Library/PrivateFrameworks/TextInputUIMacHelper.framework/Versions/A/XPCServices/CursorUIViewService.xpc/Contents/MacOS/CursorUIViewService
 6748  6747  6747 242912  11.9 /Users/dev/.t3/runtime/versions/0.1.16/t3 serve
50751  6748 50751 128288   0.3 claude --output-format stream-json --model=claude-opus
66492  6748 66492 218768  56.6 /Users/dev/.local/bin/agy acp --gemini-dir /Users/dev/.t3/userdata/providers/antigravity
66551 66492 66492  81920   0.0 /Users/dev/.local/bin/gopls mcp
61726 61347 61726 107328   0.7 claude --worktree
61900 61726 61900  92160   0.0 /Users/dev/.local/bin/gopls mcp
61901 61726 61901 512000   1.2 node /Users/dev/work/app/node_modules/typescript/lib/tsserver.js
61902 50751 61902 614400   0.5 node /Users/dev/.t3/worktrees/app/wt-a/node_modules/typescript/lib/tsserver.js
70001     1 70001 307200   0.1 node /Users/dev/work/app/node_modules/.bin/next dev
70002 61726 70002 204800   0.1 node /Users/dev/work/app/node_modules/.bin/next dev
70003     1 70003 409600   0.2 /ms-playwright/chromium-1200/chrome-headless-shell --headless
`

func TestParsePSAndLSOF(t *testing.T) {
	t.Parallel()

	procs, err := ParsePSOutput(samplePSFixture)
	if err != nil {
		t.Fatalf("ParsePSOutput failed: %v", err)
	}
	if len(procs) != 13 {
		t.Fatalf("len(procs) = %d, want 13", len(procs))
	}
	if procs[2].PID != 6748 || procs[2].RSSBytes != 242912*1024 {
		t.Fatalf("unexpected proc[2]: %+v", procs[2])
	}

	lsofOut := "p6748\nf cwd\nn/Users/dev/work/app\np66551\nf cwd\nn/Users/dev/work/t3-gov\n"
	cwds := ParseLSOFCWD(lsofOut)
	if cwds[6748] != "/Users/dev/work/app" || cwds[66551] != "/Users/dev/work/t3-gov" {
		t.Fatalf("unexpected cwds: %+v", cwds)
	}
}

func TestClassifyAttributionAndOrphans(t *testing.T) {
	t.Parallel()

	procs, err := ParsePSOutput(samplePSFixture)
	if err != nil {
		t.Fatalf("ParsePSOutput failed: %v", err)
	}

	fakeResolve := func(dir string) WorktreeInfo {
		if dir == "" {
			return WorktreeInfo{}
		}
		return WorktreeInfo{Root: dir, Repo: "app", Name: filepath.Base(dir), Branch: "feat/test"}
	}

	attributed := Classify(procs, fakeResolve)
	byPID := make(map[int]AttributedProcess, len(attributed))
	for _, a := range attributed {
		byPID[a.PID] = a
	}

	// System service CursorUIViewService must NOT be misclassified as Cursor IDE.
	if got := byPID[823]; got.Harness != HarnessStandalone || got.Role != RoleOther {
		t.Errorf("CursorUIViewService misclassified: harness=%s role=%s", got.Harness, got.Role)
	}

	// Claude & Antigravity children of `t3 serve` attribute to t3code.
	if got := byPID[50751]; got.Harness != HarnessT3Code || got.Role != RoleAgent {
		t.Errorf("t3-spawned claude = (%s, %s), want (t3code, agent)", got.Harness, got.Role)
	}
	if got := byPID[66551]; got.Harness != HarnessT3Code || got.Role != RoleMCPStdio || got.MCPSignature != "gopls mcp" {
		t.Errorf("t3 gopls mcp = (%s, %s, %q), want (t3code, mcp-stdio, gopls mcp)", got.Harness, got.Role, got.MCPSignature)
	}

	// Standalone claude-code session.
	if got := byPID[61726]; got.Harness != HarnessClaudeCode || got.Role != RoleAgent {
		t.Errorf("standalone claude = (%s, %s), want (claude-code, agent)", got.Harness, got.Role)
	}

	// Orphaned dev server and headless browser (PPID=1).
	if !byPID[70001].Orphaned || byPID[70001].Role != RoleDevServer {
		t.Errorf("PID 70001 should be orphaned dev-server, got %+v", byPID[70001])
	}
	if !byPID[70003].Orphaned || byPID[70003].Role != RoleBrowser {
		t.Errorf("PID 70003 should be orphaned browser, got %+v", byPID[70003])
	}
	// Non-orphaned dev server (PPID=61726).
	if byPID[70002].Orphaned {
		t.Errorf("PID 70002 should not be orphaned")
	}
}

func TestAnalyzeFindingsAndSavingsMath(t *testing.T) {
	t.Parallel()

	procs, err := ParsePSOutput(samplePSFixture)
	if err != nil {
		t.Fatalf("ParsePSOutput failed: %v", err)
	}
	attributed := Classify(procs, func(string) WorktreeInfo { return WorktreeInfo{} })

	containers := ParseDockerPS(
		"abc1\tt3-wt1-postgres-1\tpostgres:17-alpine\tUp 10m\n" +
			"abc2\tt3-wt2-postgres-1\tpostgres:17-alpine\tUp 5m\n" +
			"abc3\tseamind-clickhouse-1\tclickhouse/clickhouse-server:24.8\tUp 1h\n",
	)

	hygiene := HygieneCheck{
		GOOS:                  "darwin",
		HasOrbStack:           false,
		HasDockerDesktop:      true,
		WorktreeCount:         15,
		SpotlightUnexcluded:   []string{"/Users/dev/.t3/worktrees"},
		TimeMachineUnexcluded: []string{"/Users/dev/.t3/worktrees"},
	}

	mem := osadapter.MemorySnapshot{
		TotalBytes:     16 * 1024 * 1024 * 1024,
		AvailableBytes: 3 * 1024 * 1024 * 1024,
		UsedBytes:      13 * 1024 * 1024 * 1024,
		Pressure:       osadapter.PressureWarn,
	}

	report := Analyze(mem, attributed, containers, hygiene)

	categories := make(map[string]Finding)
	for _, f := range report.Findings {
		categories[f.Category] = f
	}

	// 1. Duplicated gopls mcp (80 MiB + 90 MiB -> savings = 80 MiB).
	mcpFinding, ok := categories["mcp-stdio"]
	if !ok {
		t.Fatal("expected mcp-stdio duplicate finding")
	}
	if mcpFinding.EstSavingsBytes != 81920*1024 {
		t.Errorf("mcp savings = %d, want %d", mcpFinding.EstSavingsBytes, uint64(81920*1024))
	}

	// 2. Multiple tsserver LSPs (500 MiB + 600 MiB -> savings = 500 MiB).
	lspFinding, ok := categories["lsp"]
	if !ok {
		t.Fatal("expected lsp duplicate finding")
	}
	if lspFinding.EstSavingsBytes != 512000*1024 {
		t.Errorf("lsp savings = %d, want %d", lspFinding.EstSavingsBytes, uint64(512000*1024))
	}

	// 3. Orphaned dev server (300 MiB) + orphaned browser (400 MiB) = 700 MiB.
	orphanFinding, ok := categories["orphans"]
	if !ok {
		t.Fatal("expected orphans finding")
	}
	wantOrphan := uint64((307200 + 409600) * 1024)
	if orphanFinding.EstSavingsBytes != wantOrphan {
		t.Errorf("orphan savings = %d, want %d", orphanFinding.EstSavingsBytes, wantOrphan)
	}

	// 4. Duplicated Postgres containers (2x -> 1x savings = 256 MiB).
	dockerFinding, ok := categories["docker"]
	if !ok {
		t.Fatal("expected docker duplicate finding")
	}
	if dockerFinding.EstSavingsBytes != 256*1024*1024 {
		t.Errorf("docker savings = %d, want %d", dockerFinding.EstSavingsBytes, uint64(256*1024*1024))
	}

	// 5. macOS hygiene finding present.
	if _, ok := categories["macos-hygiene"]; !ok {
		t.Fatal("expected macos-hygiene finding")
	}

	if report.TotalEstSavingsBytes == 0 {
		t.Fatal("expected non-zero TotalEstSavingsBytes")
	}
}

func TestGitWorktreeResolver(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()

	// Main repo with .git/HEAD.
	repoDir := filepath.Join(tmp, "seamind_learn")
	if err := os.MkdirAll(filepath.Join(repoDir, ".git", "worktrees", "wt-a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Linked worktree with `.git` file pointing to parent repo's .git/worktrees/wt-a.
	wtDir := filepath.Join(tmp, "t3-worktrees", "wt-a")
	subDir := filepath.Join(wtDir, "backend", "app")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	gitPtr := "gitdir: " + filepath.Join(repoDir, ".git", "worktrees", "wt-a") + "\n"
	if err := os.WriteFile(filepath.Join(wtDir, ".git"), []byte(gitPtr), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, ".git", "worktrees", "wt-a", "HEAD"), []byte("ref: refs/heads/feat/gov-doctor\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	resolve := NewGitWorktreeResolver()

	mainInfo := resolve(repoDir)
	if mainInfo.Repo != "seamind_learn" || mainInfo.Branch != "main" {
		t.Errorf("mainInfo = %+v, want repo=seamind_learn branch=main", mainInfo)
	}

	wtInfo := resolve(subDir)
	if wtInfo.Root != wtDir || wtInfo.Repo != "seamind_learn" || wtInfo.Name != "wt-a" || wtInfo.Branch != "feat/gov-doctor" {
		t.Errorf("wtInfo = %+v, want root=%s repo=seamind_learn name=wt-a branch=feat/gov-doctor", wtInfo, wtDir)
	}
}
