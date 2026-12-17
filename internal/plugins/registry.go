// Package plugins implements Contract 3 (StackPlugin): composable per-worktree
// data-plane and dependency-isolation plugins driven declaratively by gov.toml,
// plus external `exec:` plugins speaking JSON over stdin/stdout.
package plugins

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// WorktreeRef identifies one checked-out git worktree being provisioned or torn down.
type WorktreeRef struct {
	Owner     string `json:"owner,omitempty"`
	Repo      string `json:"repo"`
	Name      string `json:"name"`
	Slug      string `json:"slug"` // safe lowercase identifier [a-z0-9_], max 32 chars
	Root      string `json:"root"`
	Branch    string `json:"branch,omitempty"`
	PortBlock int    `json:"port_block"` // deterministic offset (0, 1, 2, ...) for port allocation
}

// PluginConfig holds raw key-value configuration from a `[plugins.<name>]` block in gov.toml.
type PluginConfig map[string]any

// String returns a string config field or fallback.
func (c PluginConfig) String(key, fallback string) string {
	if c == nil {
		return fallback
	}
	if v, ok := c[key].(string); ok && v != "" {
		return v
	}
	return fallback
}

// Int returns an int config field (handling int64 from TOML decoding) or fallback.
func (c PluginConfig) Int(key string, fallback int) int {
	if c == nil {
		return fallback
	}
	switch v := c[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	default:
		return fallback
	}
}

// Bool returns a bool config field or fallback.
func (c PluginConfig) Bool(key string, fallback bool) bool {
	if c == nil {
		return fallback
	}
	if v, ok := c[key].(bool); ok {
		return v
	}
	return fallback
}

