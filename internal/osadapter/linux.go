//go:build linux

package osadapter

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// LinuxAdapter implements Contract 2 (OSAdapter) for Linux.
type LinuxAdapter struct {
	meminfoPath string
	psiPath     string
	now         func() time.Time
}

func newPlatformAdapter() OSAdapter {
	return &LinuxAdapter{
		meminfoPath: "/proc/meminfo",
		psiPath:     "/proc/pressure/memory",
		now:         time.Now,
	}
}

// MemoryState reads /proc/meminfo and optional /proc/pressure/memory (PSI).
func (a *LinuxAdapter) MemoryState(ctx context.Context) (MemorySnapshot, error) {
	if err := ctx.Err(); err != nil {
		return MemorySnapshot{}, err
	}

	memPath := a.meminfoPath
	if memPath == "" {
		memPath = "/proc/meminfo"
	}
	psiPath := a.psiPath
	if psiPath == "" {
		psiPath = "/proc/pressure/memory"
	}
	now := a.now
	if now == nil {
		now = time.Now
	}

	//nolint:gosec // reads /proc/meminfo or test-injected fixture path
	memRaw, err := os.ReadFile(memPath)
	if err != nil {
		return MemorySnapshot{}, fmt.Errorf("reading %s: %w", memPath, err)
	}
	info, err := parseLinuxMeminfo(string(memRaw))
	if err != nil {
		return MemorySnapshot{}, err
	}

	var psi linuxPSI
	//nolint:gosec // reads /proc/pressure/memory or test-injected fixture path
	if psiRaw, psiErr := os.ReadFile(psiPath); psiErr == nil {
		if parsed, parseErr := parseLinuxPSI(string(psiRaw)); parseErr == nil {
			psi = parsed
		}
	}

	return buildLinuxSnapshot(info, psi, now()), nil
}

// ApplyThrottle adjusts priority or freeze state for a process group on Linux.
// Uses cgroups v2 (cpu.weight / cgroup.freeze) when a writable user cgroup path
// is available, falling back cleanly to setpriority / SIGSTOP / SIGCONT.
func (a *LinuxAdapter) ApplyThrottle(pgid int, tier ThrottleTier) error {
	if pgid <= 0 {
		return fmt.Errorf("invalid pgid %d", pgid)
	}

	if cgDir := findWritableCgroupDir(pgid); cgDir != "" {
		switch tier {
		case TierNormal:
			_ = os.WriteFile(filepath.Join(cgDir, "cpu.weight"), []byte("100"), 0o600)
			_ = os.WriteFile(filepath.Join(cgDir, "cgroup.freeze"), []byte("0"), 0o600)
			return nil
		case TierBackground:
			if err := os.WriteFile(filepath.Join(cgDir, "cpu.weight"), []byte("20"), 0o600); err == nil {
				return nil
			}
		case TierPause:
			if err := os.WriteFile(filepath.Join(cgDir, "cgroup.freeze"), []byte("1"), 0o600); err == nil {
				return nil
			}
		case TierResume:
			if err := os.WriteFile(filepath.Join(cgDir, "cgroup.freeze"), []byte("0"), 0o600); err == nil {
				return nil
			}
		}
	}

	switch tier {
	case TierNormal:
		return ignoreESRCHLinux(syscall.Setpriority(syscall.PRIO_PGRP, pgid, 0))
	case TierBackground:
		return ignoreESRCHLinux(syscall.Setpriority(syscall.PRIO_PGRP, pgid, 10))
	case TierPause:
		return ignoreESRCHLinux(syscall.Kill(-pgid, syscall.SIGSTOP))
	case TierResume:
		return ignoreESRCHLinux(syscall.Kill(-pgid, syscall.SIGCONT))
	default:
		return fmt.Errorf("unknown throttle tier %q", tier)
	}
}

func findWritableCgroupDir(pid int) string {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		return ""
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		// cgroups v2 unified hierarchy line: "0::/user.slice/..."
		rel, ok := strings.CutPrefix(strings.TrimSpace(line), "0::")
		if !ok || rel == "" || rel == "/" {
			continue
		}
		dir := filepath.Join("/sys/fs/cgroup", strings.TrimPrefix(rel, "/"))
		if fi, statErr := os.Stat(filepath.Join(dir, "cgroup.freeze")); statErr == nil && !fi.IsDir() {
			// Ensure we only mutate a dedicated gov sub-cgroup, never the whole user session slice!
			if strings.Contains(dir, "t3gov") || strings.Contains(dir, "gov-slot-") {
				return dir
			}
		}
	}
	return ""
}

func ignoreESRCHLinux(err error) error {
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

// unused import guard if strconv only used in future cgroup helpers
var _ = strconv.Itoa

// CowClone performs a copy-on-write XFS/Btrfs reflink clone (`cp -a --reflink=auto`).
func (a *LinuxAdapter) CowClone(src, dst string) error {
	if src == "" || dst == "" {
		return errors.New("cowclone: src and dst are required")
	}
	cmd := exec.CommandContext(context.Background(), "cp", "-a", "--reflink=auto", src, dst)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("cp -a --reflink=auto failed (%s): %w", strings.TrimSpace(string(out)), err)
	}
	return nil
}
