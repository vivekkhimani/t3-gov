package plugins

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vivekkhimani/t3-gov/internal/core"
)

// ProxyRoute binds a `<slug>.<domain>` virtual host to a dynamic local backend port
// and optional Hibernator key for transparent wake-on-hit.
type ProxyRoute struct {
	Host          string    `json:"host"`        // e.g. "wt-a.app.localhost"
	TargetAddr    string    `json:"target_addr"` // e.g. "127.0.0.1:13001"
	HibernatorKey string    `json:"hibernator_key,omitempty"`
	LastHit       time.Time `json:"last_hit"`
}

// LocalProxy is an embedded lightweight HTTP reverse proxy routing
// `http://<slug>.<app>.localhost` to each worktree's collision-free dynamic port,
// transparently waking hibernated dev servers on first incoming request.
type LocalProxy struct {
	mu         sync.RWMutex
	routes     map[string]*ProxyRoute
	hibernator *core.Hibernator
	server     *http.Server
	ln         net.Listener
}

// NewLocalProxy creates an embedded LocalProxy wired to an optional Hibernator.
func NewLocalProxy(hibernator *core.Hibernator) *LocalProxy {
	p := &LocalProxy{
		routes:     make(map[string]*ProxyRoute),
		hibernator: hibernator,
	}
	p.server = &http.Server{
		Handler:           p,
		ReadHeaderTimeout: 10 * time.Second,
	}
	return p
}

// RegisterRoute adds or updates a host -> target mapping.
func (p *LocalProxy) RegisterRoute(route ProxyRoute) {
	hostKey := normalizeHost(route.Host)
	p.mu.Lock()
	r := route
	r.Host = hostKey
	p.routes[hostKey] = &r
	p.mu.Unlock()
}

// RemoveRoute deletes a host route.
func (p *LocalProxy) RemoveRoute(host string) {
	p.mu.Lock()
	delete(p.routes, normalizeHost(host))
	p.mu.Unlock()
}

// Start binds listenAddr (e.g. "127.0.0.1:0" or "127.0.0.1:18080") and serves requests.
func (p *LocalProxy) Start(ctx context.Context, listenAddr string) (string, error) {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", listenAddr)
	if err != nil {
		return "", fmt.Errorf("local-proxy listen %s: %w", listenAddr, err)
	}
	p.ln = ln
	go func() {
		_ = p.server.Serve(ln)
	}()
	return ln.Addr().String(), nil
}

// Close shuts down the reverse proxy cleanly.
func (p *LocalProxy) Close(ctx context.Context) error {
	if p.server == nil {
		return nil
	}
	return p.server.Shutdown(ctx)
}

// ServeHTTP routes requests by Host header, waking hibernated dev servers transparently.
func (p *LocalProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hostKey := normalizeHost(r.Host)

	p.mu.Lock()
	route, ok := p.routes[hostKey]
	if ok {
		route.LastHit = time.Now()
	}
	var (
		targetAddr string
		hibKey     string
	)
	if ok {
		targetAddr = route.TargetAddr
		hibKey = route.HibernatorKey
	}
	p.mu.Unlock()

	if !ok {
		http.Error(w, fmt.Sprintf("t3-gov local-proxy: no worktree route registered for host %q", hostKey), http.StatusNotFound)
		return
	}

	if p.hibernator != nil && hibKey != "" {
		wokeAddr, err := p.hibernator.EnsureAwake(r.Context(), hibKey)
		if err != nil {
			http.Error(w, fmt.Sprintf("t3-gov local-proxy: waking %s failed: %v", hibKey, err), http.StatusBadGateway)
			return
		}
		if wokeAddr != "" {
			targetAddr = wokeAddr
		}
	}

	targetURL, err := url.Parse("http://" + targetAddr)
	if err != nil {
		http.Error(w, "t3-gov local-proxy: invalid backend address", http.StatusBadGateway)
		return
	}
	rp := httputil.NewSingleHostReverseProxy(targetURL)
	rp.ServeHTTP(w, r)
}

func normalizeHost(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	if host, _, err := net.SplitHostPort(h); err == nil {
		return host
	}
	return h
}

// LocalProxyPlugin is Contract 3's `local-proxy` plugin: allocates deterministic
// collision-free ports from base ports + wt.PortBlock and emits `*.localhost` URLs.
type LocalProxyPlugin struct {
	cfg PluginConfig
}

// NewLocalProxyPlugin creates a local-proxy StackPlugin.
func NewLocalProxyPlugin(cfg PluginConfig) *LocalProxyPlugin {
	return &LocalProxyPlugin{cfg: cfg}
}

func (l *LocalProxyPlugin) Name() string { return "local-proxy" }

func (l *LocalProxyPlugin) EnsureShared(_ context.Context, cfg PluginConfig) error {
	if cfg != nil {
		l.cfg = cfg
	}
	return nil
}

func (l *LocalProxyPlugin) Provision(ctx context.Context, wt WorktreeRef) (ProvisionResult, error) {
	env, err := l.Env(ctx, wt)
	if err != nil {
		return ProvisionResult{}, err
	}
	domain := l.cfg.String("domain", "app.localhost")
	slug := wt.Slug
	if slug == "" {
		slug = Slugify(wt.Name)
	}
	return ProvisionResult{
		Env:      env,
		Metadata: map[string]string{"url": fmt.Sprintf("http://%s.%s", strings.ReplaceAll(slug, "_", "-"), domain)},
		Detail:   fmt.Sprintf("ports allocated (block=%d) -> http://%s.%s", wt.PortBlock, strings.ReplaceAll(slug, "_", "-"), domain),
	}, nil
}

func (l *LocalProxyPlugin) Env(_ context.Context, wt WorktreeRef) (map[string]string, error) {
	ports := l.cfg.StringIntMap("ports")
	domain := l.cfg.String("domain", "app.localhost")
	slug := wt.Slug
	if slug == "" {
		slug = Slugify(wt.Name)
	}
	hostSlug := strings.ReplaceAll(slug, "_", "-")

	env := map[string]string{
		"GOV_LOCAL_HOST": hostSlug + "." + domain,
		"GOV_LOCAL_URL":  "http://" + hostSlug + "." + domain,
	}

	names := make([]string, 0, len(ports))
	for k := range ports {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, name := range names {
		allocated := ports[name] + wt.PortBlock
		envKey := strings.ToUpper(strings.ReplaceAll(name, "-", "_")) + "_PORT"
		env[envKey] = strconv.Itoa(allocated)
	}
	return env, nil
}

func (l *LocalProxyPlugin) Hibernate(context.Context, WorktreeRef) error { return nil }
func (l *LocalProxyPlugin) Teardown(context.Context, WorktreeRef) error  { return nil }
