package broker

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	defaultGitHubAPIBase = "https://api.github.com"
	jwtClockSkew         = 60 * time.Second
	jwtLifetime          = 9 * time.Minute // GitHub App JWT max lifetime is 10m
	tokenRefreshMargin   = 5 * time.Minute
)

// GitHubAppConfig configures 1-hour repo-scoped GitHub App installation token minting.
type GitHubAppConfig struct {
	AppID          string
	InstallationID string
	PrivateKeyPEM  []byte
	APIBaseURL     string            // defaults to https://api.github.com
	Permissions    map[string]string // defaults to contents:write, pull_requests:write
	HTTPClient     *http.Client
	Now            func() time.Time
}

type cachedGitToken struct {
	token     string
	expiresAt time.Time
}

// GitHubAppMinter mints and caches repo-scoped GitHub App installation tokens using
// pure-stdlib RS256 JWT signing.
type GitHubAppMinter struct {
	appID          string
	installationID string
	privateKey     *rsa.PrivateKey
	apiBaseURL     string
	permissions    map[string]string
	client         *http.Client
	now            func() time.Time

	mu    sync.Mutex
	cache map[string]cachedGitToken
}

// NewGitHubAppMinter validates config, parses the RSA private key, and returns a minter.
func NewGitHubAppMinter(cfg GitHubAppConfig) (*GitHubAppMinter, error) {
	if strings.TrimSpace(cfg.AppID) == "" {
		return nil, errors.New("github app: app_id is required")
	}
	if strings.TrimSpace(cfg.InstallationID) == "" {
		return nil, errors.New("github app: installation_id is required")
	}
	key, err := parseRSAPrivateKey(cfg.PrivateKeyPEM)
	if err != nil {
		return nil, fmt.Errorf("github app: parse private key: %w", err)
	}
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.APIBaseURL), "/")
	if baseURL == "" {
		baseURL = defaultGitHubAPIBase
	}
	perms := make(map[string]string, len(cfg.Permissions))
	if len(cfg.Permissions) == 0 {
		perms["contents"] = "write"
		perms["pull_requests"] = "write"
	} else {
		maps.Copy(perms, cfg.Permissions)
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	return &GitHubAppMinter{
		appID:          strings.TrimSpace(cfg.AppID),
		installationID: strings.TrimSpace(cfg.InstallationID),
		privateKey:     key,
		apiBaseURL:     baseURL,
		permissions:    perms,
		client:         client,
		now:            nowFn,
		cache:          make(map[string]cachedGitToken),
	}, nil
}

// MintGitToken returns a cached or freshly minted installation token scoped strictly
// to a single repository (accepts either "owner/repo" or "repo").
func (m *GitHubAppMinter) MintGitToken(ctx context.Context, repo string, ttl time.Duration) (string, error) {
	repoName := normalizeRepoName(repo)
	if repoName == "" {
		return "", errors.New("github app: repo name is required")
	}
	now := m.now()
	minRemaining := tokenRefreshMargin
	if ttl > 0 && ttl < minRemaining {
		minRemaining = ttl
	}

	m.mu.Lock()
	if cached, ok := m.cache[repoName]; ok && cached.expiresAt.Sub(now) > minRemaining {
		tok := cached.token
		m.mu.Unlock()
		return tok, nil
	}
	m.mu.Unlock()

	jwtToken, err := m.signAppJWT(now)
	if err != nil {
		return "", fmt.Errorf("github app: sign jwt: %w", err)
	}

	reqBody := struct {
		Repositories []string          `json:"repositories"`
		Permissions  map[string]string `json:"permissions"`
	}{
		Repositories: []string{repoName},
		Permissions:  m.permissions,
	}
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return "", fmt.Errorf("github app: encode request: %w", err)
	}

	endpoint := fmt.Sprintf("%s/app/installations/%s/access_tokens", m.apiBaseURL, m.installationID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", fmt.Errorf("github app: build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+jwtToken)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "t3-gov-broker/1.0")

	resp, err := m.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("github app: exchange token: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return "", fmt.Errorf("github app: read response: %w", err)
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("github app: token exchange failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", fmt.Errorf("github app: decode response: %w", err)
	}
	if parsed.Token == "" {
		return "", errors.New("github app: empty token in response")
	}
	if parsed.ExpiresAt.IsZero() {
		parsed.ExpiresAt = now.Add(time.Hour)
	}

	m.mu.Lock()
	m.cache[repoName] = cachedGitToken{
		token:     parsed.Token,
		expiresAt: parsed.ExpiresAt,
	}
	m.mu.Unlock()

	return parsed.Token, nil
}

// signAppJWT constructs an RS256-signed JWT compliant with GitHub Apps authentication.
func (m *GitHubAppMinter) signAppJWT(now time.Time) (string, error) {
	headerBytes, err := json.Marshal(map[string]string{
		"alg": "RS256",
		"typ": "JWT",
	})
	if err != nil {
		return "", err
	}
	claimsBytes, err := json.Marshal(map[string]any{
		"iat": now.Add(-jwtClockSkew).Unix(),
		"exp": now.Add(jwtLifetime).Unix(),
		"iss": m.appID,
	})
	if err != nil {
		return "", err
	}

	enc := base64.RawURLEncoding
	signingInput := enc.EncodeToString(headerBytes) + "." + enc.EncodeToString(claimsBytes)
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, m.privateKey, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return signingInput + "." + enc.EncodeToString(sig), nil
}

// FormatGitCredential formats an installation token for a git-credential helper's
// `get` response so `git push`/`fetch` never touches PATs or SSH keys on disk.
func FormatGitCredential(host, token string) string {
	if strings.TrimSpace(host) == "" {
		host = "github.com"
	}
	return fmt.Sprintf("protocol=https\nhost=%s\nusername=x-access-token\npassword=%s\n", host, token)
}

func normalizeRepoName(repo string) string {
	s := strings.TrimSpace(repo)
	s = strings.TrimSuffix(s, ".git")
	if idx := strings.LastIndex(s, "/"); idx >= 0 {
		s = s[idx+1:]
	}
	return strings.TrimSpace(s)
}

func parseRSAPrivateKey(pemBytes []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, errors.New("no PEM block found")
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("unsupported private key format: %w", err)
	}
	rsaKey, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("private key is not RSA")
	}
	return rsaKey, nil
}
