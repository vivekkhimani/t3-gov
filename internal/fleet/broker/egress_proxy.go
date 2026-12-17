package broker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// HostRule maps an allowlisted upstream host to a real secret injected only when
// requests are routed to that exact host.
type HostRule struct {
	AllowedHost    string // exact lowercase host, e.g., "registry.npmjs.org" or "api.openai.com"
	UpstreamScheme string // optional scheme for reverse-proxy mode (defaults to "https")
	UpstreamAddr   string // optional explicit host:port override (defaults to AllowedHost)
	ServicePrefix  string // optional loopback reverse-proxy prefix, e.g., "openai" -> http://127.0.0.1:PORT/_svc/openai
	BaseURLEnvVar  string // optional env var set to the loopback reverse-proxy URL, e.g., "OPENAI_BASE_URL"
	EnvVar         string // env var exported to agent shells with a dummy placeholder, e.g., "PRIVATE_REGISTRY_TOKEN"
	HeaderName     string // outbound HTTP header, defaults to "Authorization"
	HeaderPrefix   string // optional prefix, e.g., "Bearer "
	RealSecret     string // real credential kept strictly in host process memory
}

// EgressProxyConfig configures the host-level credential-brokering forward proxy.
type EgressProxyConfig struct {
	ListenAddr        string // defaults to "127.0.0.1:0" (loopback-only)
	Rules             []HostRule
	DenyUnlistedHosts bool              // when true (default recommended), non-allowlisted hosts get 403
	UpstreamTransport http.RoundTripper // optional override for tests
}

// EgressProxy is a host-level loopback HTTP forward proxy that substitutes dummy
// placeholder tokens for real secrets ONLY on explicitly allowlisted upstream hosts.
// Agent shells receive dummy placeholders + HTTP_PROXY/HTTPS_PROXY and never hold
// real secrets in env or ~/.npmrc.
type EgressProxy struct {
	cfg            EgressProxyConfig
	rulesByHost    map[string][]HostRule
	rulesByService map[string]HostRule
	transport      http.RoundTripper

	mu           sync.RWMutex
	placeholders map[string]string // placeholder -> allowedHost (for scrubbing)
	ln           net.Listener
	srv          *http.Server
	addr         string
}

// NewEgressProxy validates rules and constructs an EgressProxy.
func NewEgressProxy(cfg EgressProxyConfig) (*EgressProxy, error) {
	if strings.TrimSpace(cfg.ListenAddr) == "" {
		cfg.ListenAddr = "127.0.0.1:0"
	}
	byHost := make(map[string][]HostRule, len(cfg.Rules))
	byService := make(map[string]HostRule)
	for _, r := range cfg.Rules {
		host := strings.ToLower(strings.TrimSpace(r.AllowedHost))
		if host == "" {
			return nil, errors.New("egress proxy: rule missing allowed_host")
		}
		if strings.TrimSpace(r.EnvVar) == "" {
			return nil, fmt.Errorf("egress proxy: rule for %s missing env_var", host)
		}
		if r.RealSecret == "" {
			return nil, fmt.Errorf("egress proxy: rule for %s missing real_secret", host)
		}
		if strings.TrimSpace(r.HeaderName) == "" {
			r.HeaderName = "Authorization"
		}
		if strings.TrimSpace(r.UpstreamScheme) == "" {
			r.UpstreamScheme = "https"
		}
		r.AllowedHost = host
		byHost[host] = append(byHost[host], r)
		if svc := strings.ToLower(strings.Trim(strings.TrimSpace(r.ServicePrefix), "/")); svc != "" {
			r.ServicePrefix = svc
			byService[svc] = r
		}
	}
	tr := cfg.UpstreamTransport
	if tr == nil {
		tr = &http.Transport{
			DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		}
	}

	return &EgressProxy{
		cfg:            cfg,
		rulesByHost:    byHost,
		rulesByService: byService,
		transport:      tr,
		placeholders:   make(map[string]string),
	}, nil
}

