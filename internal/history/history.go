// Package history stores opt-in, local-only daily counters. It never accepts
// command text, project names, environment values or identifying labels.
package history

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/vivekkhimani/t3-gov/internal/osadapter"
)

const Retention = 30
const dateFormat = "2006-01-02"

type Daily struct {
	Date          string `json:"date,omitempty"`
	Setups        int    `json:"setup_attempts"`
	SetupMS       int64  `json:"setup_total_ms"`
	SetupFailures int    `json:"setup_failures"`
	Commands      int    `json:"commands"`
	CommandMS     int64  `json:"command_total_ms"`
	Failures      int    `json:"command_failures"`
	Queued        int    `json:"queued_commands"`
	WaitMS        int64  `json:"queue_total_ms"`
	Samples       int    `json:"host_samples"`
	Warn          int    `json:"warning_samples"`
	Critical      int    `json:"critical_samples"`
	PeakSwapMiB   uint64 `json:"sampled_peak_swap_mib"`
}

func (d *Daily) add(v Daily) {
	d.Setups += v.Setups
	d.SetupMS += v.SetupMS
	d.SetupFailures += v.SetupFailures
	d.Commands += v.Commands
	d.CommandMS += v.CommandMS
	d.Failures += v.Failures
	d.Queued += v.Queued
	d.WaitMS += v.WaitMS
	d.Samples += v.Samples
	d.Warn += v.Warn
	d.Critical += v.Critical
	d.PeakSwapMiB = max(d.PeakSwapMiB, v.PeakSwapMiB)
}

type state struct {
	Enabled bool    `json:"enabled"`
	Days    []Daily `json:"days"`
}

type Report struct {
	Enabled bool    `json:"enabled"`
	From    string  `json:"from_utc"`
	Through string  `json:"through_utc"`
	Days    []Daily `json:"days"`
	Total   Daily   `json:"total"`
}

func Path() (string, error) {
	root := os.Getenv("XDG_STATE_HOME")
	if !filepath.IsAbs(root) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		root = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(root, "gov", "history.json"), nil
}

func load(path string) (state, error) {
	var s state
	//nolint:gosec // caller resolves the per-user state path
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	err = json.Unmarshal(b, &s)
	return s, err
}

func Read(now time.Time, days, offset int) (Report, error) {
	if days < 1 || days > Retention || offset < 0 || offset > Retention-days {
		return Report{}, fmt.Errorf("select 1 to %d days within the retention window", Retention)
	}
	path, err := Path()
	if err != nil {
		return Report{}, err
	}
	s, err := load(path)
	if err != nil {
		return Report{}, err
	}
	end := now.UTC().AddDate(0, 0, -offset)
	r := Report{Enabled: s.Enabled, From: end.AddDate(0, 0, 1-days).Format(dateFormat), Through: end.Format(dateFormat), Days: []Daily{}}
	for _, d := range s.Days {
		if d.Date >= r.From && d.Date <= r.Through {
			r.Days = append(r.Days, d)
			r.Total.add(d)
		}
	}
	return r, nil
}

func Configure(action string) error {
	switch action {
	case "enable", "disable", "clear":
		return update(time.Now(), action, Daily{})
	default:
		return errors.New("expected enable, disable or clear")
	}
}

// Record is best effort. Measurements must never change an application's exit code.
func Record(v Daily) { _ = update(time.Now(), "", v) }

func Sample(m osadapter.MemorySnapshot) {
	d := Daily{Samples: 1, PeakSwapMiB: m.SwapUsedBytes >> 20}
	if m.Pressure == osadapter.PressureWarn {
		d.Warn = 1
	}
	if m.Pressure == osadapter.PressureCritical {
		d.Critical = 1
	}
	Record(d)
}

func update(now time.Time, action string, v Daily) error {
	path, err := Path()
	if err != nil {
		return err
	}
	if action == "" {
		if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
			return nil
		}
	}
	dir := filepath.Dir(path)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	// Lock the stable sibling, since each write replaces the JSON inode.
	//nolint:gosec // state directory chosen by the local user, fixed file name
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	mode := syscall.LOCK_EX
	if v.Samples > 0 {
		mode |= syscall.LOCK_NB
	} // never delay the pressure watchdog behind a writer
	if err = syscall.Flock(int(lock.Fd()), mode); err != nil {
		return err
	}
	s, err := load(path)
	if err != nil {
		return err
	}
	today := now.UTC().Format(dateFormat)
	oldest := now.UTC().AddDate(0, 0, 1-Retention).Format(dateFormat)
	s.Days = slices.DeleteFunc(s.Days, func(d Daily) bool { return d.Date < oldest })
	switch action {
	case "enable":
		s.Enabled = true
	case "disable":
		s.Enabled = false
	case "clear":
		s.Days = nil
	default:
		if !s.Enabled {
			return nil
		}
		i := slices.IndexFunc(s.Days, func(d Daily) bool { return d.Date == today })
		if i < 0 {
			i = len(s.Days)
			s.Days = append(s.Days, Daily{Date: today})
		}
		s.Days[i].add(v)
	}
	tmp, err := os.CreateTemp(dir, ".history-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	err = json.NewEncoder(tmp).Encode(s)
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(tmp.Name(), path)
}
