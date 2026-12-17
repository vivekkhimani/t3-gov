package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/vivekkhimani/t3-gov/internal/harness"
)

func runInstall(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	fs.SetOutput(stderr)
	targetFlag := fs.String("harness", "all", "harness to configure: claude|codex|antigravity|cursor|t3|all")
	repoLocal := fs.Bool("repo", false, "write Codex rules to ./.codex/rules/gov.rules instead of ~/.codex/rules/gov.rules")
	dryRun := fs.Bool("dry-run", false, "preview changes without writing files")
	asJSON := fs.Bool("json", false, "output install results as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	home, err := os.UserHomeDir()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gov install: resolving home dir: %v\n", err)
		return 1
	}
	cwd, _ := os.Getwd()

	targets := resolveInstallTargets(*targetFlag)
	if len(targets) == 0 {
		_, _ = fmt.Fprintf(stderr, "gov install: unknown harness %q (want claude|codex|antigravity|cursor|t3|all)\n", *targetFlag)
		return 2
	}

	var results []harness.InstallResult
	for _, t := range targets {
		var (
			res    harness.InstallResult
			insErr error
		)
		switch t {
		case harness.Claude:
			res, insErr = harness.InstallClaude(filepath.Join(home, ".claude", "settings.json"), *dryRun)
		case harness.Codex:
			rulesPath := filepath.Join(home, ".codex", "rules", "gov.rules")
			if *repoLocal {
				rulesPath = filepath.Join(cwd, ".codex", "rules", "gov.rules")
			}
			res, insErr = harness.InstallCodex(rulesPath, *dryRun)
		case harness.Antigravity:
			res, insErr = harness.InstallAntigravity(filepath.Join(home, ".gemini", "config", "hooks.json"), *dryRun)
		case harness.Cursor:
			res, insErr = harness.InstallCursorShims(filepath.Join(home, ".local", "share", "gov", "shims"), *dryRun)
		case harness.T3:
			res = harness.InstallResult{
				Harness: harness.T3,
				Path:    filepath.Join(cwd, "t3.json"),
				Action:  "snippet",
				Detail:  "T3 Code inherits provider hooks automatically; add worktree hooks to repo t3.json:\n" + harness.T3WorktreeSnippet(),
			}
		}
		if insErr != nil {
			_, _ = fmt.Fprintf(stderr, "gov install (%s): %v\n", t, insErr)
			return 1
		}
		results = append(results, res)
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(results)
		return 0
	}

	for _, r := range results {
		_, _ = fmt.Fprintf(stdout, "[%s] %-18s %s\n", r.Harness, r.Action, r.Path)
		if r.Detail != "" {
			_, _ = fmt.Fprintf(stdout, "        %s\n", r.Detail)
		}
	}
	return 0
}

func resolveInstallTargets(spec string) []harness.HarnessName {
	switch strings.ToLower(strings.TrimSpace(spec)) {
	case "all":
		return []harness.HarnessName{harness.Claude, harness.Codex, harness.Antigravity, harness.Cursor, harness.T3}
	case "claude":
		return []harness.HarnessName{harness.Claude}
	case "codex":
		return []harness.HarnessName{harness.Codex}
	case "antigravity":
		return []harness.HarnessName{harness.Antigravity}
	case "cursor":
		return []harness.HarnessName{harness.Cursor}
	case "t3":
		return []harness.HarnessName{harness.T3}
	default:
		return nil
	}
}
