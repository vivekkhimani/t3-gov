package config

import (
	"slices"
	"sort"
	"strings"
)

// ClassifyAction describes what `gov hook pre-tool` should do with a command.
type ClassifyAction string

const (
	ActionPass     ClassifyAction = "pass"
	ActionRewrite  ClassifyAction = "rewrite"
	ActionRedirect ClassifyAction = "redirect"
)

// Classification is the result of classifying one shell command.
type Classification struct {
	Action         ClassifyAction `json:"action"`
	Class          string         `json:"class,omitempty"`
	RewrittenCmd   string         `json:"rewritten_cmd,omitempty"`
	RedirectReason string         `json:"redirect_reason,omitempty"`
}

// fastPassBins are lightweight read/inspect commands that MUST pass through in
// microseconds without touching govd.sock or wrapping in `gov run`.
var fastPassBins = map[string]struct{}{
	"ls": {}, "rg": {}, "grep": {}, "egrep": {}, "fgrep": {},
	"git": {}, "cat": {}, "head": {}, "tail": {}, "jq": {},
	"echo": {}, "printf": {}, "pwd": {}, "which": {}, "type": {},
	"stat": {}, "wc": {}, "sed": {}, "awk": {}, "cut": {}, "sort": {},
	"uniq": {}, "tr": {}, "find": {}, "fd": {}, "bat": {}, "env": {},
	"printenv": {}, "date": {}, "uname": {}, "whoami": {}, "id": {},
	"true": {}, "false": {}, "test": {}, "[": {}, "cd": {}, "mkdir": {},
	"touch": {}, "cp": {}, "mv": {}, "rm": {}, "chmod": {}, "ln": {},
	"gh": {}, "gov": {}, "govd": {},
}

// IsFastPass returns true for trivial light commands or already-governed commands
// so `gov hook pre-tool` can short-circuit before even touching disk config files.
func IsFastPass(cmd string) bool {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return true
	}
	if strings.HasPrefix(trimmed, "gov ") || trimmed == "gov" || strings.Contains(trimmed, "GOV_ACTIVE=1") {
		return true
	}
	if !hasCompoundOperator(trimmed) {
		first := firstCommandToken(trimmed)
		if _, ok := fastPassBins[first]; ok {
			return true
		}
	}
	return false
}

// ClassifyCommand inspects cmd against cfg with zero network I/O and minimal allocations.
// Light commands pass through immediately; heavy commands are rewritten to `gov run`;
// redirect classes (e.g. duplicate `docker compose up`) return a redirect reason.
func ClassifyCommand(cfg Config, cmd string) Classification {
	trimmed := strings.TrimSpace(cmd)
	if IsFastPass(trimmed) {
		return Classification{Action: ActionPass}
	}

	// Strip quoted string literals when matching so `cd repo && git commit -m "fix pytest"`
	// never falsely classifies as a heavy pytest run.
	lowCmd := strings.ToLower(stripQuotedLiterals(trimmed))

	// Deterministic class evaluation order: redirect rules first, then sorted class names.
	classNames := make([]string, 0, len(cfg.Classes))
	for name := range cfg.Classes {
		classNames = append(classNames, name)
	}
	sort.Strings(classNames)

	// Pass 1: explicit redirect classes take precedence (e.g. compose-guard).
	for _, name := range classNames {
		cls := cfg.Classes[name]
		if cls.Action != "redirect" {
			continue
		}
		if matchesAnyPattern(lowCmd, cls.Match) {
			return Classification{
				Action:         ActionRedirect,
				Class:          name,
				RedirectReason: cls.Message,
			}
		}
	}

	// Pass 2: rewrite classes (heavy builds, tests, lint, browsers).
	for _, name := range classNames {
		cls := cfg.Classes[name]
		if cls.Action == "redirect" || cls.Action == "pass" {
			continue
		}
		if matchesAnyPattern(lowCmd, cls.Match) {
			return Classification{
				Action:       ActionRewrite,
				Class:        name,
				RewrittenCmd: formatGovRunCommand(name, trimmed),
			}
		}
	}

	return Classification{Action: ActionPass}
}

