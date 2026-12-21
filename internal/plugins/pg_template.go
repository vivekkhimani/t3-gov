package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
		return string(out), fmt.Errorf("running %s: %w (%s)", name, err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// PGTemplatePlugin prepares versioned templates and clones checkout databases.
type PGTemplatePlugin struct {
	cfg      PluginConfig
	execFn   cmdExecFunc
	prepared string
}

// NewPGTemplatePlugin creates a Postgres template-cloning StackPlugin.
func NewPGTemplatePlugin(cfg PluginConfig) *PGTemplatePlugin {
	return &PGTemplatePlugin{
		cfg:    cfg,
		execFn: defaultPluginExec,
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
		return fn(ctx, "", env, "docker", "exec", "-e", "PGPASSWORD", container,
			"psql", "-U", p.user(), "-d", dbName, "-v", "ON_ERROR_STOP=1", "-tAc", sql)
	}
	return fn(ctx, "", env, resolvePSQLBin(),
		"-h", p.host(),
		"-p", strconv.Itoa(p.port()),
		"-U", p.user(),
		"-d", dbName,
		"-v", "ON_ERROR_STOP=1",
		"-tAc", sql)
}

// resolvePSQLBin returns "psql" when available on PATH, or falls back to standard
// macOS Homebrew keg-only libpq paths so macOS users do not hit "not found in $PATH".
func resolvePSQLBin() string {
	if _, err := exec.LookPath("psql"); err == nil {
		return "psql"
	}
	for _, candidate := range []string{
		"/opt/homebrew/opt/libpq/bin/psql",
		"/usr/local/opt/libpq/bin/psql",
	} {
		if fi, err := os.Stat(candidate); err == nil && !fi.IsDir() {
			return candidate
		}
	}
	return "psql"
}

// databaseMarker distinguishes an absent database from an unmarked one.
func (p *PGTemplatePlugin) databaseMarker(ctx context.Context, db string) (string, error) {
	out, err := p.runPSQL(ctx, "postgres", fmt.Sprintf("SELECT COALESCE(shobj_description(oid, 'pg_database'), 'unmarked') FROM pg_database WHERE datname = '%s'", db))
	return strings.TrimSpace(out), err
}

// EnsureShared builds an immutable template for each migration revision.
// Never replace a database or terminate a client's session to refresh it.
func (p *PGTemplatePlugin) EnsureShared(ctx context.Context, cfg PluginConfig) error {
	if cfg != nil {
		p.cfg = cfg
	}
	p.prepared = ""
	base := p.templateDB()
	if err := ValidateIdentifier(base); err != nil {
		return err
	}
	root := p.cfg.String("_repo_root", "")
	cmd := p.cfg.String("migrate_cmd", "")
	var revision string
	if dir := p.cfg.String("migrations_dir", ""); dir != "" {
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(root, dir)
		}
		hash, err := HashDirectory(dir)
		if err != nil {
			return fmt.Errorf("hash migrations: %w", err)
		}
		revision = hash
	}
	digest := sha256.Sum256([]byte(base + "\x00" + revision + "\x00" + cmd))
	tpl := fmt.Sprintf("%s_%x", base[:min(42, len(base))], digest[:10])
	marker := fmt.Sprintf("gov-template-%x", digest)
	store, err := DefaultWorktreeStateStore()
	if err != nil {
		return err
	}
	lock, err := store.Lock("postgres:" + tpl)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	current, err := p.databaseMarker(ctx, tpl)
	if err != nil {
		return err
	}
	switch current {
	case marker:
	case "":
		if _, err := p.runPSQL(ctx, "postgres", "CREATE DATABASE "+tpl); err != nil {
			return err
		}
		if cmd != "" {
			fn := p.execFn
			if fn == nil {
				fn = defaultPluginExec
			}
			if _, err := fn(ctx, root, []string{"DATABASE_URL=" + p.buildDSN(tpl), "PGDATABASE=" + tpl}, "/bin/sh", "-c", cmd); err != nil {
				return fmt.Errorf("migration failed, inspect unfinished template %s: %w", tpl, err)
			}
		}
		if _, err := p.runPSQL(ctx, "postgres", fmt.Sprintf("COMMENT ON DATABASE %s IS '%s'", tpl, marker)); err != nil {
			return err
		}
	default:
		return fmt.Errorf("refusing to use unverified template %s", tpl)
	}
	p.prepared = tpl
	return nil
}

func checkoutMarker(wt WorktreeRef) (string, error) {
	id, err := hex.DecodeString(wt.Owner)
	if err != nil || len(id) != 12 {
		return "", errors.New("invalid checkout owner")
	}
	return "gov-checkout-" + wt.Owner, nil
}

// Provision clones the pre-migrated template database using CREATE DATABASE ... STRATEGY = FILE_COPY.
func (p *PGTemplatePlugin) Provision(ctx context.Context, wt WorktreeRef) (ProvisionResult, error) {
	tpl := p.prepared
	if tpl == "" {
		return ProvisionResult{}, errors.New("template is not ready")
	}
	db, err := p.dbName(wt)
	if err != nil {
		return ProvisionResult{}, err
	}
	marker, err := checkoutMarker(wt)
	if err != nil {
		return ProvisionResult{}, err
	}
	existing, err := p.databaseMarker(ctx, db)
	if err != nil {
		return ProvisionResult{}, err
	}
	detail := "reused existing database " + db
	switch existing {
	case marker:
	case "":
		sql := fmt.Sprintf("CREATE DATABASE %s TEMPLATE %s STRATEGY = %s", db, tpl, p.strategy())
		if _, err = p.runPSQL(ctx, "postgres", sql); err != nil {
			return ProvisionResult{}, fmt.Errorf("clone %s: %w", db, err)
		}
		if _, err = p.runPSQL(ctx, "postgres", fmt.Sprintf("COMMENT ON DATABASE %s IS '%s'", db, marker)); err != nil {
			return ProvisionResult{}, err
		}
		detail = fmt.Sprintf("cloned %s from %s (%s)", db, tpl, p.strategy())
	default:
		return ProvisionResult{}, fmt.Errorf("refusing to adopt database %s: ownership mismatch", db)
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
	marker, err := checkoutMarker(wt)
	if err != nil {
		return err
	}
	current, err := p.databaseMarker(ctx, db)
	if err != nil || current == "" {
		return err
	}
	if current != marker {
		return fmt.Errorf("refusing to drop database %s: ownership mismatch", db)
	}
	_, err = p.runPSQL(ctx, "postgres", "DROP DATABASE "+db)
	return err
}

func (p *PGTemplatePlugin) buildDSN(dbName string) string {
	return fmt.Sprintf("postgresql://%s:%s@%s:%d/%s",
		p.user(), p.password(), p.host(), p.port(), dbName)
}
