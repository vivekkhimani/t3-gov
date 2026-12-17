package harness

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const antigravityHookCommand = "gov hook pre-tool --harness antigravity"

func formatAntigravityHookOutput(resp HookResponse) ([]byte, error) {
	switch resp.Action {
	case "rewrite":
		payload := map[string]any{
			"decision": "allow",
			"overwrite": map[string]string{
				"CommandLine": resp.RewrittenCmd,
			},
		}
		return marshalCleanJSON(payload)
	case "redirect":
		payload := map[string]any{
			"decision": "deny",
			"reason":   resp.RedirectReason,
		}
		return marshalCleanJSON(payload)
	default:
		return marshalCleanJSON(map[string]string{"decision": "allow"})
	}
}

// InstallAntigravity wires the idempotent PreToolUse run_command hook into hooksPath
// (default ~/.gemini/config/hooks.json).
func InstallAntigravity(hooksPath string, dryRun bool) (InstallResult, error) {
	res := InstallResult{Harness: Antigravity, Path: hooksPath}

	doc := make(map[string]any)
	//nolint:gosec // user-requested Antigravity hooks.json path
	if raw, err := os.ReadFile(hooksPath); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		if unmarshalErr := json.Unmarshal(raw, &doc); unmarshalErr != nil {
			return res, fmt.Errorf("parsing %s: %w", hooksPath, unmarshalErr)
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return res, fmt.Errorf("reading %s: %w", hooksPath, err)
	}

	hooksMap, ok := doc["hooks"].(map[string]any)
	if !ok || hooksMap == nil {
		hooksMap = make(map[string]any)
	}
	preList, _ := hooksMap["PreToolUse"].([]any)

	if rawHooks, err := json.Marshal(preList); err == nil && strings.Contains(string(rawHooks), antigravityHookCommand) {
		res.Action = "already-configured"
		res.Detail = "Antigravity PreToolUse run_command hook already present"
		return res, nil
	}

	entry := map[string]any{
		"matcher": "run_command",
		"hooks": []any{
			map[string]any{
				"type":    "command",
				"command": antigravityHookCommand,
				"timeout": 5,
			},
		},
	}
	preList = append(preList, entry)
	hooksMap["PreToolUse"] = preList
	doc["hooks"] = hooksMap

	if dryRun {
		res.Action = "dry-run"
		res.Detail = "would add Antigravity PreToolUse run_command hook"
		return res, nil
	}

	if err := os.MkdirAll(filepath.Dir(hooksPath), 0o750); err != nil {
		return res, fmt.Errorf("creating dir for %s: %w", hooksPath, err)
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return res, fmt.Errorf("encoding %s: %w", hooksPath, err)
	}
	out = append(out, '\n')
	if err := os.WriteFile(hooksPath, out, 0o600); err != nil {
		return res, fmt.Errorf("writing %s: %w", hooksPath, err)
	}

	res.Action = "installed"
	res.Detail = "added Antigravity PreToolUse run_command hook"
	return res, nil
}
