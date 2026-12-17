// Package harness implements Contract 1 (HarnessAdapter): <10ms PreToolUse JSON
// adapters and idempotent hook/rule/shim installers for Claude Code, Codex CLI,
// Antigravity, T3 Code, and Cursor.
package harness

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/vivekkhimani/t3-gov/internal/config"
)

// HarnessName identifies a supported coding harness.
type HarnessName string

const (
	Claude      HarnessName = "claude"
	Codex       HarnessName = "codex"
	Antigravity HarnessName = "antigravity"
	Cursor      HarnessName = "cursor"
	T3          HarnessName = "t3"
)

// HookRequest is Contract 1's normalized stdin hook payload.
type HookRequest struct {
	Harness   string `json:"harness"`
	SessionID string `json:"session_id"`
	CWD       string `json:"cwd"`
	Command   string `json:"command"`
}

// HookResponse is Contract 1's normalized classification outcome.
type HookResponse struct {
	Action         string `json:"action"` // "pass" | "rewrite" | "redirect"
	Class          string `json:"class,omitempty"`
	RewrittenCmd   string `json:"rewritten_cmd,omitempty"`
	RedirectReason string `json:"redirect_reason,omitempty"`
}

// InstallResult describes what a harness installer wrote (or would write in dry-run).
type InstallResult struct {
	Harness HarnessName `json:"harness"`
	Path    string      `json:"path"`
	Action  string      `json:"action"` // "installed" | "already-configured" | "dry-run" | "snippet"
	Detail  string      `json:"detail,omitempty"`
}

// ParseHookInput extracts normalized HookRequest fields from raw harness stdin JSON.
func ParseHookInput(name HarnessName, raw []byte) (HookRequest, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return HookRequest{Harness: string(name)}, nil
	}

	var envelope struct {
		SessionID   string          `json:"session_id"`
		CWD         string          `json:"cwd"`
		Command     string          `json:"command"`
		CommandLine string          `json:"CommandLine"`
		ToolName    string          `json:"tool_name"`
		ToolInput   json.RawMessage `json:"tool_input"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return HookRequest{}, fmt.Errorf("decoding %s hook stdin: %w", name, err)
	}

	cmd := envelope.Command
	if cmd == "" {
		cmd = envelope.CommandLine
	}
	if cmd == "" && len(envelope.ToolInput) > 0 {
		var ti struct {
			Command     string `json:"command"`
			CommandLine string `json:"CommandLine"`
			Cmd         string `json:"cmd"`
		}
		if err := json.Unmarshal(envelope.ToolInput, &ti); err == nil {
			switch {
			case ti.Command != "":
				cmd = ti.Command
			case ti.CommandLine != "":
				cmd = ti.CommandLine
			case ti.Cmd != "":
				cmd = ti.Cmd
			}
		}
	}

	return HookRequest{
		Harness:   string(name),
		SessionID: envelope.SessionID,
		CWD:       envelope.CWD,
		Command:   cmd,
	}, nil
}

// EvaluateHook runs the <10ms classifier and returns the harness-exact JSON bytes.
func EvaluateHook(name HarnessName, cfg config.Config, req HookRequest) ([]byte, HookResponse, error) {
	c := config.ClassifyCommand(cfg, req.Command)
	resp := HookResponse{
		Action:         string(c.Action),
		Class:          c.Class,
		RewrittenCmd:   c.RewrittenCmd,
		RedirectReason: c.RedirectReason,
	}

	var wire []byte
	var err error
	switch name {
	case Claude:
		wire, err = formatClaudeHookOutput(resp)
	case Codex:
		wire, err = formatCodexHookOutput(resp)
	case Antigravity:
		wire, err = formatAntigravityHookOutput(resp)
	case Cursor, T3:
		wire, err = marshalCleanJSON(resp)
	default:
		return nil, HookResponse{}, fmt.Errorf("unsupported harness %q (want claude|codex|antigravity|cursor)", name)
	}
	if err != nil {
		return nil, HookResponse{}, err
	}
	return wire, resp, nil
}

// marshalCleanJSON marshals v without escaping &, <, > as \u0026/\u003c/\u003e
// so rewritten shell commands like `cd backend && pytest` stay clean and readable.
func marshalCleanJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}
