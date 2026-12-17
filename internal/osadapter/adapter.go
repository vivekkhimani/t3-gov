// Package osadapter isolates macOS (Darwin) and Linux OS primitives behind
// Contract 2 from docs/architecture.md.
package osadapter

import (
	"context"
	"errors"
	"time"
)

// MemoryPressure represents host memory pressure normalized across macOS and Linux.
type MemoryPressure string

const (
	PressureNormal   MemoryPressure = "normal"
	PressureWarn     MemoryPressure = "warn"
	PressureCritical MemoryPressure = "critical"
)

// ThrottleTier represents the scheduling priority tier applied to a process group.
type ThrottleTier string

const (
	TierNormal     ThrottleTier = "normal"
	TierBackground ThrottleTier = "background"
	TierPause      ThrottleTier = "pause"
	TierResume     ThrottleTier = "resume"
)

var (
	// ErrNotImplemented is returned by OSAdapter methods scheduled for later slices
	// (Release 1 is strictly read-only).
	ErrNotImplemented = errors.New("osadapter: not implemented")

	// ErrUnsupportedOS is returned when running on an unsupported operating system.
	ErrUnsupportedOS = errors.New("osadapter: unsupported operating system")
)

// MemorySnapshot captures a point-in-time, read-only view of host memory and pressure.
type MemorySnapshot struct {
	TotalBytes      uint64         `json:"total_bytes"`
	AvailableBytes  uint64         `json:"available_bytes"`
	UsedBytes       uint64         `json:"used_bytes"`
	SwapTotalBytes  uint64         `json:"swap_total_bytes"`
	SwapUsedBytes   uint64         `json:"swap_used_bytes"`
	CompressedBytes uint64         `json:"compressed_bytes,omitempty"`
	Pressure        MemoryPressure `json:"pressure"`
	CapturedAt      time.Time      `json:"captured_at"`
}

const bytesPerGiB = 1024 * 1024 * 1024

// TotalGB returns total physical memory in GiB.
func (s MemorySnapshot) TotalGB() float64 {
	return float64(s.TotalBytes) / bytesPerGiB
}

// AvailableGB returns estimated available physical memory in GiB.
func (s MemorySnapshot) AvailableGB() float64 {
	return float64(s.AvailableBytes) / bytesPerGiB
}

// UsedGB returns estimated used physical memory in GiB.
func (s MemorySnapshot) UsedGB() float64 {
	return float64(s.UsedBytes) / bytesPerGiB
}

// SwapUsedGB returns used swap space in GiB.
func (s MemorySnapshot) SwapUsedGB() float64 {
	return float64(s.SwapUsedBytes) / bytesPerGiB
}

// ServiceSpec describes a user-level background daemon service (launchd / systemd).
type ServiceSpec struct {
	Name        string
	Description string
	BinaryPath  string
	Args        []string
	WorkingDir  string
	LogPath     string
	Env         map[string]string
}

// OSAdapter is Contract 2: all macOS vs. Linux OS differences sit behind these 4 verbs.
type OSAdapter interface {
	// MemoryState reads current host RAM, swap, and normalized memory pressure.
	MemoryState(ctx context.Context) (MemorySnapshot, error)

	// ApplyThrottle adjusts scheduling priority or pause state for a process group.
	// macOS uses nice 10 / SIGSTOP / SIGCONT (NEVER taskpolicy -b).
	// Linux uses cgroups v2 cpu.weight / memory.high / cgroup.freeze.
	ApplyThrottle(pgid int, tier ThrottleTier) error

	// CowClone performs a copy-on-write directory clone (APFS clonefile / XFS reflink).
	CowClone(src, dst string) error

	// InstallService registers the user-level daemon service (launchd / systemd --user).
	InstallService(spec ServiceSpec) error
}

// New returns the OSAdapter implementation for the current host OS.
func New() OSAdapter {
	return newPlatformAdapter()
}

func pressureFromAvailRatio(total, avail uint64) MemoryPressure {
	if total == 0 {
		return PressureNormal
	}
	ratio := float64(avail) / float64(total)
	switch {
	case ratio < 0.08:
		return PressureCritical
	case ratio < 0.18:
		return PressureWarn
	default:
		return PressureNormal
	}
}
