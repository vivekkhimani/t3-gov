package osadapter

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

const sampleDarwinVMStatAppleSilicon = `Mach Virtual Memory Statistics: (page size of 16384 bytes)
Pages free:                                     4167.
Pages active:                                 165877.
Pages inactive:                               150022.
Pages speculative:                             14579.
Pages throttled:                                   0.
Pages wired down:                             176337.
Pages purgeable:                                   2.
"Translation faults":                    47778820551.
File-backed pages:                            134639.
Anonymous pages:                              195839.
Pages stored in compressor:                  2870402.
Pages occupied by compressor:                 485221.
`

const sampleDarwinVMStatIntel = `Mach Virtual Memory Statistics: (page size of 4096 bytes)
Pages free:                                  1000000.
Pages active:                                 500000.
Pages inactive:                               500000.
Pages speculative:                             50000.
Pages wired down:                             400000.
Pages purgeable:                               50000.
Pages occupied by compressor:                 100000.
`

func TestParseDarwinVMStat(t *testing.T) {
	t.Parallel()

	t.Run("apple silicon 16KB pages", func(t *testing.T) {
		t.Parallel()
		got, err := parseDarwinVMStat(sampleDarwinVMStatAppleSilicon)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.pageSize != 16384 {
			t.Fatalf("pageSize = %d, want 16384", got.pageSize)
		}
		if !got.hasAnonymous || got.anonymous != 195839 {
			t.Fatalf("anonymous = (%d, %v), want (195839, true)", got.anonymous, got.hasAnonymous)
		}
		if got.wired != 176337 || got.occupiedByCompressor != 485221 {
			t.Fatalf("wired=%d compressor=%d, want 176337 / 485221", got.wired, got.occupiedByCompressor)
		}
	})

	t.Run("intel 4KB pages without anonymous counter", func(t *testing.T) {
		t.Parallel()
		got, err := parseDarwinVMStat(sampleDarwinVMStatIntel)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.pageSize != 4096 || got.hasAnonymous {
			t.Fatalf("got pageSize=%d hasAnonymous=%v, want 4096 / false", got.pageSize, got.hasAnonymous)
		}
	})

	t.Run("empty output fails", func(t *testing.T) {
		t.Parallel()
		if _, err := parseDarwinVMStat(""); err == nil {
			t.Fatal("expected error for empty output")
		}
	})
}

func TestParseDarwinSwapUsage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		in        string
		wantTotal uint64
		wantUsed  uint64
		wantErr   bool
	}{
		{
			name:      "encrypted swap in MiB",
			in:        "total = 16384.00M  used = 15731.88M  free = 652.12M  (encrypted)",
			wantTotal: 16384 * 1024 * 1024,
			wantUsed:  16496071802, // floor(15731.88 * 1024 * 1024)
		},
		{
			name:      "zero swap",
			in:        "total = 0.00M  used = 0.00M  free = 0.00M  (encrypted)",
			wantTotal: 0,
			wantUsed:  0,
		},
		{
			name:      "GiB units",
			in:        "total = 8.00G  used = 2.50G  free = 5.50G",
			wantTotal: 8 * 1024 * 1024 * 1024,
			wantUsed:  uint64(2.5 * 1024 * 1024 * 1024),
		},
		{
			name:    "malformed",
			in:      "not swap output",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotTotal, gotUsed, err := parseDarwinSwapUsage(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if gotTotal != tc.wantTotal || gotUsed != tc.wantUsed {
				t.Fatalf("got (%d, %d), want (%d, %d)", gotTotal, gotUsed, tc.wantTotal, tc.wantUsed)
			}
		})
	}
}

func TestParseDarwinPressure(t *testing.T) {
	t.Parallel()

	levelTests := []struct {
		in      string
		want    MemoryPressure
		wantErr bool
	}{
		{in: "1\n", want: PressureNormal},
		{in: "2\n", want: PressureWarn},
		{in: "4\n", want: PressureCritical},
		{in: "0\n", wantErr: true},
		{in: "abc", wantErr: true},
	}

	for _, tc := range levelTests {
		got, err := parseDarwinPressureLevel(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Fatalf("parseDarwinPressureLevel(%q) expected error", tc.in)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Fatalf("parseDarwinPressureLevel(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
	}

	mpTests := []struct {
		name    string
		in      string
		want    MemoryPressure
		wantErr bool
	}{
		{
			name: "normal 33%",
			in:   "The system has 17179869184 (1048576 pages with a page size of 16384).\nSystem-wide memory free percentage: 33%\n",
			want: PressureNormal,
		},
		{
			name: "warn 18%",
			in:   "System-wide memory free percentage: 18%\n",
			want: PressureWarn,
		},
		{
			name: "critical 6%",
			in:   "System-wide memory free percentage: 6%\n",
			want: PressureCritical,
		},
		{
			name:    "missing line",
			in:      "unrelated output",
			wantErr: true,
		},
	}

	for _, tc := range mpTests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseDarwinMemoryPressureOutput(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got (%q, %v), want (%q, nil)", got, err, tc.want)
			}
		})
	}
}

