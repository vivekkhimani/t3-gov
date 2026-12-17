package config

import (
	"strings"
	"testing"
)

func TestClassifyCompoundAndQuotedEdgeCases(t *testing.T) {
	t.Parallel()

	cfg := Default()

	cases := []struct {
		name       string
		cmd        string
		wantAction ClassifyAction
		wantSubstr string
	}{
		{
			name:       "commit message mentioning pytest passes cleanly",
			cmd:        `cd repo && git commit -m "fix pytest timeout"`,
			wantAction: ActionPass,
		},
		{
			name:       "single-quoted echo mentioning playwright passes cleanly",
			cmd:        `cd repo && echo 'run playwright locally'`,
			wantAction: ActionPass,
		},
		{
			name:       "compound cd plus real pytest rewrites with sh -c",
			cmd:        `cd backend && uv run pytest -n auto`,
			wantAction: ActionRewrite,
			wantSubstr: `gov run --class=backend-test -- sh -c 'cd backend && uv run pytest -n auto'`,
		},
		{
			name:       "leading env assignment wraps in sh -c",
			cmd:        `NODE_OPTIONS=--max-old-space-size=4096 npm run lint`,
			wantAction: ActionRewrite,
			wantSubstr: `gov run --class=heavy-js -- sh -c 'NODE_OPTIONS=--max-old-space-size=4096 npm run lint'`,
		},
		{
			name:       "simple heavy command executes directly without subshell",
			cmd:        `pytest -q tests/`,
			wantAction: ActionRewrite,
			wantSubstr: `gov run --class=backend-test -- pytest -q tests/`,
		},
		{
			name:       "already governed command fast-passes",
			cmd:        `gov run --class=backend-test -- pytest`,
			wantAction: ActionPass,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := ClassifyCommand(cfg, tc.cmd)
			if got.Action != tc.wantAction {
				t.Fatalf("ClassifyCommand(%q).Action = %q, want %q (rewritten=%q)",
					tc.cmd, got.Action, tc.wantAction, got.RewrittenCmd)
			}
			if tc.wantSubstr != "" && !strings.Contains(got.RewrittenCmd, tc.wantSubstr) {
				t.Fatalf("RewrittenCmd = %q, want substring %q", got.RewrittenCmd, tc.wantSubstr)
			}
		})
	}
}
