package harness

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vivekkhimani/t3-gov/internal/config"
)

func testConfig() config.Config {
	cfg := config.Default()
	cfg.Classes["compose-guard"] = config.ClassConfig{
		Match:   []string{"docker compose up", "docker-compose up"},
		Action:  "redirect",
		Message: "Shared data plane is managed by govd. Run `gov wt up` instead.",
	}
	return cfg
}

func TestGoldenHookOutputs(t *testing.T) {
	t.Parallel()
	cfg := testConfig()

	tests := []struct {
		name       string
		harness    HarnessName
		stdin      string
		wantAction string
		wantJSON   string
	}{
		{
			name:       "claude light command pass",
			harness:    Claude,
			stdin:      `{"session_id":"s1","cwd":"/repo","tool_name":"Bash","tool_input":{"command":"git status --short"}}`,
			wantAction: "pass",
			wantJSON:   `{}`,
		},
		{
			name:       "claude heavy command rewrite",
			harness:    Claude,
			stdin:      `{"session_id":"s1","cwd":"/repo","tool_name":"Bash","tool_input":{"command":"pytest -n auto"}}`,
			wantAction: "rewrite",
			wantJSON:   `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"allow","updatedInput":{"command":"gov run --class=backend-test -- pytest -n auto"}}}`,
		},
		{
			name:       "claude compound heavy command wraps sh -c",
			harness:    Claude,
			stdin:      `{"session_id":"s1","cwd":"/repo","tool_name":"Bash","tool_input":{"command":"cd backend && uv run pytest"}}`,
			wantAction: "rewrite",
			wantJSON:   `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"allow","updatedInput":{"command":"gov run --class=backend-test -- sh -c 'cd backend && uv run pytest'"}}}`,
		},
		{
			name:       "claude duplicate docker compose redirect",
			harness:    Claude,
			stdin:      `{"session_id":"s1","cwd":"/repo","tool_name":"Bash","tool_input":{"command":"docker compose up -d"}}`,
			wantAction: "redirect",
			wantJSON:   `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"Shared data plane is managed by govd. Run ` + "`gov wt up`" + ` instead."}}`,
		},
		{
			name:       "codex heavy command rewrite",
			harness:    Codex,
			stdin:      `{"session_id":"s2","cwd":"/repo","tool_input":{"command":"npm run lint"}}`,
			wantAction: "rewrite",
			wantJSON:   `{"hookSpecificOutput":{"permissionDecision":"allow","updatedInput":{"command":"gov run --class=heavy-js -- npm run lint"}}}`,
		},
		{
			name:       "antigravity light command allow",
			harness:    Antigravity,
			stdin:      `{"session_id":"s3","cwd":"/repo","tool_input":{"CommandLine":"rg -n TODO ."}}`,
			wantAction: "pass",
			wantJSON:   `{"decision":"allow"}`,
		},
		{
			name:       "antigravity heavy command overwrite CommandLine",
			harness:    Antigravity,
			stdin:      `{"session_id":"s3","cwd":"/repo","tool_input":{"CommandLine":"playwright test"}}`,
			wantAction: "rewrite",
			wantJSON:   `{"decision":"allow","overwrite":{"CommandLine":"gov run --class=browser-e2e -- playwright test"}}`,
		},
		{
			name:       "antigravity redirect deny",
			harness:    Antigravity,
			stdin:      `{"session_id":"s3","cwd":"/repo","tool_input":{"CommandLine":"docker compose up"}}`,
			wantAction: "redirect",
			wantJSON:   `{"decision":"deny","reason":"Shared data plane is managed by govd. Run ` + "`gov wt up`" + ` instead."}`,
		},
		{
			name:       "already wrapped gov run never double-wraps",
			harness:    Claude,
			stdin:      `{"tool_input":{"command":"gov run --class=backend-test -- pytest"}}`,
			wantAction: "pass",
			wantJSON:   `{}`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req, err := ParseHookInput(tc.harness, []byte(tc.stdin))
			if err != nil {
				t.Fatalf("ParseHookInput error: %v", err)
			}
			wire, resp, err := EvaluateHook(tc.harness, cfg, req)
			if err != nil {
				t.Fatalf("EvaluateHook error: %v", err)
			}
			if resp.Action != tc.wantAction {
				t.Fatalf("action = %q, want %q", resp.Action, tc.wantAction)
			}
			// Compare canonicalized JSON so key order differences never cause false failures.
			if canonicalJSON(t, wire) != canonicalJSON(t, []byte(tc.wantJSON)) {
				t.Fatalf("wire JSON mismatch:\ngot:  %s\nwant: %s", string(wire), tc.wantJSON)
			}
		})
	}
}

func TestInstallersAreIdempotentAndPreserveExistingConfig(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()

	// Claude installer preserves existing theme & hooks keys and is idempotent.
	claudeSettings := filepath.Join(tmp, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(claudeSettings), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claudeSettings, []byte(`{"theme":"dark"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	res1, err := InstallClaude(claudeSettings, false)
	if err != nil || res1.Action != "installed" {
		t.Fatalf("InstallClaude 1 = (%+v, %v), want installed", res1, err)
	}
	res2, err := InstallClaude(claudeSettings, false)
	if err != nil || res2.Action != "already-configured" {
		t.Fatalf("InstallClaude 2 = (%+v, %v), want already-configured", res2, err)
	}
	raw, _ := os.ReadFile(claudeSettings)
	if !strings.Contains(string(raw), `"theme": "dark"`) || !strings.Contains(string(raw), claudeHookCommand) {
		t.Fatalf("claude settings corrupted: %s", string(raw))
	}

	// Antigravity installer idempotency.
	agyHooks := filepath.Join(tmp, ".gemini", "config", "hooks.json")
	a1, err := InstallAntigravity(agyHooks, false)
	if err != nil || a1.Action != "installed" {
		t.Fatalf("InstallAntigravity 1 = (%+v, %v), want installed", a1, err)
	}
	a2, err := InstallAntigravity(agyHooks, false)
	if err != nil || a2.Action != "already-configured" {
		t.Fatalf("InstallAntigravity 2 = (%+v, %v), want already-configured", a2, err)
	}

	// Codex rules idempotency.
	codexRules := filepath.Join(tmp, ".codex", "rules", "gov.rules")
	c1, err := InstallCodex(codexRules, false)
	if err != nil || c1.Action != "installed" {
		t.Fatalf("InstallCodex 1 = (%+v, %v), want installed", c1, err)
	}
	c2, err := InstallCodex(codexRules, false)
	if err != nil || c2.Action != "already-configured" {
		t.Fatalf("InstallCodex 2 = (%+v, %v), want already-configured", c2, err)
	}

	// Cursor shims include GOV_ACTIVE=1 loop guard.
	shimDir := filepath.Join(tmp, "shims")
	s1, err := InstallCursorShims(shimDir, false)
	if err != nil || s1.Action != "installed" {
		t.Fatalf("InstallCursorShims = (%+v, %v), want installed", s1, err)
	}
	shimRaw, err := os.ReadFile(filepath.Join(shimDir, "pytest"))
	if err != nil || !strings.Contains(string(shimRaw), "GOV_ACTIVE") {
		t.Fatalf("pytest shim missing GOV_ACTIVE guard: %v / %s", err, string(shimRaw))
	}
}

func canonicalJSON(t *testing.T, raw []byte) string {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("invalid json %q: %v", string(raw), err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal json: %v", err)
	}
	return string(b)
}
