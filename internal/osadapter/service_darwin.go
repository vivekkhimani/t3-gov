//go:build darwin

package osadapter

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

const darwinServiceLabel = "dev.t3gov.govd"

// DarwinLaunchAgentPath returns ~/Library/LaunchAgents/dev.t3gov.govd.plist.
func DarwinLaunchAgentPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolving home dir: %w", err)
	}
	return filepath.Join(home, "Library", "LaunchAgents", darwinServiceLabel+".plist"), nil
}

// InstallService writes a launchd LaunchAgent plist for govd on macOS.
func (a *DarwinAdapter) InstallService(spec ServiceSpec) error {
	plistPath, err := DarwinLaunchAgentPath()
	if err != nil {
		return err
	}
	if spec.BinaryPath == "" {
		return errors.New("install service: BinaryPath is required")
	}

	if err := os.MkdirAll(filepath.Dir(plistPath), 0o750); err != nil {
		return fmt.Errorf("creating LaunchAgents dir: %w", err)
	}
	if spec.LogPath != "" {
		if err := os.MkdirAll(filepath.Dir(spec.LogPath), 0o750); err != nil {
			return fmt.Errorf("creating log dir: %w", err)
		}
	}

	content := renderLaunchdPlist(spec)
	if err := os.WriteFile(plistPath, []byte(content), 0o600); err != nil {
		return fmt.Errorf("writing %s: %w", plistPath, err)
	}
	return nil
}

func renderLaunchdPlist(spec ServiceSpec) string {
	label := spec.Name
	if label == "" {
		label = darwinServiceLabel
	}
	progArgs := append([]string{spec.BinaryPath}, spec.Args...)

	var buf bytes.Buffer
	buf.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	buf.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	buf.WriteString(`<plist version="1.0">` + "\n<dict>\n")
	writePlistKV(&buf, "Label", label)
	buf.WriteString("  <key>ProgramArguments</key>\n  <array>\n")
	for _, a := range progArgs {
		buf.WriteString("    <string>" + xmlEscape(a) + "</string>\n")
	}
	buf.WriteString("  </array>\n")
	buf.WriteString("  <key>RunAtLoad</key>\n  <true/>\n")
	buf.WriteString("  <key>KeepAlive</key>\n  <true/>\n")
	if spec.WorkingDir != "" {
		writePlistKV(&buf, "WorkingDirectory", spec.WorkingDir)
	}
	if spec.LogPath != "" {
		writePlistKV(&buf, "StandardOutPath", spec.LogPath)
		writePlistKV(&buf, "StandardErrorPath", spec.LogPath)
	}
	if len(spec.Env) > 0 {
		buf.WriteString("  <key>EnvironmentVariables</key>\n  <dict>\n")
		keys := make([]string, 0, len(spec.Env))
		for k := range spec.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			buf.WriteString("    <key>" + xmlEscape(k) + "</key>\n")
			buf.WriteString("    <string>" + xmlEscape(spec.Env[k]) + "</string>\n")
		}
		buf.WriteString("  </dict>\n")
	}
	buf.WriteString("</dict>\n</plist>\n")
	return buf.String()
}

func writePlistKV(buf *bytes.Buffer, key, val string) {
	buf.WriteString("  <key>" + xmlEscape(key) + "</key>\n")
	buf.WriteString("  <string>" + xmlEscape(val) + "</string>\n")
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}
