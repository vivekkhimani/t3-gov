package plugins

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ClickHousePlugin manages 1x shared ClickHouse over its native HTTP interface,
// creating isolated `wt_<slug>` databases + scoped memory-capped SETTINGS PROFILEs.
type ClickHousePlugin struct {
	cfg    PluginConfig
	client *http.Client
}

// NewClickHousePlugin creates a ClickHouse isolation StackPlugin.
func NewClickHousePlugin(cfg PluginConfig) *ClickHousePlugin {
	return &ClickHousePlugin{
		cfg:    cfg,
		client: &http.Client{Timeout: 10 * time.Second},
	}
}

func (c *ClickHousePlugin) Name() string      { return "clickhouse-db" }
func (c *ClickHousePlugin) host() string      { return c.cfg.String("host", "127.0.0.1") }
func (c *ClickHousePlugin) httpPort() int     { return c.cfg.Int("http_port", 8123) }
func (c *ClickHousePlugin) nativePort() int   { return c.cfg.Int("native_port", 9000) }
func (c *ClickHousePlugin) maxMem() string    { return c.cfg.String("max_memory_usage", "2G") }
func (c *ClickHousePlugin) adminUser() string { return c.cfg.String("user", "default") }
func (c *ClickHousePlugin) adminPass() string { return c.cfg.String("password", "") }

func (c *ClickHousePlugin) baseURL() string {
	return fmt.Sprintf("http://%s:%d/", c.host(), c.httpPort())
}

func (c *ClickHousePlugin) execQuery(ctx context.Context, query string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL(), strings.NewReader(query))
	if err != nil {
		return "", err
	}
	if u := c.adminUser(); u != "" {
		req.SetBasicAuth(u, c.adminPass())
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("clickhouse HTTP %s: %w", c.baseURL(), err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("clickhouse query failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return strings.TrimSpace(string(body)), nil
}

func (c *ClickHousePlugin) dbName(wt WorktreeRef) (string, error) {
	slug := wt.Slug
	if slug == "" {
		slug = Slugify(wt.Name)
	}
	name := "wt_" + slug
	if err := ValidateIdentifier(name); err != nil {
		return "", err
	}
	return name, nil
}

// EnsureShared verifies ClickHouse is reachable via HTTP `SELECT 1`.
func (c *ClickHousePlugin) EnsureShared(ctx context.Context, cfg PluginConfig) error {
	if cfg != nil {
		c.cfg = cfg
	}
	if _, err := c.execQuery(ctx, "SELECT 1"); err != nil {
		return fmt.Errorf("clickhouse-db: unreachable: %w", err)
	}
	return nil
}

// Provision creates the per-worktree ClickHouse database and optional memory-capped profile.
func (c *ClickHousePlugin) Provision(ctx context.Context, wt WorktreeRef) (ProvisionResult, error) {
	db, err := c.dbName(wt)
	if err != nil {
		return ProvisionResult{}, err
	}
	if _, execErr := c.execQuery(ctx, "CREATE DATABASE IF NOT EXISTS "+db); execErr != nil {
		return ProvisionResult{}, fmt.Errorf("clickhouse-db: create db %s: %w", db, execErr)
	}

	// Best-effort settings profile + scoped user (requires access_management=1 on ClickHouse).
	profile := db + "_profile"
	memBytes := parseClickHouseBytes(c.maxMem())
	_, _ = c.execQuery(ctx, fmt.Sprintf("CREATE SETTINGS PROFILE IF NOT EXISTS %s SETTINGS max_memory_usage = %d", profile, memBytes))
	_, _ = c.execQuery(ctx, fmt.Sprintf("CREATE USER IF NOT EXISTS %s IDENTIFIED WITH no_password SETTINGS PROFILE '%s'", db, profile))
	_, _ = c.execQuery(ctx, fmt.Sprintf("GRANT ALL ON %s.* TO %s", db, db))

	env, err := c.Env(ctx, wt)
	if err != nil {
		return ProvisionResult{}, err
	}
	return ProvisionResult{
		Env:      env,
		Metadata: map[string]string{"database": db, "max_memory_usage": c.maxMem()},
		Detail:   fmt.Sprintf("provisioned ClickHouse database %s (max_memory_usage=%s)", db, c.maxMem()),
	}, nil
}

// Env returns isolated ClickHouse connection env vars for wt.
func (c *ClickHousePlugin) Env(_ context.Context, wt WorktreeRef) (map[string]string, error) {
	db, err := c.dbName(wt)
	if err != nil {
		return nil, err
	}
	return map[string]string{
		"CLICKHOUSE_HOST":        c.host(),
		"CLICKHOUSE_HTTP_PORT":   strconv.Itoa(c.httpPort()),
		"CLICKHOUSE_NATIVE_PORT": strconv.Itoa(c.nativePort()),
		"CLICKHOUSE_DATABASE":    db,
	}, nil
}

func (c *ClickHousePlugin) Hibernate(context.Context, WorktreeRef) error { return nil }

// Teardown drops the worktree's ClickHouse database, user, and settings profile.
func (c *ClickHousePlugin) Teardown(ctx context.Context, wt WorktreeRef) error {
	db, err := c.dbName(wt)
	if err != nil {
		return err
	}
	_, _ = c.execQuery(ctx, "DROP USER IF EXISTS "+db)
	_, _ = c.execQuery(ctx, "DROP SETTINGS PROFILE IF EXISTS "+db+"_profile")
	_, err = c.execQuery(ctx, "DROP DATABASE IF EXISTS "+db)
	return err
}

func parseClickHouseBytes(spec string) uint64 {
	s := strings.TrimSpace(strings.ToUpper(spec))
	mult := uint64(1)
	switch {
	case strings.HasSuffix(s, "G"):
		mult = 1024 * 1024 * 1024
		s = strings.TrimSuffix(s, "G")
	case strings.HasSuffix(s, "M"):
		mult = 1024 * 1024
		s = strings.TrimSuffix(s, "M")
	}
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil || n == 0 {
		return 2 * 1024 * 1024 * 1024
	}
	return n * mult
}
