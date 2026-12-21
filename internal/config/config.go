// Package config loads, merges, validates, and hot-reloads user and repository
// TOML configuration (`~/.config/gov/config.toml` + nearest `gov.toml`).
package config

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"
)

// Duration wraps time.Duration for human-readable TOML decoding (e.g. "20m").
type Duration struct {
	time.Duration
}

// UnmarshalText parses Go duration strings from TOML.
func (d *Duration) UnmarshalText(b []byte) error {
	parsed, err := time.ParseDuration(string(b))
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", string(b), err)
	}
	d.Duration = parsed
	return nil
}

// Config is the merged effective configuration for gov and govd.
type Config struct {
	Version int                    `toml:"version" json:"version"`
	Host    HostConfig             `toml:"host" json:"host"`
	Classes map[string]ClassConfig `toml:"classes" json:"classes"`
	Plugins map[string]any         `toml:"plugins" json:"plugins,omitempty"`

	// Sources records the config files loaded to produce this Config.
	Sources []string `toml:"-" json:"sources,omitempty"`
}

// HostConfig governs host-wide admission, throttling, and hibernation limits.
type HostConfig struct {
	MaxReservedRAMRatio float64  `toml:"max_reserved_ram_ratio" json:"max_reserved_ram_ratio"`
	IdleDevServerTTL    Duration `toml:"idle_dev_server_ttl" json:"idle_dev_server_ttl"`
	MaxActiveDevServers int      `toml:"max_active_dev_servers" json:"max_active_dev_servers"`
	OverflowMode        string   `toml:"overflow_mode" json:"overflow_mode"` // "nice" | "cgroup" | "none"
	ForegroundPriority  bool     `toml:"foreground_priority" json:"foreground_priority"`
	EnableMakeJobserver bool     `toml:"enable_make_jobserver" json:"enable_make_jobserver"`
}

// ClassConfig defines matching rules, concurrency caps, and rewrites for a workload class.
type ClassConfig struct {
	Match                []string          `toml:"match" json:"match"`
	Action               string            `toml:"action" json:"action,omitempty"` // "" (rewrite) | "rewrite" | "redirect" | "pass"
	Message              string            `toml:"message" json:"message,omitempty"`
	MaxConcurrent        int               `toml:"max_concurrent" json:"max_concurrent"`
	EstRAMMB             int               `toml:"est_ram_mb" json:"est_ram_mb"`
	Dedup                bool              `toml:"dedup" json:"dedup"`
	Env                  map[string]string `toml:"env" json:"env,omitempty"`
	OverflowEnv          map[string]string `toml:"overflow_env" json:"overflow_env,omitempty"`
	OverflowRewriteFlags map[string]string `toml:"overflow_rewrite_flags" json:"overflow_rewrite_flags,omitempty"`
}

// Default returns a safe baseline configuration that works out of the box with zero files.
func Default() Config {
	return Config{
		Version: 1,
		Host: HostConfig{
			MaxReservedRAMRatio: 0.75,
			IdleDevServerTTL:    Duration{Duration: 20 * time.Minute},
			MaxActiveDevServers: 4,
			OverflowMode:        "nice",
			ForegroundPriority:  true,
			EnableMakeJobserver: true,
		},
		Classes: map[string]ClassConfig{
			"browser-e2e": {
				Match:         []string{"playwright", "test-storybook"},
				MaxConcurrent: 1,
				EstRAMMB:      3000,
				Env:           map[string]string{"PLAYWRIGHT_WORKERS": "2"},
			},
			"docker-build": {
				Match:         []string{"docker build", "docker compose build", "docker-compose build"},
				MaxConcurrent: 1,
				EstRAMMB:      2500,
			},
			"heavy-js": {
				Match:         []string{"next build", "npm run lint", "npm run typecheck", "tsc", "eslint", "vitest", "jest"},
				MaxConcurrent: 2,
				EstRAMMB:      2000,
				OverflowEnv:   map[string]string{"NODE_OPTIONS": "--max-old-space-size=2048"},
			},
			"backend-test": {
				Match:                []string{"pytest", "cargo test", "go test"},
				MaxConcurrent:        2,
				EstRAMMB:             1500,
				OverflowRewriteFlags: map[string]string{"-n auto": "-n 2"},
			},
		},
		Plugins: map[string]any{},
	}
}

// UserConfigPath returns `~/.config/gov/config.toml` (honoring XDG_CONFIG_HOME).
func UserConfigPath() (string, error) {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "gov", "config.toml"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolving home dir: %w", err)
	}
	return filepath.Join(home, ".config", "gov", "config.toml"), nil
}

