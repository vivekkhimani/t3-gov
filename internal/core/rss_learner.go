package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// RSSStat holds the exponential moving average (EMA) of observed peak RSS and duration
// for a given (repo, class, cmd_signature) workload key.
type RSSStat struct {
	PeakRSSMB      int       `json:"peak_rss_mb"`
	AvgDurationSec float64   `json:"avg_duration_sec"`
	Samples        int       `json:"samples"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// RSSLearner self-calibrates per-command RAM and runtime estimates using an EMA
// persisted to ~/.local/state/gov/stats.json.
type RSSLearner struct {
	mu    sync.RWMutex
	path  string
	alpha float64
	stats map[string]RSSStat
}

// DefaultStatsPath returns ~/.local/state/gov/stats.json.
func DefaultStatsPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolving home dir: %w", err)
	}
	return filepath.Join(home, ".local", "state", "gov", "stats.json"), nil
}

// NewRSSLearner loads persisted EMA stats from path (missing file starts empty).
func NewRSSLearner(path string) *RSSLearner {
	l := &RSSLearner{
		path:  path,
		alpha: 0.35, // converges smoothly within 2–3 runs while dampening one-off spikes
		stats: make(map[string]RSSStat),
	}
	if path != "" {
		l.load()
	}
	return l
}

// StatsKey builds a stable lookup key for (repo, class, cmdSignature).
func StatsKey(repo, class, cmdSignature string) string {
	return repo + "|" + class + "|" + cmdSignature
}

// Estimate returns the learned peak RSS (MB) and expected duration (sec),
// falling back to fallbackRAMMB and 30s when no observations exist yet.
func (l *RSSLearner) Estimate(key string, fallbackRAMMB int) (estRAMMB int, estDurationSec float64) {
	l.mu.RLock()
	st, ok := l.stats[key]
	l.mu.RUnlock()
	if !ok || st.Samples == 0 {
		return fallbackRAMMB, 30.0
	}
	return st.PeakRSSMB, st.AvgDurationSec
}

// Observe updates the EMA for key and persists atomically to disk if path is configured.
func (l *RSSLearner) Observe(key string, peakRSSMB int, duration time.Duration) error {
	if key == "" || peakRSSMB <= 0 {
		return nil
	}
	durSec := duration.Seconds()
	if durSec < 0.1 {
		durSec = 0.1
	}

	l.mu.Lock()
	prev, ok := l.stats[key]
	var next RSSStat
	if !ok || prev.Samples == 0 {
		next = RSSStat{
			PeakRSSMB:      peakRSSMB,
			AvgDurationSec: durSec,
			Samples:        1,
			UpdatedAt:      time.Now().UTC(),
		}
	} else {
		emaRAM := l.alpha*float64(peakRSSMB) + (1-l.alpha)*float64(prev.PeakRSSMB)
		emaDur := l.alpha*durSec + (1-l.alpha)*prev.AvgDurationSec
		next = RSSStat{
			PeakRSSMB:      int(emaRAM + 0.5),
			AvgDurationSec: emaDur,
			Samples:        prev.Samples + 1,
			UpdatedAt:      time.Now().UTC(),
		}
	}
	l.stats[key] = next
	snapshot := make(map[string]RSSStat, len(l.stats))
	maps.Copy(snapshot, l.stats)
	path := l.path
	l.mu.Unlock()

	if path == "" {
		return nil
	}
	return writeStatsAtomically(path, snapshot)
}

func (l *RSSLearner) load() {
	raw, err := os.ReadFile(l.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		return
	}
	var loaded map[string]RSSStat
	if err := json.Unmarshal(raw, &loaded); err == nil && loaded != nil {
		l.stats = loaded
	}
}

func writeStatsAtomically(path string, stats map[string]RSSStat) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating stats dir: %w", err)
	}
	raw, err := json.MarshalIndent(stats, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding stats: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return fmt.Errorf("writing temp stats: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("renaming stats: %w", err)
	}
	return nil
}