// Start binds the loopback listener and serves proxy requests until Close is called.
func (p *EgressProxy) Start(ctx context.Context) error {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", p.cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("egress proxy: listen %s: %w", p.cfg.ListenAddr, err)
	}
	srv := &http.Server{
		Handler:           p,
		ReadHeaderTimeout: 10 * time.Second,
	}

	p.mu.Lock()
	p.ln = ln
	p.srv = srv
	p.addr = ln.Addr().String()
	p.mu.Unlock()

	go func() {
		_ = srv.Serve(ln)
	}()
	return nil
}

// Addr returns the bound "host:port" address after Start.
func (p *EgressProxy) Addr() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.addr
}

// URL returns the http://host:port proxy URL.
func (p *EgressProxy) URL() string {
	addr := p.Addr()
	if addr == "" {
		return ""
	}
	return "http://" + addr
}

// Close gracefully shuts down the proxy server.
func (p *EgressProxy) Close(ctx context.Context) error {
	p.mu.RLock()
	srv := p.srv
	p.mu.RUnlock()
	if srv == nil {
		return nil
	}
	return srv.Shutdown(ctx)
}

// EgressProxyEnv implements Contract 5's EgressProxyEnv verb. It returns dummy
// placeholder values for every configured secret plus HTTP_PROXY/HTTPS_PROXY pointing
// to this host proxy. Real secrets NEVER appear in the returned map.
func (p *EgressProxy) EgressProxyEnv(_ context.Context, wt WorktreeRef) (map[string]string, error) {
	proxyURL := p.URL()
	if proxyURL == "" {
		return nil, errors.New("egress proxy: not started")
	}

	env := map[string]string{
		"HTTP_PROXY":  proxyURL,
		"HTTPS_PROXY": proxyURL,
		"NO_PROXY":    "localhost,127.0.0.1,.localhost",
	}

	slug := strings.TrimSpace(wt.Slug)
	if slug == "" {
		slug = "default"
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	for host, rules := range p.rulesByHost {
		for _, r := range rules {
			placeholder := deterministicPlaceholder(slug, r.EnvVar, host)
			env[r.EnvVar] = placeholder
			p.placeholders[placeholder] = host
			if r.ServicePrefix != "" && r.BaseURLEnvVar != "" {
				env[r.BaseURLEnvVar] = proxyURL + "/_svc/" + r.ServicePrefix
			}
		}
	}
	return env, nil
}

// ServeHTTP handles both zero-cert loopback service-prefix reverse-proxy requests
// (`/_svc/<service>/...` -> `https://<allowed_host>/...`) and standard HTTP forward-proxy
// requests, injecting real credentials strictly for explicitly allowlisted hosts.
func (p *EgressProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		// Plain CONNECT tunneling cannot inspect/inject headers without TLS MITM;
		// callers targeting HTTPS services should use zero-cert `/_svc/<service>` base URLs.
		http.Error(w, "CONNECT tunneling disabled; use /_svc/<service> loopback base URLs", http.StatusMethodNotAllowed)
		return
	}

	if rest, ok := strings.CutPrefix(r.URL.Path, "/_svc/"); ok && !r.URL.IsAbs() {
		p.serveServiceReverseProxy(w, r, rest)
		return
	}

	targetURL, err := resolveForwardURL(r)
	if err != nil {
		http.Error(w, "invalid proxy target URL", http.StatusBadRequest)
		return
	}
	targetHost := strings.ToLower(targetURL.Hostname())
	rules, allowed := p.rulesByHost[targetHost]
	if !allowed && p.cfg.DenyUnlistedHosts {
		http.Error(w, fmt.Sprintf("egress host %q not in allowlist", targetHost), http.StatusForbidden)
		return
	}

	outReq := r.Clone(r.Context())
	outReq.URL = targetURL
	outReq.Host = targetURL.Host
	outReq.RequestURI = ""
	stripHopByHopHeaders(outReq.Header)

	if allowed {
		p.injectSecrets(outReq.Header, rules)
	} else {
		// Even in non-strict passthrough mode, scrub any placeholder tokens and
		// never inject real credentials for non-allowlisted hosts.
		p.scrubPlaceholders(outReq.Header)
	}

	// Use RoundTrip directly (not http.Client.Do) so 3xx redirects are returned to
	// the client rather than automatically replaying injected headers to a 3rd host!
	resp, err := p.transport.RoundTrip(outReq)
	if err != nil {
		http.Error(w, "upstream egress request failed", http.StatusBadGateway)
		return
	}
	defer func() { _ = resp.Body.Close() }()

	copyHeaders(w.Header(), resp.Header)
	stripHopByHopHeaders(w.Header())
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (p *EgressProxy) serveServiceReverseProxy(w http.ResponseWriter, r *http.Request, rest string) {
	svc, tail, _ := strings.Cut(rest, "/")
	rule, ok := p.rulesByService[strings.ToLower(svc)]
	if !ok {
		http.Error(w, fmt.Sprintf("unknown egress service %q", svc), http.StatusNotFound)
		return
	}
	targetHost := rule.UpstreamAddr
	if targetHost == "" {
		targetHost = rule.AllowedHost
	}
	targetURL := &url.URL{
		Scheme:   rule.UpstreamScheme,
		Host:     targetHost,
		Path:     "/" + tail,
		RawQuery: r.URL.RawQuery,
	}

	outReq := r.Clone(r.Context())
	outReq.URL = targetURL
	outReq.Host = targetURL.Host
	outReq.RequestURI = ""
	stripHopByHopHeaders(outReq.Header)
	p.injectSecrets(outReq.Header, []HostRule{rule})

	resp, err := p.transport.RoundTrip(outReq)
	if err != nil {
		http.Error(w, "upstream service egress request failed", http.StatusBadGateway)
		return
	}
	defer func() { _ = resp.Body.Close() }()

	copyHeaders(w.Header(), resp.Header)
	stripHopByHopHeaders(w.Header())
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (p *EgressProxy) injectSecrets(h http.Header, rules []HostRule) {
	p.mu.RLock()
	placeholders := make(map[string]string, len(p.placeholders))
	maps.Copy(placeholders, p.placeholders)
	p.mu.RUnlock()

	for _, r := range rules {
		cur := h.Get(r.HeaderName)
		replaced := false
		for ph := range placeholders {
			if strings.Contains(cur, ph) {
				h.Set(r.HeaderName, strings.ReplaceAll(cur, ph, r.RealSecret))
				replaced = true
				break
			}
		}
		if !replaced && cur == "" {
			h.Set(r.HeaderName, r.HeaderPrefix+r.RealSecret)
		}
	}
}

func (p *EgressProxy) scrubPlaceholders(h http.Header) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	for name, vals := range h {
		for _, v := range vals {
			for ph := range p.placeholders {
				if strings.Contains(v, ph) {
					h.Del(name)
					break
				}
			}
		}
	}
}

func deterministicPlaceholder(slug, envVar, host string) string {
	sum := sha256.Sum256([]byte(slug + "|" + envVar + "|" + host))
	return "t3gov_placeholder_" + hex.EncodeToString(sum[:8])
}

func resolveForwardURL(r *http.Request) (*url.URL, error) {
	u := *r.URL
	if u.Scheme == "" {
		u.Scheme = "http"
	}
	if u.Host == "" {
		u.Host = r.Host
	}
	if u.Host == "" {
		return nil, errors.New("missing target host")
	}
	return &u, nil
}

var hopByHopHeaders = []string{
	"Connection",
	"Keep-Alive",
	"Proxy-Authenticate",
	"Proxy-Authorization",
	"Proxy-Connection",
	"Te",
	"Trailers",
	"Transfer-Encoding",
	"Upgrade",
}

func stripHopByHopHeaders(h http.Header) {
	for _, k := range hopByHopHeaders {
		h.Del(k)
	}
}

func copyHeaders(dst, src http.Header) {
	for k, vals := range src {
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}
