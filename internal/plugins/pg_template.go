package plugins

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

type cmdExecFunc func(ctx context.Context, dir string, env []string, name string, args ...string) (string, error)

func defaultPluginExec(ctx context.Context, dir string, env []string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("running %s %s: %w (%s)", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// PGTemplatePlugin manages 1x shared Postgres, auto-refreshes a pre-migrated template DB
// when migration files change, and clones per-worktree DBs in <200ms via FILE_COPY.
type PGTemplatePlugin struct {
	cfg      PluginConfig
	execFn   cmdExecFunc
	stateDir string
}

// NewPGTemplatePlugin creates a Postgres template-cloning StackPlugin.
func NewPGTemplatePlugin(cfg PluginConfig) *PGTemplatePlugin {
	home, _ := os.UserHomeDir()
	return &PGTemplatePlugin{
		cfg:      cfg,
		execFn:   defaultPluginExec,
		stateDir: filepath.Join(home, ".local", "state", "gov", "pg-template"),
	}
}

func (p *PGTemplatePlugin) Name() string { return "pg-template" }

func (p *PGTemplatePlugin) host() string { return p.cfg.String("host", "127.0.0.1") }
func (p *PGTemplatePlugin) port() int    { return p.cfg.Int("port", 5432) }
func (p *PGTemplatePlugin) user() string { return p.cfg.String("user", "postgres") }
func (p *PGTemplatePlugin) password() string {
	return p.cfg.String("password", "postgres")
}
func (p *PGTemplatePlugin) templateDB() string { return p.cfg.String("template_db", "gov_tpl") }
func (p *PGTemplatePlugin) strategy() string {
	s := strings.ToUpper(p.cfg.String("strategy", "FILE_COPY"))
	if s != "FILE_COPY" && s != "WAL_LOG" {
		return "FILE_COPY"
	}
	return s
}

func (p *PGTemplatePlugin) dbName(wt WorktreeRef) (string, error) {
	slug := wt.Slug
	if slug == "" {
		slug = Slugify(wt.Name)
	}
	prefix := strings.TrimRight(strings.ToLower(p.cfg.String("db_prefix", "")), "_")
	name := "wt_" + slug
	if prefix != "" {
		name = prefix + "_wt_" + slug
		if len(name) > 62 {
			name = Slugify(name)
		}
	}
	if err := ValidateIdentifier(name); err != nil {
		return "", err
	}
	return name, nil
}

func (p *PGTemplatePlugin) runPSQL(ctx context.Context, dbName, sql string) (string, error) {
	fn := p.execFn
	if fn == nil {
		fn = defaultPluginExec
	}
	env := []string{"PGPASSWORD=" + p.password()}
	container := p.cfg.String("container", "")
	if container != "" {
		return fn(ctx, "", nil, "docker", "exec", "-e", "PGPASSWORD="+p.password(), container,
			"psql", "-U", p.user(), "-d", dbName, "-v", "ON_ERROR_STOP=1", "-tAc", sql)
	}
	return fn(ctx, "", env, "psql",
		"-h", p.host(),
		"-p", strconv.Itoa(p.port()),
		"-U", p.user(),
		"-d", dbName,
		"-v", "ON_ERROR_STOP=1",
		"-tAc", sql)
}

// EnsureShared verifies Postgres is reachable and ensures the template DB exists
// and matches the current migrations_dir hash.
func (p *PGTemplatePlugin) EnsureShared(ctx context.Context, cfg PluginConfig) error {
	if cfg != nil {
		p.cfg = cfg
	}
	tpl := p.templateDB()
	if err := ValidateIdentifier(tpl); err != nil {
		return fmt.Errorf("pg-template: %w", err)
	}

	if _, err := p.runPSQL(ctx, "postgres", "SELECT 1"); err != nil {
		return fmt.Errorf("pg-template: shared Postgres unreachable at %s:%d: %w", p.host(), p.port(), err)
	}

	existsOut, err := p.runPSQL(ctx, "postgres", fmt.Sprintf("SELECT 1 FROM pg_database WHERE datname = '%s'", tpl))
	if err != nil {
		return fmt.Errorf("pg-template: checking template db %s: %w", tpl, err)
	}
	tplExists := strings.TrimSpace(existsOut) == "1"

	// Check whether migrations changed since template was last built.
	migDir := p.cfg.String("migrations_dir", "")
	migrateCmd := p.cfg.String("migrate_cmd", "")
	needRefresh := !tplExists
	var curHash string

	if migDir != "" {
		if h, hashErr := HashDirectory(migDir); hashErr == nil {
			curHash = h
			if p.readCachedHash(tpl) != curHash {
				needRefresh = true
			}
		}
	}

	if !needRefresh {
		return nil
	}

	// Rebuild template database cleanly and apply migrations if configured.
	if tplExists {
		if _, err := p.runPSQL(ctx, "postgres", fmt.Sprintf("DROP DATABASE IF EXISTS %s WITH (FORCE)", tpl)); err != nil {
			return fmt.Errorf("pg-template: dropping stale template %s: %w", tpl, err)
		}
	}
	if _, err := p.runPSQL(ctx, "postgres", "CREATE DATABASE "+tpl); err != nil {
		return fmt.Errorf("pg-template: creating template %s: %w", tpl, err)
	}

	if migrateCmd != "" {
		fn := p.execFn
		if fn == nil {
			fn = defaultPluginExec
		}
		dsn := p.buildDSN(tpl)
		if _, err := fn(ctx, "", []string{"DATABASE_URL=" + dsn, "PGDATABASE=" + tpl}, "/bin/sh", "-c", migrateCmd); err != nil {
			return fmt.Errorf("pg-template: migrating template %s: %w", tpl, err)
		}
	}

	if curHash != "" {
		p.writeCachedHash(tpl, curHash)
	}
	return nil
}

// Provision clones the pre-migrated template database using CREATE DATABASE ... STRATEGY = FILE_COPY.
func (p *PGTemplatePlugin) Provision(ctx context.Context, wt WorktreeRef) (ProvisionResult, error) {
	tpl := p.templateDB()
	if err := ValidateIdentifier(tpl); err != nil {
		return ProvisionResult{}, err
	}
	db, err := p.dbName(wt)
	if err != nil {
		return ProvisionResult{}, err
	}

	existsOut, err := p.runPSQL(ctx, "postgres", fmt.Sprintf("SELECT 1 FROM pg_database WHERE datname = '%s'", db))
	if err != nil {
		return ProvisionResult{}, fmt.Errorf("pg-template: checking %s: %w", db, err)
	}

	detail := "reused existing database " + db
	if strings.TrimSpace(existsOut) != "1" {
		// Terminate idle connections to template DB so FILE_COPY clone never blocks.
		terminateSQL := fmt.Sprintf(
			"SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '%s' AND pid <> pg_backend_pid()",
			tpl,
		)
		_, _ = p.runPSQL(ctx, "postgres", terminateSQL)

		cloneSQL := fmt.Sprintf("CREATE DATABASE %s TEMPLATE %s STRATEGY = %s", db, tpl, p.strategy())
		if _, cloneErr := p.runPSQL(ctx, "postgres", cloneSQL); cloneErr != nil {
			return ProvisionResult{}, fmt.Errorf("pg-template: cloning %s from %s: %w", db, tpl, cloneErr)
		}
		detail = fmt.Sprintf("cloned %s from %s (%s)", db, tpl, p.strategy())
	}

	env, err := p.Env(ctx, wt)
	if err != nil {
		return ProvisionResult{}, err
	}
	return ProvisionResult{
		Env:      env,
		Metadata: map[string]string{"database": db, "template": tpl},
		Detail:   detail,
	}, nil
}

// Env returns isolated DATABASE_URL and PGDATABASE variables for wt.
// When `env_prefix` is configured (e.g. "ANALYTICS_"), every key is prefixed so
// multi-Postgres repositories can run multiple pg-template plugins without collisions.
func (p *PGTemplatePlugin) Env(_ context.Context, wt WorktreeRef) (map[string]string, error) {
	db, err := p.dbName(wt)
	if err != nil {
		return nil, err
	}
	pfx := p.cfg.String("env_prefix", "")
	return map[string]string{
		pfx + "DATABASE_URL": p.buildDSN(db),
		pfx + "PGHOST":       p.host(),
		pfx + "PGPORT":       strconv.Itoa(p.port()),
		pfx + "PGUSER":       p.user(),
		pfx + "PGDATABASE":   db,
	}, nil
}

// Hibernate is a no-op for Postgres (databases stay warm at ~0 idle RAM on shared instance).
func (p *PGTemplatePlugin) Hibernate(context.Context, WorktreeRef) error { return nil }

// Teardown drops the worktree's isolated database cleanly.
func (p *PGTemplatePlugin) Teardown(ctx context.Context, wt WorktreeRef) error {
	db, err := p.dbName(wt)
	if err != nil {
		return err
	}
	_, err = p.runPSQL(ctx, "postgres", fmt.Sprintf("DROP DATABASE IF EXISTS %s WITH (FORCE)", db))
	return err
}

func (p *PGTemplatePlugin) buildDSN(dbName string) string {
	return fmt.Sprintf("postgresql://%s:%s@%s:%d/%s",
		p.user(), p.password(), p.host(), p.port(), dbName)
}

func (p *PGTemplatePlugin) hashFile(tpl string) string {
	return filepath.Join(p.stateDir, tpl+".sha256")
}

func (p *PGTemplatePlugin) readCachedHash(tpl string) string {
	raw, err := os.ReadFile(p.hashFile(tpl))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func (p *PGTemplatePlugin) writeCachedHash(tpl, hash string) {
	_ = os.MkdirAll(p.stateDir, 0o700)
	_ = os.WriteFile(p.hashFile(tpl), []byte(hash+"\n"), 0o600)
}
