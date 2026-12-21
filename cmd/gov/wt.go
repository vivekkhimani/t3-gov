package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/vivekkhimani/t3-gov/internal/config"
	"github.com/vivekkhimani/t3-gov/internal/history"
	"github.com/vivekkhimani/t3-gov/internal/plugins"
	"github.com/vivekkhimani/t3-gov/internal/telemetry"
)

func runWorktree(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		_, _ = fmt.Fprintln(stderr, "Usage: gov wt <up|down|env|exec|list> [flags]")
		return 2
	}

	sub := args[0]
	subArgs := args[1:]

	switch sub {
	case "up":
		start := time.Now()
		code := runWorktreeUp(ctx, subArgs, stdout, stderr)
		d := history.Daily{Setups: 1, SetupMS: time.Since(start).Milliseconds()}
		if code != 0 {
			d.SetupFailures = 1
		}
		history.Record(d)
		return code
	case "down":
		return runWorktreeDown(ctx, subArgs, stdout, stderr)
	case "env", "exec":
		return runWorktreeEnv(ctx, sub, subArgs, stdout, stderr)
	case "list", "ls":
		return runWorktreeList(subArgs, stdout, stderr)
	default:
		_, _ = fmt.Fprintf(stderr, "gov wt: unknown action %q (want up|down|env|exec|list)\n", sub)
		return 2
	}
}

func resolveWorktreeContext(dir string) (plugins.WorktreeRef, config.Config, error) {
	if dir == "" {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			return plugins.WorktreeRef{}, config.Config{}, err
		}
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return plugins.WorktreeRef{}, config.Config{}, err
	}

	wtInfo := telemetry.NewGitWorktreeResolver()(absDir)
	root := wtInfo.Root
	if root == "" {
		root = absDir
	}
	name := wtInfo.Name
	if name == "" {
		name = filepath.Base(root)
	}
	repo := wtInfo.Repo
	if repo == "" {
		repo = name
	}

	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return plugins.WorktreeRef{}, config.Config{}, err
	}

	cfg, err := config.LoadForDir(root)
	if err != nil {
		return plugins.WorktreeRef{}, config.Config{}, err
	}

	ref := plugins.WorktreeRef{
		Repo:   repo,
		Name:   name,
		Slug:   plugins.Slugify(name),
		Root:   root,
		Branch: wtInfo.Branch,
	}
	return ref, cfg, nil
}

func runWorktreeUp(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("wt up", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dirFlag := fs.String("dir", "", "worktree directory (default cwd)")
	envFile := fs.String("env-file", ".env.gov", "relative env file written inside worktree root")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	store, err := plugins.DefaultWorktreeStateStore()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gov wt up: %v\n", err)
		return 1
	}

	wt, cfg, err := resolveWorktreeContext(*dirFlag)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gov wt up: %v\n", err)
		return 1
	}

	reg := plugins.NewDefaultRegistry()
	list, cfgs, err := reg.Resolve(cfg.Plugins)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gov wt up: %v\n", err)
		return 1
	}

	lock, err := store.Lock(wt.Root)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	defer func() { _ = lock.Close() }()
	saved, err := store.Reserve(wt, cfg.Plugins, *envFile, true)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	if saved.Phase == "deleting" {
		_, _ = fmt.Fprintln(stderr, "finish pending cleanup before setup")
		return 1
	}
	wt = saved.WorktreeRef
	saved.Phase = "preparing"
	if err := store.Upsert(saved); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	st := styleFor(stdout)
	mergedEnv := map[string]string{
		"GOV_WORKTREE_SLUG": wt.Slug,
		"GOV_WORKTREE_ROOT": wt.Root,
		"GOV_PORT_BLOCK":    strconv.Itoa(wt.PortBlock),
		"GOV_WORKTREE_NAME": wt.Name,
		"GOV_WORKTREE_REPO": wt.Repo,
	}

	for i, plug := range list {
		pCfg := cfgs[i]
		pCfg["_repo_root"] = wt.Root
		if err := plug.EnsureShared(ctx, pCfg); err != nil {
			_, _ = fmt.Fprintf(stderr, "gov wt up (%s ensureShared): %v\n", plug.Name(), err)
			return 1
		}
		res, err := plug.Provision(ctx, wt)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "gov wt up (%s provision): %v\n", plug.Name(), err)
			return 1
		}
		mappedEnv, err := plugins.ApplyEnvMap(res.Env, pCfg)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "gov wt up (%s): %v\n", plug.Name(), err)
			return 1
		}
		mergedEnv = plugins.MergeEnv(mergedEnv, mappedEnv)
		saved.Completed = max(saved.Completed, i+1)
		if err := store.Upsert(saved); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
		detail := res.Detail
		if detail == "" {
			detail = "ok"
		}
		_, _ = fmt.Fprintf(stdout, "  %s %-16s %s\n", st.green("✓"), plug.Name(), detail)
	}

	// Write deterministic .env.gov inside worktree root.
	outPath := filepath.Join(wt.Root, *envFile)
	if err := plugins.WriteEnvFile(outPath, mergedEnv); err != nil {
		_, _ = fmt.Fprintf(stderr, "gov wt up: writing %s: %v\n", outPath, err)
		return 1
	}
	saved.Phase = "ready"
	saved.Env = mergedEnv
	if err := store.Upsert(saved); err != nil {
		_, _ = fmt.Fprintf(stderr, "gov wt up: saving worktree state: %v\n", err)
		return 1
	}

	_, _ = fmt.Fprintf(stdout, "%s worktree %s (slug=%s, port_block=%d) -> %s\n",
		st.bold("Provisioned"), wt.Name, wt.Slug, wt.PortBlock, outPath)
	return 0
}

