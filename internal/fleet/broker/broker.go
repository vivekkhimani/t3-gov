// Package broker implements Contract 5's IdentityBroker for Plane 3 cloud workers.
//
// Cloud workers never hold static GitHub PATs, SSH keys, or long-lived private
// registry / LLM API keys in agent shells. Instead:
//   - GitHub access uses 1-hour repo-scoped GitHub App installation tokens.
//   - Private registry & non-Bedrock LLM access uses a host-level credential-brokering
//     egress proxy that swaps dummy placeholder tokens for real secrets ONLY on
//     explicitly allowlisted upstream hosts.
package broker

import (
	"context"
	"errors"
	"time"
)

// WorktreeRef identifies a worktree requesting ephemeral credentials or proxy env.
type WorktreeRef struct {
	Slug   string `json:"slug"`
	Path   string `json:"path"`
	Branch string `json:"branch"`
	Repo   string `json:"repo"`
}

// IdentityBroker is Contract 5's zero-secret credential interface (2 verbs).
type IdentityBroker interface {
	MintGitToken(ctx context.Context, repo string, ttl time.Duration) (string, error)
	EgressProxyEnv(ctx context.Context, wt WorktreeRef) (map[string]string, error)
}

// CompositeBroker pairs a GitHubAppMinter with a host-level EgressProxy to satisfy
// the full IdentityBroker contract.
type CompositeBroker struct {
	Git   *GitHubAppMinter
	Proxy *EgressProxy
}

// MintGitToken mints a short-lived repo-scoped GitHub installation token.
func (c *CompositeBroker) MintGitToken(ctx context.Context, repo string, ttl time.Duration) (string, error) {
	if c == nil || c.Git == nil {
		return "", errors.New("broker: git minter not configured")
	}
	return c.Git.MintGitToken(ctx, repo, ttl)
}

// EgressProxyEnv returns placeholder tokens and proxy environment variables for wt.
func (c *CompositeBroker) EgressProxyEnv(ctx context.Context, wt WorktreeRef) (map[string]string, error) {
	if c == nil || c.Proxy == nil {
		return nil, errors.New("broker: egress proxy not configured")
	}
	return c.Proxy.EgressProxyEnv(ctx, wt)
}
