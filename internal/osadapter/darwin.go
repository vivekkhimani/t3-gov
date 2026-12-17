//go:build darwin

package osadapter

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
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

// ApplyThrottle is stubbed in Slice 0 (Release 1 is strictly read-only).
// Slice 5 implements nice 10 + SIGSTOP/SIGCONT (never taskpolicy -b).
func (a *DarwinAdapter) ApplyThrottle(_ int, _ ThrottleTier) error {
	return ErrNotImplemented
}

// CowClone is stubbed in Slice 0 (implemented via APFS clonefile / cp -Rc in Slice 8).
func (a *DarwinAdapter) CowClone(_, _ string) error {
	return ErrNotImplemented
}

// InstallService is stubbed in Slice 0 (implemented via launchd LaunchAgent in Slice 3).
func (a *DarwinAdapter) InstallService(_ ServiceSpec) error {
	return ErrNotImplemented
}
