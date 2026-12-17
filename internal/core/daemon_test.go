package core

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vivekkhimani/t3-gov/internal/config"
	"github.com/vivekkhimani/t3-gov/internal/osadapter"
)

type fakeMemAdapter struct {
	snap osadapter.MemorySnapshot
}

func (f fakeMemAdapter) MemoryState(context.Context) (osadapter.MemorySnapshot, error) {
	return f.snap, nil
}
func (fakeMemAdapter) ApplyThrottle(int, osadapter.ThrottleTier) error {
	return osadapter.ErrNotImplemented
}
func (fakeMemAdapter) CowClone(string, string) error              { return osadapter.ErrNotImplemented }
func (fakeMemAdapter) InstallService(osadapter.ServiceSpec) error { return osadapter.ErrNotImplemented }

func shortTempDir(t *testing.T) string {
	t.Helper()
	// macOS sockaddr_un.sun_path is limited to 104 bytes, which long t.TempDir() names exceed.
	//nolint:usetesting // t.TempDir() path exceeds 104-byte Darwin Unix socket limit
	dir, err := os.MkdirTemp("/tmp", "t3g-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestDaemonSnapshotAndFastLatency(t *testing.T) {
	t.Parallel()

	dir := shortTempDir(t)
	sock := filepath.Join(dir, "govd.sock")
	pid := filepath.Join(dir, "govd.pid")

	d, err := NewDaemon(DaemonOptions{
		SocketPath:   sock,
		PIDPath:      pid,
		ConfigLoader: config.NewLoader("", ""),
		OSAdapter: fakeMemAdapter{
			snap: osadapter.MemorySnapshot{
				TotalBytes:     16 * 1024 * 1024 * 1024,
				AvailableBytes: 8 * 1024 * 1024 * 1024,
				UsedBytes:      8 * 1024 * 1024 * 1024,
				Pressure:       osadapter.PressureNormal,
			},
		},
		MemPollEvery: 500 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewDaemon failed: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if startErr := d.Start(ctx); startErr != nil {
		t.Fatalf("Start failed: %v", startErr)
	}
	t.Cleanup(func() {
		cancel()
		_ = d.Shutdown()
	})

	// Verify socket permissions are 0600.
	fi, err := os.Stat(sock)
	if err != nil {
		t.Fatalf("stat socket: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Errorf("socket perms = %#o, want 0600", perm)
	}

	snap, rtt, err := QuerySnapshot(ctx, sock)
	if err != nil {
		t.Fatalf("QuerySnapshot failed: %v", err)
	}
	if snap.PID != os.Getpid() || snap.Memory.Pressure != osadapter.PressureNormal {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	if rtt > 50*time.Millisecond {
		t.Errorf("snapshot RTT = %v, expected sub-50ms (target <5ms)", rtt)
	}
}

func TestStaleSocketRecovery(t *testing.T) {
	t.Parallel()

	dir := shortTempDir(t)
	sock := filepath.Join(dir, "govd.sock")
	pid := filepath.Join(dir, "govd.pid")

	// Simulate an unclean SIGKILL by binding a Unix socket, unlinking nothing,
	// and closing the listener file without removing the path (or writing a stale socket node).
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "unix", sock)
	if err != nil {
		t.Fatalf("pre-listen failed: %v", err)
	}
	// Set unlink-on-close off on *net.UnixListener so closing leaves a real stale socket file!
	if uln, ok := ln.(*net.UnixListener); ok {
		uln.SetUnlinkOnClose(false)
	}
	_ = ln.Close()

	if _, statErr := os.Lstat(sock); statErr != nil {
		t.Fatalf("expected stale socket to exist before recovery: %v", statErr)
	}

	d, err := NewDaemon(DaemonOptions{
		SocketPath:   sock,
		PIDPath:      pid,
		ConfigLoader: config.NewLoader("", ""),
		OSAdapter:    fakeMemAdapter{},
	})
	if err != nil {
		t.Fatalf("NewDaemon failed: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if startErr := d.Start(ctx); startErr != nil {
		t.Fatalf("Start failed to recover stale socket: %v", startErr)
	}
	t.Cleanup(func() {
		cancel()
		_ = d.Shutdown()
	})

	// A second daemon on the same live socket MUST refuse with ErrDaemonAlreadyRunning.
	d2, err := NewDaemon(DaemonOptions{
		SocketPath:   sock,
		PIDPath:      pid,
		ConfigLoader: config.NewLoader("", ""),
		OSAdapter:    fakeMemAdapter{},
	})
	if err != nil {
		t.Fatalf("NewDaemon d2 failed: %v", err)
	}
	if err := d2.Start(ctx); !errors.Is(err, ErrDaemonAlreadyRunning) {
		t.Fatalf("second Start = %v, want ErrDaemonAlreadyRunning", err)
	}
}

func TestIPCDetectsClientDisconnectEOF(t *testing.T) {
	t.Parallel()

	dir := shortTempDir(t)
	sock := filepath.Join(dir, "eof.sock")
	closedCh := make(chan uint64, 1)

	srv := NewIPCServer(sock, func(_ context.Context, conn *ClientConn, req RPCRequest) {
		_ = conn.Send(RPCResponse{ID: req.ID, Type: "ok"})
	}, func(connID uint64) {
		closedCh <- connID
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := srv.Listen(ctx); err != nil {
		t.Fatalf("Listen failed: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		_ = srv.Close()
	})

	client, err := Dial(ctx, sock)
	if err != nil {
		t.Fatalf("Dial failed: %v", err)
	}
	if _, err := client.Call(RPCRequest{ID: "ping", Method: MethodPing}); err != nil {
		t.Fatalf("Call failed: %v", err)
	}
	_ = client.Close()

	select {
	case id := <-closedCh:
		if id == 0 {
			t.Fatal("expected non-zero closed connection ID")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for server to detect client EOF disconnect")
	}
}
