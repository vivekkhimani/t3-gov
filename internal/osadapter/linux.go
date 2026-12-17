//go:build linux

package osadapter

import (
	"context"
	"fmt"
	"os"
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

	memRaw, err := os.ReadFile(memPath)
	if err != nil {
		return MemorySnapshot{}, fmt.Errorf("reading %s: %w", memPath, err)
	}
	info, err := parseLinuxMeminfo(string(memRaw))
	if err != nil {
		return MemorySnapshot{}, err
	}

	var psi linuxPSI
	if psiRaw, psiErr := os.ReadFile(psiPath); psiErr == nil {
		if parsed, parseErr := parseLinuxPSI(string(psiRaw)); parseErr == nil {
			psi = parsed
		}
	}

	return buildLinuxSnapshot(info, psi, now()), nil
}

// ApplyThrottle is stubbed in Slice 0 (implemented via cgroups v2 in Slice 5).
func (a *LinuxAdapter) ApplyThrottle(_ int, _ ThrottleTier) error {
	return ErrNotImplemented
}

// CowClone is stubbed in Slice 0 (implemented via XFS/Btrfs reflink in Slice 8).
func (a *LinuxAdapter) CowClone(_, _ string) error {
	return ErrNotImplemented
}

// InstallService is stubbed in Slice 0 (implemented via systemd --user in Slice 3).
func (a *LinuxAdapter) InstallService(_ ServiceSpec) error {
	return ErrNotImplemented
}
