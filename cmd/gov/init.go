package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/vivekkhimani/t3-gov/internal/config"
)

func runInit(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dirFlag := fs.String("dir", "", "target repository directory (default: current working directory)")
	dryRun := fs.Bool("dry-run", false, "print generated gov.toml to stdout without writing files")
	force := fs.Bool("force", false, "overwrite existing gov.toml / t3.json")
	withT3 := fs.Bool("t3", false, "also write a t3.json to prepare new T3 Code worktrees")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	dir := *dirFlag
	if dir == "" {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "gov init: %v\n", err)
			return 1
		}
	}

	detected := config.DetectRepo(dir)
	tomlContent := config.GenerateGovTOML(detected)

	if *dryRun {
		_, _ = io.WriteString(stdout, tomlContent)
		return 0
	}

	govPath := filepath.Join(dir, "gov.toml")
	if !*force {
		if _, err := os.Stat(govPath); err == nil {
			_, _ = fmt.Fprintf(stderr, "gov init: %s already exists (re-run with --force to overwrite or --dry-run to preview)\n", govPath)
			return 1
		}
	}

	if err := os.WriteFile(govPath, []byte(tomlContent), 0o600); err != nil {
		_, _ = fmt.Fprintf(stderr, "gov init: writing %s: %v\n", govPath, err)
		return 1
	}
	if _, err := config.Load("", govPath); err != nil {
		_, _ = fmt.Fprintf(stderr, "gov init: generated config failed validation: %v\n", err)
		return 1
	}

	st := styleFor(stdout)
	_, _ = fmt.Fprintf(stdout, "%s wrote %s\n", st.green("ok"), govPath)
	_, _ = fmt.Fprintf(stdout, "   detected: %s\n", summarizeDetectedStack(detected))

	if *withT3 {
		t3Path := filepath.Join(dir, "t3.json")
		if _, err := os.Stat(t3Path); err == nil && !*force {
			_, _ = fmt.Fprintf(stdout, "%s %s already exists (skipped; use --force to overwrite)\n", st.yellow("skip"), t3Path)
		} else if err := os.WriteFile(t3Path, []byte(config.GenerateT3JSON()), 0o600); err != nil {
			_, _ = fmt.Fprintf(stderr, "gov init: writing %s: %v\n", t3Path, err)
			return 1
		} else {
			_, _ = fmt.Fprintf(stdout, "%s wrote %s\n", st.green("ok"), t3Path)
		}
	}

	_, _ = fmt.Fprintln(stdout, "\nNext steps:")
	_, _ = fmt.Fprintln(stdout, "  1. Review gov.toml (adjust migration commands or ports if needed)")
	_, _ = fmt.Fprintln(stdout, "  2. Add .env.gov to your project ignore rules and configure your app to load it")
	_, _ = fmt.Fprintln(stdout, "  3. Run gov wt up in a disposable checkout and verify gov wt list")
	if *withT3 {
		_, _ = fmt.Fprintln(stdout, "  4. In T3 Code > Settings > Projects > Actions, import t3.json or add gov wt up to the first worktree creation action. Disable async.")
		_, _ = fmt.Fprintln(stdout, "     Writing t3.json alone does not activate setup. Verify a new checkout with gov wt list.")
	}
	return 0
}

func summarizeDetectedStack(st config.DetectedStack) string {
	var parts []string
	if st.HasNode {
		parts = append(parts, "node")
	}
	if st.HasPlaywright {
		parts = append(parts, "playwright")
	}
	if st.HasStorybook {
		parts = append(parts, "storybook")
	}
	if st.HasPython {
		parts = append(parts, "python")
	}
	if st.HasGo {
		parts = append(parts, "go")
	}
	if st.HasRust {
		parts = append(parts, "rust")
	}
	if st.HasRails {
		parts = append(parts, "rails")
	}
	for _, svc := range st.Services {
		parts = append(parts, fmt.Sprintf("%s(%s)", svc.Name, svc.Kind))
	}
	if len(parts) == 0 {
		return "generic repository"
	}
	return strings.Join(parts, ", ")
}
