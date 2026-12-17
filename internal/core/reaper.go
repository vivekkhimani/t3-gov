package core

import (
	"errors"
	"syscall"
	"time"
)

// DefaultReapGrace is the grace period between SIGTERM and SIGKILL when reaping -pgid.
const DefaultReapGrace = 3 * time.Second

// ReapPGID terminates an entire Unix process group (-pgid):
// sends SIGTERM, waits up to grace for all members to exit, then sends SIGKILL.
func ReapPGID(pgid int, grace time.Duration) error {
	if pgid <= 0 {
		return nil
	}
	if grace <= 0 {
		grace = DefaultReapGrace
	}

	if err := syscall.Kill(-pgid, syscall.SIGTERM); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return err
	}

	deadline := time.Now().Add(grace)
	for time.Now().Before(deadline) {
		if !ProcessGroupAlive(pgid) {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}

	if err := syscall.Kill(-pgid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

// ProcessGroupAlive reports whether at least one process in pgid still exists.
func ProcessGroupAlive(pgid int) bool {
	if pgid <= 0 {
		return false
	}
	err := syscall.Kill(-pgid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