// DefaultSocketPath returns `~/.local/run/govd.sock`.
func DefaultSocketPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolving home dir: %w", err)
	}
	return filepath.Join(home, ".local", "run", "govd.sock"), nil
}

// DefaultPIDPath returns `~/.local/run/govd.pid`.
func DefaultPIDPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolving home dir: %w", err)
	}
	return filepath.Join(home, ".local", "run", "govd.pid"), nil
}

// FindRepoConfig walks upward from startDir looking for the nearest `gov.toml`.
// If startDir is inside a linked git worktree that does not yet have a committed
// `gov.toml`, it also checks the main repository checkout resolved from the
// worktree's `.git` file so developers can adopt t3-gov locally before committing.
// Returns empty string when none is found.
func FindRepoConfig(startDir string) string {
	if startDir == "" {
		return ""
	}
	curr := filepath.Clean(startDir)
	var worktreeMainRoot string
	for range 25 {
		candidate := filepath.Join(curr, "gov.toml")
		if fi, err := os.Stat(candidate); err == nil && !fi.IsDir() {
			return candidate
		}
		if worktreeMainRoot == "" {
			if mainRoot := resolveWorktreeMainRepo(curr); mainRoot != "" {
				worktreeMainRoot = mainRoot
			}
		}
		parent := filepath.Dir(curr)
		if parent == curr {
			break
		}
		curr = parent
	}
	if worktreeMainRoot != "" {
		candidate := filepath.Join(worktreeMainRoot, "gov.toml")
		if fi, err := os.Stat(candidate); err == nil && !fi.IsDir() {
			return candidate
		}
	}
	return ""
}

// resolveWorktreeMainRepo checks if dir has a `.git` file pointing to
// `<mainRepo>/.git/worktrees/<name>` and returns `<mainRepo>` without spawning git.
func resolveWorktreeMainRepo(dir string) string {
	dotGit := filepath.Join(dir, ".git")
	fi, err := os.Stat(dotGit)
	if err != nil || fi.IsDir() {
		return ""
	}
	//nolint:gosec // reading .git worktree pointer file inside caller directory
	raw, err := os.ReadFile(dotGit)
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(raw))
	gitDir, ok := strings.CutPrefix(line, "gitdir:")
	if !ok {
		return ""
	}
	gitDir = strings.TrimSpace(gitDir)
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Clean(filepath.Join(dir, gitDir))
	}
	// Linked worktree gitdir has the form `<mainRepo>/.git/worktrees/<name>`.
	parent := filepath.Dir(gitDir)
	if filepath.Base(parent) != "worktrees" {
		return ""
	}
	commonGitDir := filepath.Dir(parent)
	if filepath.Base(commonGitDir) != ".git" {
		return ""
	}
	return filepath.Dir(commonGitDir)
}

// Load reads and merges Default() <- userPath (optional) <- repoPath (optional)
// and validates the resulting configuration.
func Load(userPath, repoPath string) (Config, error) {
	cfg := Default()

	for _, p := range []string{userPath, repoPath} {
		if p == "" {
			continue
		}
		//nolint:gosec // user- and repo-scoped config files are intentionally read from caller paths
		data, err := os.ReadFile(p)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return Config{}, fmt.Errorf("reading config %s: %w", p, err)
		}
		var overlay Config
		if _, err := toml.Decode(string(data), &overlay); err != nil {
			return Config{}, fmt.Errorf("decoding config %s: %w", p, err)
		}
		mergeConfig(&cfg, overlay)
		cfg.Sources = append(cfg.Sources, p)
	}

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// LoadForDir loads user config merged with the nearest repo `gov.toml` from dir.
func LoadForDir(dir string) (Config, error) {
	userPath, err := UserConfigPath()
	if err != nil {
		userPath = ""
	}
	repoPath := FindRepoConfig(dir)
	return Load(userPath, repoPath)
}

