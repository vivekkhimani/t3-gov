//go:build linux

package osadapter

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// LinuxSystemdUnitPath returns ~/.config/systemd/user/govd.service.
func LinuxSystemdUnitPath() (string, error) {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "systemd", "user", "govd.service"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolving home dir: %w", err)
	}
	return filepath.Join(home, ".config", "systemd", "user", "govd.service"), nil
}

// InstallService writes a systemd --user service unit for govd on Linux.
func (a *LinuxAdapter) InstallService(spec ServiceSpec) error {
	unitPath, err := LinuxSystemdUnitPath()
	if err != nil {
		return err
	}
	if spec.BinaryPath == "" {
		return errors.New("install service: BinaryPath is required")
	}
	if err := os.MkdirAll(filepath.Dir(unitPath), 0o750); err != nil {
		return fmt.Errorf("creating systemd user dir: %w", err)
	}

	content := renderSystemdUnit(spec)
	if err := os.WriteFile(unitPath, []byte(content), 0o600); err != nil {
		return fmt.Errorf("writing %s: %w", unitPath, err)
	}
	return nil
}

func renderSystemdUnit(spec ServiceSpec) string {
	desc := spec.Description
	if desc == "" {
		desc = "t3-gov local resource governor daemon (govd)"
	}
	execStart := strings.Join(append([]string{spec.BinaryPath}, spec.Args...), " ")

	var buf bytes.Buffer
	buf.WriteString("[Unit]\n")
	buf.WriteString("Description=" + desc + "\n")
	buf.WriteString("After=default.target\n\n")
	buf.WriteString("[Service]\n")
	buf.WriteString("Type=simple\n")
	buf.WriteString("ExecStart=" + execStart + "\n")
	buf.WriteString("Restart=on-failure\n")
	buf.WriteString("RestartSec=2s\n")
	if spec.WorkingDir != "" {
		buf.WriteString("WorkingDirectory=" + spec.WorkingDir + "\n")
	}
	if len(spec.Env) > 0 {
		keys := make([]string, 0, len(spec.Env))
		for k := range spec.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			buf.WriteString(fmt.Sprintf("Environment=%q\n", k+"="+spec.Env[k]))
		}
	}
	buf.WriteString("\n[Install]\n")
	buf.WriteString("WantedBy=default.target\n")
	return buf.String()
}