func hasCompoundOperator(s string) bool {
	return strings.Contains(s, "&&") ||
		strings.Contains(s, "||") ||
		strings.Contains(s, ";") ||
		strings.Contains(s, "|") ||
		strings.Contains(s, "\n")
}

func firstCommandToken(s string) string {
	for f := range strings.FieldsSeq(s) {
		// Skip leading ENV=val assignments (e.g. `FOO=1 rg bar`).
		if strings.Contains(f, "=") && !strings.HasPrefix(f, "-") && !strings.HasPrefix(f, "/") {
			continue
		}
		// Strip path prefix like `/usr/bin/git` -> `git`.
		if idx := strings.LastIndexByte(f, '/'); idx >= 0 {
			return f[idx+1:]
		}
		return f
	}
	return ""
}

func matchesAnyPattern(lowCmd string, patterns []string) bool {
	for _, p := range patterns {
		pat := strings.ToLower(strings.TrimSpace(p))
		if pat == "" {
			continue
		}
		if containsCommandPattern(lowCmd, pat) {
			return true
		}
	}
	return false
}

// containsCommandPattern checks for a word-bounded substring match so e.g.
// pattern "jest" does not falsely match "majestic".
func containsCommandPattern(s, pat string) bool {
	start := 0
	for {
		idx := strings.Index(s[start:], pat)
		if idx < 0 {
			return false
		}
		abs := start + idx
		leftOK := abs == 0 || isTokenBoundary(s[abs-1])
		end := abs + len(pat)
		rightOK := end == len(s) || isTokenBoundary(s[end])
		if leftOK && rightOK {
			return true
		}
		start = abs + 1
		if start >= len(s) {
			return false
		}
	}
}

func isTokenBoundary(b byte) bool {
	return slices.Contains([]byte{' ', '\t', '\n', '/', ';', '&', '|', '(', ')', '"', '\'', '='}, b)
}

func formatGovRunCommand(class, originalCmd string) string {
	if needsShellWrap(originalCmd) {
		return "gov run --class=" + class + " -- sh -c " + shellSingleQuote(originalCmd)
	}
	return "gov run --class=" + class + " -- " + originalCmd
}

func needsShellWrap(cmd string) bool {
	return strings.ContainsAny(cmd, "|&;<>()$`\n") || hasLeadingEnvAssign(cmd)
}

func hasLeadingEnvAssign(cmd string) bool {
	fields := strings.Fields(cmd)
	if len(fields) == 0 {
		return false
	}
	f := fields[0]
	return strings.Contains(f, "=") && !strings.HasPrefix(f, "-") && !strings.HasPrefix(f, "/")
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// stripQuotedLiterals replaces the interiors of single- and double-quoted strings with
// spaces so command pattern matching ignores commit messages, grep needles, and echo text.
func stripQuotedLiterals(s string) string {
	if !strings.ContainsAny(s, `"'`) {
		return s
	}
	var (
		b       strings.Builder
		inQuote byte
		escaped bool
	)
	b.Grow(len(s))
	for i := range len(s) {
		ch := s[i]
		if escaped {
			escaped = false
			if inQuote == 0 {
				b.WriteByte(ch)
			} else {
				b.WriteByte(' ')
			}
			continue
		}
		if ch == '\\' && inQuote != '\'' {
			escaped = true
			if inQuote == 0 {
				b.WriteByte(ch)
			} else {
				b.WriteByte(' ')
			}
			continue
		}
		if inQuote == 0 {
			if ch == '\'' || ch == '"' {
				inQuote = ch
				b.WriteByte(' ')
				continue
			}
			b.WriteByte(ch)
			continue
		}
		if ch == inQuote {
			inQuote = 0
		}
		b.WriteByte(' ')
	}
	return b.String()
}