// StringSlice returns a string slice config field.
func (c PluginConfig) StringSlice(key string) []string {
	if c == nil {
		return nil
	}
	switch v := c[key].(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

// StringIntMap returns a map[string]int config field (e.g. ports = { frontend = 13000 }).
func (c PluginConfig) StringIntMap(key string) map[string]int {
	if c == nil {
		return nil
	}
	raw, ok := c[key].(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]int, len(raw))
	for k, v := range raw {
		switch n := v.(type) {
		case int:
			out[k] = n
		case int64:
			out[k] = int(n)
		case float64:
			out[k] = int(n)
		}
	}
	return out
}

// StringMap returns a map[string]string config field (e.g. env_map = { POSTGRES_DB = "PGDATABASE" }).
func (c PluginConfig) StringMap(key string) map[string]string {
	if c == nil {
		return nil
	}
	switch raw := c[key].(type) {
	case map[string]string:
		if len(raw) == 0 {
			return nil
		}
		return maps.Clone(raw)
	case map[string]any:
		if len(raw) == 0 {
			return nil
		}
		out := make(map[string]string, len(raw))
		for k, v := range raw {
			if s, ok := v.(string); ok {
				out[k] = s
			}
		}
		return out
	default:
		return nil
	}
}

// ProvisionResult describes artifacts and env vars produced by a plugin's Provision call.
type ProvisionResult struct {
	Env      map[string]string `json:"env,omitempty"`
	Metadata map[string]string `json:"metadata,omitempty"`
	Detail   string            `json:"detail,omitempty"`
}

// StackPlugin is Contract 3 from docs/architecture.md (5 verbs + Name).
type StackPlugin interface {
	Name() string
	EnsureShared(ctx context.Context, cfg PluginConfig) error
	Provision(ctx context.Context, wt WorktreeRef) (ProvisionResult, error)
	Env(ctx context.Context, wt WorktreeRef) (map[string]string, error)
	Hibernate(ctx context.Context, wt WorktreeRef) error
	Teardown(ctx context.Context, wt WorktreeRef) error
}

// Registry resolves built-in Go plugins and external `exec:` plugins.
type Registry struct {
	factories map[string]func(PluginConfig) StackPlugin
}

// NewDefaultRegistry returns a Registry wired with all built-in StackPlugins.
func NewDefaultRegistry() *Registry {
	r := &Registry{
		factories: make(map[string]func(PluginConfig) StackPlugin),
	}
	r.Register("compose-shared", func(cfg PluginConfig) StackPlugin { return NewComposeSharedPlugin(cfg) })
	r.Register("pg-template", func(cfg PluginConfig) StackPlugin { return NewPGTemplatePlugin(cfg) })
	r.Register("clickhouse-db", func(cfg PluginConfig) StackPlugin { return NewClickHousePlugin(cfg) })
	r.Register("valkey-prefix", func(cfg PluginConfig) StackPlugin { return NewValkeyPlugin(cfg) })
	r.Register("cow-dir", func(cfg PluginConfig) StackPlugin { return NewCowDirPlugin(cfg, nil) })
	r.Register("local-proxy", func(cfg PluginConfig) StackPlugin { return NewLocalProxyPlugin(cfg) })
	return r
}

// Register adds a built-in plugin factory by name.
func (r *Registry) Register(name string, factory func(PluginConfig) StackPlugin) {
	r.factories[name] = factory
}

// Resolve instantiates plugins in deterministic execution order (`compose-shared` first
// so shared containers are up before DB plugins run).
func (r *Registry) Resolve(pluginBlocks map[string]any) ([]StackPlugin, []PluginConfig, error) {
	names := make([]string, 0, len(pluginBlocks))
	for name := range pluginBlocks {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		// compose-shared always runs first so shared data-plane services exist.
		iType := pluginTypeForBlock(names[i], pluginBlocks[names[i]])
		jType := pluginTypeForBlock(names[j], pluginBlocks[names[j]])
		if iType == "compose-shared" && jType != "compose-shared" {
			return true
		}
		if jType == "compose-shared" && iType != "compose-shared" {
			return false
		}
		return names[i] < names[j]
	})

	var (
		list []StackPlugin
		cfgs []PluginConfig
	)
	for _, name := range names {
		rawCfg, ok := pluginBlocks[name].(map[string]any)
		if !ok {
			continue
		}
		cfg := PluginConfig(rawCfg)

		if execPath := cfg.String("exec", ""); execPath != "" {
			list = append(list, NewExecPlugin(name, execPath, cfg))
			cfgs = append(cfgs, cfg)
			continue
		}
		if execPath, ok := strings.CutPrefix(name, "exec:"); ok {
			list = append(list, NewExecPlugin(name, execPath, cfg))
			cfgs = append(cfgs, cfg)
			continue
		}
		// Allow multiple named instances of any built-in plugin via `type = "pg-template"`, etc.
		pluginType := cfg.String("type", name)
		factory, exists := r.factories[pluginType]
		if !exists {
			return nil, nil, fmt.Errorf("unknown stack plugin %q (type=%q not built-in and no `exec` command configured)", name, pluginType)
		}
		list = append(list, factory(cfg))
		cfgs = append(cfgs, cfg)
	}
	return list, cfgs, nil
}

func pluginTypeForBlock(name string, raw any) string {
	if m, ok := raw.(map[string]any); ok {
		if t := PluginConfig(m).String("type", ""); t != "" {
			return t
		}
	}
	return name
}

// ExecPlugin wraps any external executable speaking Contract 3 JSON over stdin/stdout.
type ExecPlugin struct {
	name     string
	execPath string
	cfg      PluginConfig
}

// NewExecPlugin creates an external executable StackPlugin wrapper.
func NewExecPlugin(name, execPath string, cfg PluginConfig) *ExecPlugin {
	return &ExecPlugin{name: name, execPath: execPath, cfg: cfg}
}

func (e *ExecPlugin) Name() string { return e.name }

type execRequest struct {
	Verb     string       `json:"verb"`
	Config   PluginConfig `json:"config,omitempty"`
	Worktree *WorktreeRef `json:"worktree,omitempty"`
}