func TestBuildDarwinSnapshot(t *testing.T) {
	t.Parallel()

	vm, err := parseDarwinVMStat(sampleDarwinVMStatAppleSilicon)
	if err != nil {
		t.Fatalf("unexpected parse error: %v", err)
	}
	now := time.Date(2026, 12, 17, 18, 0, 0, 0, time.UTC)
	snap := buildDarwinSnapshot(17179869184, vm, 16384*1024*1024, 15731*1024*1024, PressureWarn, now)

	if math.Abs(snap.TotalGB()-16.0) > 0.01 {
		t.Fatalf("TotalGB = %.2f, want 16.00", snap.TotalGB())
	}
	if snap.UsedBytes+snap.AvailableBytes != snap.TotalBytes {
		t.Fatalf("UsedBytes (%d) + AvailableBytes (%d) != TotalBytes (%d)",
			snap.UsedBytes, snap.AvailableBytes, snap.TotalBytes)
	}
	if snap.Pressure != PressureWarn {
		t.Fatalf("Pressure = %q, want %q", snap.Pressure, PressureWarn)
	}
	if snap.CompressedBytes == 0 {
		t.Fatal("expected non-zero CompressedBytes")
	}
}

func TestParseLinuxMeminfoAndPSI(t *testing.T) {
	t.Parallel()

	meminfoFixture := `MemTotal:       65536000 kB
MemFree:         4000000 kB
MemAvailable:   32768000 kB
Buffers:         1000000 kB
Cached:         20000000 kB
SwapTotal:       8388608 kB
SwapFree:        6291456 kB
`
	info, err := parseLinuxMeminfo(meminfoFixture)
	if err != nil {
		t.Fatalf("parseLinuxMeminfo error: %v", err)
	}
	if info.totalBytes != 65536000*1024 {
		t.Fatalf("totalBytes = %d, want %d", info.totalBytes, uint64(65536000*1024))
	}
	if info.availableBytes != 32768000*1024 {
		t.Fatalf("availableBytes = %d, want %d", info.availableBytes, uint64(32768000*1024))
	}

	tests := []struct {
		name         string
		psiRaw       string
		wantPressure MemoryPressure
	}{
		{
			name:         "normal PSI",
			psiRaw:       "some avg10=0.40 avg60=0.20 avg300=0.10 total=100\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n",
			wantPressure: PressureNormal,
		},
		{
			name:         "warn PSI",
			psiRaw:       "some avg10=18.50 avg60=10.00 avg300=4.00 total=900\nfull avg10=2.50 avg60=1.00 avg300=0.50 total=100\n",
			wantPressure: PressureWarn,
		},
		{
			name:         "critical PSI",
			psiRaw:       "some avg10=45.00 avg60=30.00 avg300=15.00 total=9999\nfull avg10=12.30 avg60=8.00 avg300=3.00 total=2222\n",
			wantPressure: PressureCritical,
		},
	}

	now := time.Date(2026, 12, 17, 18, 0, 0, 0, time.UTC)
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			psi, err := parseLinuxPSI(tc.psiRaw)
			if err != nil {
				t.Fatalf("parseLinuxPSI error: %v", err)
			}
			snap := buildLinuxSnapshot(info, psi, now)
			if snap.Pressure != tc.wantPressure {
				t.Fatalf("Pressure = %q, want %q", snap.Pressure, tc.wantPressure)
			}
			if snap.SwapUsedBytes != (8388608-6291456)*1024 {
				t.Fatalf("SwapUsedBytes = %d, want %d", snap.SwapUsedBytes, uint64((8388608-6291456)*1024))
			}
		})
	}
}

func TestParseLinuxMeminfoFallbackWithoutMemAvailable(t *testing.T) {
	t.Parallel()

	legacy := `MemTotal:  16384000 kB
MemFree:    1000000 kB
Buffers:     500000 kB
Cached:     2500000 kB
`
	info, err := parseLinuxMeminfo(legacy)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	wantAvail := uint64((1000000 + 500000 + 2500000) * 1024)
	if info.availableBytes != wantAvail {
		t.Fatalf("availableBytes = %d, want %d", info.availableBytes, wantAvail)
	}
}

func TestPlatformAdapterLiveSmoke(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skipf("live smoke test only runs on darwin/linux, got %s", runtime.GOOS)
	}

	adapter := New()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	snap, err := adapter.MemoryState(ctx)
	if err != nil {
		t.Fatalf("MemoryState failed: %v", err)
	}
	if snap.TotalBytes == 0 {
		t.Fatal("expected TotalBytes > 0")
	}
	if snap.AvailableBytes > snap.TotalBytes {
		t.Fatalf("AvailableBytes (%d) > TotalBytes (%d)", snap.AvailableBytes, snap.TotalBytes)
	}
	switch snap.Pressure {
	case PressureNormal, PressureWarn, PressureCritical:
	default:
		t.Fatalf("unexpected Pressure: %q", snap.Pressure)
	}

	// Verify CowClone clones a directory cleanly on the host OS.
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	dst := filepath.Join(tmp, "dst")
	if mkErr := os.MkdirAll(src, 0o750); mkErr != nil {
		t.Fatal(mkErr)
	}
	if wErr := os.WriteFile(filepath.Join(src, "hello.txt"), []byte("cow-ok"), 0o600); wErr != nil {
		t.Fatal(wErr)
	}
	if cloneErr := adapter.CowClone(src, dst); cloneErr != nil {
		t.Fatalf("CowClone failed: %v", cloneErr)
	}
	got, err := os.ReadFile(filepath.Join(dst, "hello.txt"))
	if err != nil || string(got) != "cow-ok" {
		t.Fatalf("cloned content = (%q, %v), want cow-ok", string(got), err)
	}
}
