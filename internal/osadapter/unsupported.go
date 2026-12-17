//go:build !darwin && !linux

package osadapter

import "context"

type unsupportedAdapter struct{}

func newPlatformAdapter() OSAdapter {
	return unsupportedAdapter{}
}

func (unsupportedAdapter) MemoryState(context.Context) (MemorySnapshot, error) {
	return MemorySnapshot{}, ErrUnsupportedOS
}

func (unsupportedAdapter) ApplyThrottle(int, ThrottleTier) error { return ErrUnsupportedOS }
func (unsupportedAdapter) CowClone(string, string) error         { return ErrUnsupportedOS }
func (unsupportedAdapter) InstallService(ServiceSpec) error      { return ErrUnsupportedOS }