func runWorktreeDown(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("wt down", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dirFlag := fs.String("dir", "", "worktree directory (default cwd)")
	envFile := fs.String("env-file", ".env.gov", "relative env file to remove from worktree root")
	destroy := fs.Bool("destroy", false, "delete recorded resources after stopping all consumers")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	if !*destroy {
		_, _ = fmt.Fprintln(stdout, "Checkout retained. After stopping all consumers use gov wt down --destroy to remove its resources.")
		return 0
	}
	store, err := plugins.DefaultWorktreeStateStore()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gov wt down: %v\n", err)
		return 1
	}

	wt, cfg, err := resolveWorktreeContext(*dirFlag)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gov wt down: %v\n", err)
		return 1
	}

	reg := plugins.NewDefaultRegistry()
	list, cfgs, err := reg.Resolve(cfg.Plugins)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gov wt down: %v\n", err)
		return 1
	}

	lock, err := store.TryDestroy(wt.Root)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	defer func() { _ = lock.Close() }()
	saved, err := store.Reserve(wt, cfg.Plugins, *envFile, false)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	wt = saved.WorktreeRef
	if saved.Completed > len(list) || saved.Completed < 0 {
		_, _ = fmt.Fprintln(stderr, "invalid plugin progress")
		return 1
	}
	saved.Phase = "deleting"
	if err := store.Upsert(saved); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	st := styleFor(stdout)
	for saved.Completed > 0 {
		i := saved.Completed - 1
		cfgs[i]["_repo_root"] = wt.Root
		plug := list[i]
		if err := plug.Teardown(ctx, wt); err != nil {
			_, _ = fmt.Fprintf(stderr, "gov wt down (%s): %v; allocation retained for retry\n", plug.Name(), err)
			return 1
		}
		saved.Completed--
		if err := store.Upsert(saved); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
	}
	if err := os.Remove(filepath.Join(wt.Root, saved.EnvFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	if err := store.Delete(wt.Root); err != nil {
		_, _ = fmt.Fprintf(stderr, "gov wt down: updating state: %v\n", err)
		return 1
	}

	_, _ = fmt.Fprintf(stdout, "%s worktree %s (slug=%s)\n", st.bold("Torn down"), wt.Name, wt.Slug)
	return 0
}

// Serialize first launches only until setup completes. Taking the checkout's
// exclusive lock for every launch would wait behind long-running app readers.
func setupMissing(ctx context.Context, store *plugins.StateStore, root string, stderr io.Writer) int {
	guard, err := store.Lock("setup:" + root)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	defer func() { _ = guard.Close() }()
	_, found, err := store.Get(root)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	if found {
		return 0 // The caller revalidates readiness and ownership under a shared lock.
	}
	return runWorktree(ctx, []string{"up", "--dir", root}, stderr, stderr)
}

func runWorktreeEnv(ctx context.Context, sub string, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("wt "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	dirFlag := fs.String("dir", "", "worktree directory (default cwd)")
	var setup bool
	if sub == "exec" {
		fs.BoolVar(&setup, "setup", false, "provision a missing allocation in a trusted checkout")
	}
	exportFmt := fs.Bool("export", false, "emit shell `export KEY=VAL` syntax")
	asJSON := fs.Bool("json", false, "output env as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	store, err := plugins.DefaultWorktreeStateStore()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gov wt env: %v\n", err)
		return 1
	}
	wt, cfg, err := resolveWorktreeContext(*dirFlag)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gov wt env: %v\n", err)
		return 1
	}

	if sub == "exec" {
		if fs.NArg() == 0 || *asJSON || *exportFmt {
			_, _ = fmt.Fprintln(stderr, "usage: gov wt exec [--setup] [--dir path] -- command [args...]")
			return 2
		}
		if setup {
			if len(cfg.Plugins) == 0 {
				_, _ = fmt.Fprintln(stderr, "gov wt exec --setup: configure plugins in gov.toml first")
				return 1
			}
			if code := setupMissing(ctx, store, wt.Root, stderr); code != 0 {
				return code
			}
		}
	}
	lock, err := store.Use(wt.Root)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	defer func() { _ = lock.Close() }()
	saved, ok, err := store.Get(wt.Root)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gov wt env: %v\n", err)
		return 1
	}
	if !ok {
		_, _ = fmt.Fprintf(stderr, "gov wt env: worktree %s is not provisioned yet (run `gov wt up`)\n", wt.Root)
		return 1
	}

	if saved.Phase != "ready" {
		_, _ = fmt.Fprintln(stderr, "allocation is not ready; check gov wt list")
		return 1
	}
	if _, checkErr := store.Reserve(wt, cfg.Plugins, saved.EnvFile, false); checkErr != nil {
		_, _ = fmt.Fprintln(stderr, checkErr)
		return 1
	}
	if sub == "exec" {
		//nolint:gosec // wt exec forwards the explicit CLI argv directly, without a shell or plugin-supplied command.
		cmd := exec.CommandContext(ctx, fs.Arg(0), fs.Args()[1:]...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, stdout, stderr
		if *dirFlag != "" {
			cmd.Dir = *dirFlag
		}
		cmd.Env = cmd.Environ()
		for k, v := range saved.Env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		start := time.Now()
		runErr := cmd.Run()
		d := history.Daily{Commands: 1, CommandMS: time.Since(start).Milliseconds()}
		if runErr != nil {
			d.Failures = 1
		}
		history.Record(d)
		if runErr != nil {
			var exit *exec.ExitError
			if errors.As(runErr, &exit) {
				return exit.ExitCode()
			}
			_, _ = fmt.Fprintln(stderr, runErr)
			return 1
		}
		return 0
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(saved.Env)
		return 0
	}

	keys := make([]string, 0, len(saved.Env))
	for k := range saved.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if *exportFmt {
			_, _ = fmt.Fprintf(stdout, "export %s=%q\n", k, saved.Env[k])
		} else {
			_, _ = fmt.Fprintf(stdout, "%s=%s\n", k, saved.Env[k])
		}
	}
	return 0
}

func runWorktreeList(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("wt list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "output list as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	store, err := plugins.DefaultWorktreeStateStore()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gov wt list: %v\n", err)
		return 1
	}
	items, err := store.List()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gov wt list: %v\n", err)
		return 1
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(items)
		return 0
	}

	if len(items) == 0 {
		_, _ = fmt.Fprintln(stdout, "No provisioned worktrees (run `gov wt up` inside a repo with gov.toml).")
		return 0
	}

	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "STATE\tSLUG\tREPO\tBRANCH\tBLOCK\tROOT")
	for _, item := range items {
		br := item.Branch
		if br == "" {
			br = "-"
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%s\n",
			item.Phase, item.Slug, item.Repo, br, item.PortBlock, strings.TrimSpace(item.Root))
	}
	_ = tw.Flush()
	return 0
}
