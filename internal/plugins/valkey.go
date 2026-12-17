package plugins

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

// ValkeyPlugin manages 1x shared Valkey/Redis over raw RESP TCP (zero external deps),
// creating key-prefix-scoped ACL users (`~wt_<slug>:*`) per worktree.
type ValkeyPlugin struct {
	cfg PluginConfig
}

// NewValkeyPlugin creates a Valkey/Redis ACL key-prefix isolation StackPlugin.
func NewValkeyPlugin(cfg PluginConfig) *ValkeyPlugin {
	return &ValkeyPlugin{cfg: cfg}
}

func (v *ValkeyPlugin) Name() string   { return "valkey-prefix" }
func (v *ValkeyPlugin) host() string   { return v.cfg.String("host", "127.0.0.1") }
func (v *ValkeyPlugin) port() int      { return v.cfg.Int("port", 6379) }
func (v *ValkeyPlugin) envVar() string { return v.cfg.String("env_var", "VALKEY_KEY_PREFIX") }

func (v *ValkeyPlugin) addr() string {
	return net.JoinHostPort(v.host(), strconv.Itoa(v.port()))
}

func (v *ValkeyPlugin) prefix(wt WorktreeRef) (string, error) {
	slug := wt.Slug
	if slug == "" {
		slug = Slugify(wt.Name)
	}
	ident := "wt_" + slug
	if err := ValidateIdentifier(ident); err != nil {
		return "", err
	}
	return ident, nil
}

func (v *ValkeyPlugin) runRESP(ctx context.Context, args ...string) (string, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", v.addr())
	if err != nil {
		return "", fmt.Errorf("valkey dial %s: %w", v.addr(), err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))

	var b strings.Builder
	fmt.Fprintf(&b, "*%d\r\n", len(args))
	for _, a := range args {
		fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(a), a)
	}
	if _, writeErr := conn.Write([]byte(b.String())); writeErr != nil {
		return "", fmt.Errorf("valkey write: %w", writeErr)
	}

	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return "", fmt.Errorf("valkey read: %w", err)
	}
	line = strings.TrimRight(line, "\r\n")
	if msg, isErr := strings.CutPrefix(line, "-"); isErr {
		return "", fmt.Errorf("valkey error: %s", msg)
	}
	return line, nil
}

// EnsureShared verifies Valkey/Redis responds to PING.
func (v *ValkeyPlugin) EnsureShared(ctx context.Context, cfg PluginConfig) error {
	if cfg != nil {
		v.cfg = cfg
	}
	if _, err := v.runRESP(ctx, "PING"); err != nil {
		return fmt.Errorf("valkey-prefix: shared instance unreachable at %s: %w", v.addr(), err)
	}
	return nil
}

// Provision registers a prefix-scoped ACL user (`~wt_<slug>:*`) for wt.
func (v *ValkeyPlugin) Provision(ctx context.Context, wt WorktreeRef) (ProvisionResult, error) {
	ident, err := v.prefix(wt)
	if err != nil {
		return ProvisionResult{}, err
	}

	// ACL SETUSER wt_<slug> on nopass ~wt_<slug>:* +@all
	if _, aclErr := v.runRESP(ctx, "ACL", "SETUSER", ident, "on", "nopass", "~"+ident+":*", "+@all"); aclErr != nil {
		return ProvisionResult{}, fmt.Errorf("valkey-prefix: ACL SETUSER %s: %w", ident, aclErr)
	}

	env, err := v.Env(ctx, wt)
	if err != nil {
		return ProvisionResult{}, err
	}
	return ProvisionResult{
		Env:      env,
		Metadata: map[string]string{"acl_user": ident, "key_prefix": ident + ":"},
		Detail:   fmt.Sprintf("configured Valkey ACL user %s (~%s:*)", ident, ident),
	}, nil
}

// Env returns isolated Valkey/Redis prefix and user env vars.
// Supports optional `env_prefix` for repositories running multiple Valkey/Redis instances.
func (v *ValkeyPlugin) Env(_ context.Context, wt WorktreeRef) (map[string]string, error) {
	ident, err := v.prefix(wt)
	if err != nil {
		return nil, err
	}
	pfx := v.cfg.String("env_prefix", "")
	envVar := v.envVar()
	if pfx != "" && !strings.HasPrefix(envVar, pfx) {
		envVar = pfx + envVar
	}
	return map[string]string{
		envVar:               ident + ":",
		pfx + "VALKEY_HOST":  v.host(),
		pfx + "VALKEY_PORT":  strconv.Itoa(v.port()),
		pfx + "VALKEY_USER":  ident,
		pfx + "REDIS_PREFIX": ident + ":",
	}, nil
}

func (v *ValkeyPlugin) Hibernate(context.Context, WorktreeRef) error { return nil }

// Teardown revokes the worktree's ACL user.
func (v *ValkeyPlugin) Teardown(ctx context.Context, wt WorktreeRef) error {
	ident, err := v.prefix(wt)
	if err != nil {
		return err
	}
	_, err = v.runRESP(ctx, "ACL", "DELUSER", ident)
	return err
}
