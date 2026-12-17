//go:build darwin

package osadapter

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type cmdRunner func(ctx context.Context, name string, args ...string) (string, error)

func execRunner(ctx context.Context, name string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		return "", fmt.Errorf("running %s %s: %w", name, strings.Join(args, " "), err)
	}
	return string(out), nil
}

// DarwinAdapter implements Contract 2 (OSAdapter) for macOS.
type DarwinAdapter struct {
	run cmdRunner
	now func() time.Time
}

func newPlatformAdapter() OSAdapter {
	return &DarwinAdapter{
		run: execRunner,
		now: time.Now,
	}
}

// MemoryState collects live macOS RAM, swap, and kernel pressure without mutating host state.
func (a *DarwinAdapter) MemoryState(ctx context.Context) (MemorySnapshot, error) {
	run := a.run
	if run == nil {
		run = execRunner
	}
	now := a.now
	if now == nil {
		now = time.Now
	}

	memsizeOut, err := run(ctx, "sysctl", "-n", "hw.memsize")
	if err != nil {
		return MemorySnapshot{}, fmt.Errorf("reading hw.memsize: %w", err)
	}
	totalBytes, err := strconv.ParseUint(strings.TrimSpace(memsizeOut), 10, 64)
	if err != nil {
		return MemorySnapshot{}, fmt.Errorf("parsing hw.memsize %q: %w", strings.TrimSpace(memsizeOut), err)
	}

	vmOut, err := run(ctx, "vm_stat")
	if err != nil {
		return MemorySnapshot{}, fmt.Errorf("reading vm_stat: %w", err)
	}
	vm, err := parseDarwinVMStat(vmOut)
	if err != nil {
		return MemorySnapshot{}, err
	}

	var swapTotal, swapUsed uint64
	if swapOut, swapErr := run(ctx, "sysctl", "-n", "vm.swapusage"); swapErr == nil {
		if st, su, parseErr := parseDarwinSwapUsage(swapOut); parseErr == nil {
			swapTotal, swapUsed = st, su
		}
	}

	var pressure MemoryPressure
	if levelOut, levelErr := run(ctx, "sysctl", "-n", "kern.memorystatus_vm_pressure_level"); levelErr == nil {
		if p, parseErr := parseDarwinPressureLevel(levelOut); parseErr == nil {
			pressure = p
		}
	}
	if pressure == "" {
		if mpOut, mpErr := run(ctx, "memory_pressure", "-Q"); mpErr == nil {
			if p, parseErr := parseDarwinMemoryPressureOutput(mpOut); parseErr == nil {
				pressure = p
			}
		}
	}

	return buildDarwinSnapshot(totalBytes, vm, swapTotal, swapUsed, pressure, now()), nil
}

// ApplyThrottle adjusts priority or pause state for a process group on macOS.
// Uses nice 10 ("background") and SIGSTOP/SIGCONT ("pause"/"resume") — NEVER taskpolicy -b!
func (a *DarwinAdapter) ApplyThrottle(pgid int, tier ThrottleTier) error {
	if pgid <= 0 {
		return fmt.Errorf("invalid pgid %d", pgid)
	}
	switch tier {
	case TierNormal:
		return ignoreESRCH(syscall.Setpriority(syscall.PRIO_PGRP, pgid, 0))
	case TierBackground:
		return ignoreESRCH(syscall.Setpriority(syscall.PRIO_PGRP, pgid, 10))
	case TierPause:
		return ignoreESRCH(syscall.Kill(-pgid, syscall.SIGSTOP))
	case TierResume:
		return ignoreESRCH(syscall.Kill(-pgid, syscall.SIGCONT))
	default:
		return fmt.Errorf("unknown throttle tier %q", tier)
	}
}

func ignoreESRCH(err error) error {
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

// CowClone performs a copy-on-write APFS clone (`cp -Rc`), falling back to `cp -Rp`
// if the filesystem does not support clonefile.
func (a *DarwinAdapter) CowClone(src, dst string) error {
	if src == "" || dst == "" {
		return errors.New("cowclone: src and dst are required")
	}
	cmd := exec.CommandContext(context.Background(), "cp", "-Rc", src, dst)
	if out, err := cmd.CombinedOutput(); err != nil {
		// Fallback for non-APFS volumes (e.g. tmpfs or external HFS+ mounts).
		fb := exec.CommandContext(context.Background(), "cp", "-Rp", src, dst)
		if fbOut, fbErr := fb.CombinedOutput(); fbErr != nil {
			return fmt.Errorf("cp -Rc failed (%s); fallback cp -Rp failed (%s): %w",
				strings.TrimSpace(string(out)), strings.TrimSpace(string(fbOut)), fbErr)
		}
	}
	return nil
}