func mergeConfig(dst *Config, src Config) {
	if src.Version != 0 {
		dst.Version = src.Version
	}
	if src.Host.MaxReservedRAMRatio != 0 {
		dst.Host.MaxReservedRAMRatio = src.Host.MaxReservedRAMRatio
	}
	if src.Host.IdleDevServerTTL.Duration != 0 {
		dst.Host.IdleDevServerTTL = src.Host.IdleDevServerTTL
	}
	if src.Host.MaxActiveDevServers != 0 {
		dst.Host.MaxActiveDevServers = src.Host.MaxActiveDevServers
	}
	if src.Host.OverflowMode != "" {
		dst.Host.OverflowMode = src.Host.OverflowMode
	}
	if len(src.Classes) > 0 {
		if dst.Classes == nil {
			dst.Classes = make(map[string]ClassConfig, len(src.Classes))
		}
		maps.Copy(dst.Classes, src.Classes)
	}
	if len(src.Plugins) > 0 {
		if dst.Plugins == nil {
			dst.Plugins = make(map[string]any, len(src.Plugins))
		}
		maps.Copy(dst.Plugins, src.Plugins)
	}
}

// Validate enforces invariants across host settings, classes, and plugin blocks.
func (c Config) Validate() error {
	if c.Version != 1 {
		return fmt.Errorf("config: unsupported version %d (want 1)", c.Version)
	}
	if c.Host.MaxReservedRAMRatio <= 0.1 || c.Host.MaxReservedRAMRatio > 0.95 {
		return fmt.Errorf("config: host.max_reserved_ram_ratio %.2f must be in (0.10, 0.95]", c.Host.MaxReservedRAMRatio)
	}
	if c.Host.MaxActiveDevServers < 1 {
		return fmt.Errorf("config: host.max_active_dev_servers %d must be >= 1", c.Host.MaxActiveDevServers)
	}
	switch c.Host.OverflowMode {
	case "nice", "cgroup", "none":
	case "taskpolicy":
		return errors.New("config: host.overflow_mode \"taskpolicy\" is forbidden (causes 200x I/O starvation on macOS)")
	default:
		return fmt.Errorf("config: invalid host.overflow_mode %q (want nice|cgroup|none)", c.Host.OverflowMode)
	}

	for name, cls := range c.Classes {
		if len(cls.Match) == 0 {
			return fmt.Errorf("config: classes.%s.match must not be empty", name)
		}
		switch cls.Action {
		case "", "rewrite", "pass":
			if cls.MaxConcurrent < 1 {
				return fmt.Errorf("config: classes.%s.max_concurrent %d must be >= 1", name, cls.MaxConcurrent)
			}
			if cls.EstRAMMB < 0 {
				return fmt.Errorf("config: classes.%s.est_ram_mb %d must be >= 0", name, cls.EstRAMMB)
			}
		case "redirect":
			if cls.Message == "" {
				return fmt.Errorf("config: classes.%s with action=redirect requires a message", name)
			}
		default:
			return fmt.Errorf("config: classes.%s has invalid action %q", name, cls.Action)
		}
	}
	return nil
}

// Loader caches merged Config and hot-reloads automatically when file mtimes change.
type Loader struct {
	mu       sync.RWMutex
	userPath string
	repoPath string
	mtimes   map[string]time.Time
	cfg      Config
	loaded   bool
}

// NewLoader creates a hot-reloading Loader for userPath and repoPath.
func NewLoader(userPath, repoPath string) *Loader {
	return &Loader{
		userPath: userPath,
		repoPath: repoPath,
		mtimes:   make(map[string]time.Time),
	}
}

// Current returns the active Config, reloading from disk if either source file's mtime changed.
func (l *Loader) Current() (Config, error) {
	l.mu.RLock()
	if l.loaded && !l.hasChangedLocked() {
		cfg := l.cfg
		l.mu.RUnlock()
		return cfg, nil
	}
	l.mu.RUnlock()

	l.mu.Lock()
	defer l.mu.Unlock()

	if l.loaded && !l.hasChangedLocked() {
		return l.cfg, nil
	}

	cfg, err := Load(l.userPath, l.repoPath)
	if err != nil {
		return Config{}, err
	}
	l.cfg = cfg
	l.mtimes = snapshotMtimes(l.userPath, l.repoPath)
	l.loaded = true
	return l.cfg, nil
}

func (l *Loader) hasChangedLocked() bool {
	current := snapshotMtimes(l.userPath, l.repoPath)
	if len(current) != len(l.mtimes) {
		return true
	}
	for k, v := range current {
		prev, ok := l.mtimes[k]
		if !ok || !prev.Equal(v) {
			return true
		}
	}
	return false
}

func snapshotMtimes(paths ...string) map[string]time.Time {
	m := make(map[string]time.Time, len(paths))
	for _, p := range paths {
		if p == "" {
			continue
		}
		if fi, err := os.Stat(p); err == nil {
			m[p] = fi.ModTime()
		}
	}
	return m
}
