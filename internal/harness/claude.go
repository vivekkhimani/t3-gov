package harness

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const claudeHookCommand = "gov hook pre-tool --harness claude"

func formatClaudeHookOutput(resp HookResponse) ([]byte, error) {
	switch resp.Action {
	case "rewrite":
		payload := map[string]any{
			"hookSpecificOutput": map[string]any{
				"hookEventName":      "PreToolUse",
				"permissionDecision": "allow",
				"updatedInput": map[string]string{
					"command": resp.RewrittenCmd,
				},
			},
		}
		return marshalCleanJSON(payload)
	case "redirect":
		payload := map[string]any{
			"hookSpecificOutput": map[string]any{
				"hookEventName":            "PreToolUse",
				"permissionDecision":       "deny",
				"permissionDecisionReason": resp.RedirectReason,
			},
		}
		return marshalCleanJSON(payload)
	default:
		return []byte("{}"), nil
	}
}

// InstallClaude wires the idempotent PreToolUse Bash hook into settingsPath
// (default ~/.claude/settings.json) while preserving all existing keys.
func InstallClaude(settingsPath string, dryRun bool) (InstallResult, error) {
	res := InstallResult{Harness: Claude, Path: settingsPath}

	doc := make(map[string]any)
	//nolint:gosec // user-requested Claude settings file path
	if raw, err := os.ReadFile(settingsPath); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		if unmarshalErr := json.Unmarshal(raw, &doc); unmarshalErr != nil {
			return res, fmt.Errorf("parsing %s: %w", settingsPath, unmarshalErr)
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return res, fmt.Errorf("reading %s: %w", settingsPath, err)
	}

	hooksMap, ok := doc["hooks"].(map[string]any)
	if !ok || hooksMap == nil {
		hooksMap = make(map[string]any)
	}
	preList, _ := hooksMap["PreToolUse"].([]any)

	// Check if already installed (idempotent).
	if rawHooks, err := json.Marshal(preList); err == nil && strings.Contains(string(rawHooks), claudeHookCommand) {
		res.Action = "already-configured"
		res.Detail = "PreToolUse Bash hook already present"
		return res, nil
	}

	entry := map[string]any{
		"matcher": "Bash",
		"hooks": []any{
			map[string]any{
				"type":    "command",
				"command": claudeHookCommand,
				"timeout": 5,
			},
		},
	}
	preList = append(preList, entry)
	hooksMap["PreToolUse"] = preList
	doc["hooks"] = hooksMap

	if dryRun {
		res.Action = "dry-run"
		res.Detail = "would add PreToolUse Bash hook: " + claudeHookCommand
		return res, nil
	}

	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o750); err != nil {
		return res, fmt.Errorf("creating dir for %s: %w", settingsPath, err)
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return res, fmt.Errorf("encoding %s: %w", settingsPath, err)
	}
	out = append(out, '\n')
	if err := os.WriteFile(settingsPath, out, 0o600); err != nil {
		return res, fmt.Errorf("writing %s: %w", settingsPath, err)
	}

	res.Action = "installed"
	res.Detail = "added PreToolUse Bash hook (" + claudeHookCommand + ")"
	return res, nil
}
