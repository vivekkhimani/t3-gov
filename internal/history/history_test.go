package history

import (
	"errors"
	"os"
	"sync"
	"testing"
	"time"
)

func TestDailyHistory(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	path, err := Path()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	record := func(day int, d Daily) {
		t.Helper()
		if writeErr := update(now.AddDate(0, 0, day), "", d); writeErr != nil {
			t.Error(writeErr)
		}
	}
	record(0, Daily{Commands: 1})
	if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatal("created state before opt-in")
	}
	if err = update(now, "enable", Daily{}); err != nil {
		t.Fatal(err)
	}
	record(-30, Daily{Commands: 99})
	record(-7, Daily{Samples: 1, Critical: 1, PeakSwapMiB: 500})
	record(-6, Daily{Samples: 2, Warn: 1, PeakSwapMiB: 300})
	var wg sync.WaitGroup
	for range 24 {
		wg.Add(1)
		go func() { defer wg.Done(); record(0, Daily{Commands: 1, Failures: 1, PeakSwapMiB: 100}) }()
	}
	wg.Wait()
	read := func(days, offset int) Report {
		t.Helper()
		r, readErr := Read(now, days, offset)
		if readErr != nil {
			t.Fatal(readErr)
		}
		return r
	}
	r := read(7, 0)
	if len(r.Days) != 2 || r.Total.Commands != 24 || r.Total.Failures != 24 || r.Total.PeakSwapMiB != 300 || r.Total.Critical != 0 {
		t.Fatal(r)
	}
	if prev := read(7, 7); prev.Total.Critical != 1 || prev.Total.Commands != 0 {
		t.Fatal(prev)
	}
	if _, readErr := Read(now, 30, 1); readErr == nil {
		t.Fatal("invalid window")
	}
	saved, err := load(path)
	if err != nil || len(saved.Days) != 3 {
		t.Fatalf("retention: %v %v", saved, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("private mode required")
	}
	if err = update(now, "disable", Daily{}); err != nil {
		t.Fatal(err)
	}
	record(0, Daily{Commands: 1})
	if got := read(7, 0); got.Enabled || got.Total.Commands != 24 {
		t.Fatal(got)
	}
	if err = update(now, "clear", Daily{}); err != nil {
		t.Fatal(err)
	}
	if got := read(7, 0); len(got.Days) != 0 || got.Enabled {
		t.Fatal(got)
	}
}

func TestUnreadableHistoryIsPreserved(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if err := Configure("enable"); err != nil {
		t.Fatal(err)
	}
	path, _ := Path()
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	Record(Daily{Commands: 1})
	if _, err := Read(time.Now(), 7, 0); err == nil {
		t.Fatal("silently replaced invalid history")
	}
}
