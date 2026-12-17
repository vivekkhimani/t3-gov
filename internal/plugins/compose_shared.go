package plugins

import (
	"context"
	"fmt"
	"path/filepath"
)

// ComposeSharedPlugin ensures 1x shared data-plane subset of docker-compose.yml
// is running (e.g. postgres, clickhouse, valkey) instead of per-worktree compose stacks.
type ComposeSharedPlugin struct {
	cfg    PluginConfig
	execFn cmdExecFunc
}

// NewComposeSharedPlugin creates a shared Docker Compose data-plane plugin.
func NewComposeSharedPlugin(cfg PluginConfig) *ComposeSharedPlugin {
	return &ComposeSharedPlugin{
		cfg:    cfg,
		execFn: defaultPluginExec,
	}
}

func (c *ComposeSharedPlugin) Name() string { return "compose-shared" }

// EnsureShared starts only the declared shared services once (`docker compose up -d <services...>`).
func (c *ComposeSharedPlugin) EnsureShared(ctx context.Context, cfg PluginConfig) error {
	if cfg != nil {
		c.cfg = cfg
	}
	services := c.cfg.StringSlice("services")
	if len(services) == 0 {
		return nil
	}

	file := c.cfg.String("file", "docker-compose.yml")
	overlay := c.cfg.String("sandbox_overlay", "")
	project := c.cfg.String("project_name", "t3gov-shared")
	workDir := c.cfg.String("_repo_root", "")

	args := []string{"compose", "-p", project, "-f", file}
	if overlay != "" {
		args = append(args, "-f", overlay)
	}
	args = append(args, "up", "-d")
	args = append(args, services...)

	fn := c.execFn
	if fn == nil {
		fn = defaultPluginExec
	}
	if _, err := fn(ctx, workDir, nil, "docker", args...); err != nil {
		return fmt.Errorf("compose-shared: starting %v from %s: %w", services, filepath.Base(file), err)
	}
	return nil
}

func (c *ComposeSharedPlugin) Provision(_ context.Context, _ WorktreeRef) (ProvisionResult, error) {
	return ProvisionResult{
		Detail: fmt.Sprintf("shared data plane active (%v)", c.cfg.StringSlice("services")),
	}, nil
}

func (c *ComposeSharedPlugin) Env(context.Context, WorktreeRef) (map[string]string, error) {
	return nil, nil
}

func (c *ComposeSharedPlugin) Hibernate(context.Context, WorktreeRef) error { return nil }
func (c *ComposeSharedPlugin) Teardown(context.Context, WorktreeRef) error  { return nil }