type execResponse struct {
	OK       bool              `json:"ok"`
	Error    string            `json:"error,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
	Metadata map[string]string `json:"metadata,omitempty"`
	Detail   string            `json:"detail,omitempty"`
}

func (e *ExecPlugin) invoke(ctx context.Context, req execRequest) (execResponse, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return execResponse{}, fmt.Errorf("exec plugin %s: marshal: %w", e.name, err)
	}
	cmd := exec.CommandContext(ctx, e.execPath)
	cmd.Stdin = bytes.NewReader(payload)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return execResponse{}, fmt.Errorf("exec plugin %s (%s): %w: %s", e.name, req.Verb, err, strings.TrimSpace(stderr.String()))
	}
	var resp execResponse
	if len(bytes.TrimSpace(stdout.Bytes())) == 0 {
		return execResponse{OK: true}, nil
	}
	if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
		return execResponse{}, fmt.Errorf("exec plugin %s (%s): invalid json response: %w", e.name, req.Verb, err)
	}
	if !resp.OK && resp.Error != "" {
		return resp, fmt.Errorf("exec plugin %s (%s): %s", e.name, req.Verb, resp.Error)
	}
	return resp, nil
}

func (e *ExecPlugin) EnsureShared(ctx context.Context, cfg PluginConfig) error {
	_, err := e.invoke(ctx, execRequest{Verb: "ensure_shared", Config: cfg})
	return err
}

func (e *ExecPlugin) Provision(ctx context.Context, wt WorktreeRef) (ProvisionResult, error) {
	resp, err := e.invoke(ctx, execRequest{Verb: "provision", Config: e.cfg, Worktree: &wt})
	if err != nil {
		return ProvisionResult{}, err
	}
	return ProvisionResult{Env: resp.Env, Metadata: resp.Metadata, Detail: resp.Detail}, nil
}

func (e *ExecPlugin) Env(ctx context.Context, wt WorktreeRef) (map[string]string, error) {
	resp, err := e.invoke(ctx, execRequest{Verb: "env", Config: e.cfg, Worktree: &wt})
	if err != nil {
		return nil, err
	}
	return resp.Env, nil
}

func (e *ExecPlugin) Hibernate(ctx context.Context, wt WorktreeRef) error {
	_, err := e.invoke(ctx, execRequest{Verb: "hibernate", Config: e.cfg, Worktree: &wt})
	return err
}

func (e *ExecPlugin) Teardown(ctx context.Context, wt WorktreeRef) error {
	_, err := e.invoke(ctx, execRequest{Verb: "teardown", Config: e.cfg, Worktree: &wt})
	return err
}

var (
	nonAlnumRe  = regexp.MustCompile(`[^a-z0-9]+`)
	validIdentR = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)
)

// Slugify produces a deterministic, SQL- and ACL-safe lowercase identifier
// (`[a-z][a-z0-9_]*`, max 32 chars) with a short hash suffix when truncated.
func Slugify(name string) string {
	low := strings.ToLower(strings.TrimSpace(name))
	clean := strings.Trim(nonAlnumRe.ReplaceAllString(low, "_"), "_")
	if clean == "" {
		clean = "wt"
	}
	if clean[0] >= '0' && clean[0] <= '9' {
		clean = "w_" + clean
	}
	if len(clean) <= 32 {
		return clean
	}
	sum := sha256.Sum256([]byte(name))
	suffix := hex.EncodeToString(sum[:3]) // 6 hex chars
	return strings.TrimRight(clean[:25], "_") + "_" + suffix
}

// ValidateIdentifier ensures a SQL/ACL database or role identifier contains only
// safe ASCII characters (`^[a-z][a-z0-9_]{0,62}$`) to eliminate injection risk.
func ValidateIdentifier(ident string) error {
	if !validIdentR.MatchString(ident) {
		return fmt.Errorf("unsafe identifier %q: must match ^[a-z][a-z0-9_]{0,62}$", ident)
	}
	return nil
}

// HashDirectory computes a deterministic SHA-256 over all filenames and contents under dir.
func HashDirectory(dir string) (string, error) {
	if dir == "" {
		return "", errors.New("empty directory")
	}
	var files []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "__pycache__" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		files = append(files, path)
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(files)

	h := sha256.New()
	for _, f := range files {
		rel, _ := filepath.Rel(dir, f)
		_, _ = h.Write([]byte(rel))
		_, _ = h.Write([]byte{0})
		//nolint:gosec // walking user-configured migrations_dir inside repo
		data, readErr := os.ReadFile(f)
		if readErr != nil {
			return "", readErr
		}
		_, _ = h.Write(data)
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16], nil
}
