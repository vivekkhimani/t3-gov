package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/vivekkhimani/t3-gov/internal/osadapter"
)

// CowDirPlugin maintains warm dependency directories (node_modules, .venv, etc.)
// keyed by lockfile SHA under ~/.cache/gov/warm/<repo>/<sha>/ and clones them
// into new worktrees in <1s via APFS clonefile (macOS) or XFS/Btrfs reflink (Linux).
type CowDirPlugin struct {
	cfg      PluginConfig
	adapter  osadapter.OSAdapter
	cacheDir string
}

// NewCowDirPlugin creates a CoW dependency cloning StackPlugin.
func NewCowDirPlugin(cfg PluginConfig, adapter osadapter.OSAdapter) *CowDirPlugin {
	if adapter == nil {
		adapter = osadapter.New()
	}
	home, _ := os.UserHomeDir()
	return &CowDirPlugin{
		cfg:      cfg,
		adapter:  adapter,
		cacheDir: filepath.Join(home, ".cache", "gov", "warm"),
	}
}

func (c *CowDirPlugin) Name() string { return "cow-dir" }

func (c *CowDirPlugin) dirs() []string {
	d := c.cfg.StringSlice("dirs")
	if len(d) == 0 {
		return []string{"node_modules"}
	}
	return d
}

func (c *CowDirPlugin) lockfile() string {
	return c.cfg.String("lockfile", "package-lock.json")
}

// EnsureShared ensures the cache directory exists and seeds it from the primary repo
// if the repo already has warm dependency directories matching the current lockfile SHA.
func (c *CowDirPlugin) EnsureShared(_ context.Context, cfg PluginConfig) error {
	if cfg != nil {
		c.cfg = cfg
	}
	if err := os.MkdirAll(c.cacheDir, 0o700); err != nil {
		return fmt.Errorf("cow-dir: creating cache dir: %w", err)
	}

	repoRoot := c.cfg.String("_repo_root", "")
	if repoRoot == "" {
		return nil
	}
	lockSHA, ok, err := c.hashLockfile(repoRoot)
	if err != nil {
		return fmt.Errorf("cow-dir: hashing lockfile: %w", err)
	}
	if !ok {
		return nil
	}

	repoName := Slugify(filepath.Base(repoRoot))
	for _, relDir := range c.dirs() {
		src := filepath.Join(repoRoot, relDir)
		fi, statErr := os.Stat(src)
		if statErr != nil || !fi.IsDir() {
			continue
		}
		warmDst := c.warmPath(repoName, lockSHA, relDir)
		if _, warmErr := os.Stat(warmDst); warmErr == nil {
			continue // warm cache already populated for this lockfile SHA
		}
		if err := c.cloneAtomic(src, warmDst); err != nil {
			return fmt.Errorf("cow-dir: warming cache for %s: %w", relDir, err)
		}
	}
	return nil
}

// Provision clones each configured dependency directory from the warm lockfile-SHA cache
// into wt.Root via OSAdapter.CowClone (<1s on APFS/XFS).
func (c *CowDirPlugin) Provision(_ context.Context, wt WorktreeRef) (ProvisionResult, error) {
	lockSHA, ok, err := c.hashLockfile(wt.Root)
	if err != nil {
		return ProvisionResult{}, fmt.Errorf("cow-dir: hashing lockfile: %w", err)
	}
	if !ok {
		return ProvisionResult{
			Detail: fmt.Sprintf("skipped (lockfile %s not found)", c.lockfile()),
		}, nil
	}

	repoName := Slugify(wt.Repo)
	if repoName == "" {
		repoName = Slugify(wt.Name)
	}

	var cloned []string
	for _, relDir := range c.dirs() {
		dst := filepath.Join(wt.Root, relDir)
		warmSrc := c.warmPath(repoName, lockSHA, relDir)

		// If worktree already has the dir, seed the warm cache if missing and skip cloning.
		if fi, statErr := os.Stat(dst); statErr == nil && fi.IsDir() {
			if _, warmErr := os.Stat(warmSrc); errors.Is(warmErr, os.ErrNotExist) {
				_ = c.cloneAtomic(dst, warmSrc)
			}
			cloned = append(cloned, relDir+"(existing)")
			continue
		}

		// Clone from warm cache into worktree if warm cache exists.
		if fi, warmErr := os.Stat(warmSrc); warmErr == nil && fi.IsDir() {
			if err := c.cloneAtomic(warmSrc, dst); err != nil {
				return ProvisionResult{}, fmt.Errorf("cow-dir: cloning %s: %w", relDir, err)
			}
			cloned = append(cloned, relDir+"(cow)")
		} else {
			cloned = append(cloned, relDir+"(cold-cache)")
		}
	}

	return ProvisionResult{
		Metadata: map[string]string{"lock_sha": lockSHA},
		Detail:   fmt.Sprintf("lock=%s dirs=%s", lockSHA[:8], strings.Join(cloned, ",")),
	}, nil
}

func (c *CowDirPlugin) Env(context.Context, WorktreeRef) (map[string]string, error) {
	return nil, nil
}

func (c *CowDirPlugin) Hibernate(context.Context, WorktreeRef) error { return nil }
func (c *CowDirPlugin) Teardown(context.Context, WorktreeRef) error  { return nil }

func (c *CowDirPlugin) warmPath(repoSlug, lockSHA, relDir string) string {
	return filepath.Join(c.cacheDir, repoSlug, lockSHA, filepath.Clean(relDir))
}

func (c *CowDirPlugin) hashLockfile(root string) (string, bool, error) {
	lockPath := filepath.Join(root, c.lockfile())
	//nolint:gosec // lockfile path is repo-configured relative to worktree root
	raw, err := os.ReadFile(lockPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])[:16], true, nil
}

func (c *CowDirPlugin) cloneAtomic(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return err
	}
	tmp := dst + ".govtmp"
	_ = os.RemoveAll(tmp)
	if err := c.adapter.CowClone(src, tmp); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	return nil
}
