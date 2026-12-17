package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/vivekkhimani/t3-gov/internal/plugins"
)

func TestCheckoutLifecycle(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	store, err := plugins.DefaultWorktreeStateStore()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(home, "repo")
	if err = os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	plugin := filepath.Join(root, "plugin")
	cfg := fmt.Sprintf("version=1\n[plugins.fake]\nexec=%q\n", plugin)
	write(filepath.Join(root, "gov.toml"), cfg)
	write(plugin, "#!/bin/sh\ncat >/dev/null\nexit 1\n")
	runWT := func(want int, args ...string) {
		t.Helper()
		var output bytes.Buffer
		if got := runWorktree(t.Context(), append(args, "--dir", root), &output, &output); got != want {
			t.Fatalf("%v got %d: %s", args, got, output.String())
		}
	}
	state := func(phase string) plugins.WorktreeState {
		t.Helper()
		st, ok, err := store.Get(root)
		if err != nil || !ok || st.Phase != phase {
			t.Fatalf("phase = %q, found = %t, err = %v", st.Phase, ok, err)
		}
		return st
	}
	execWT := func(want int) {
		var b bytes.Buffer
		code := runWorktree(t.Context(), []string{"exec", "--dir", root, "--", "sh", "-c", `test "$GOV_WORKTREE_ROOT" = "$PWD" && test "$GOV_PORT_BLOCK" = 0`}, &b, &b)
		if code != want {
			t.Fatalf("wt exec: %d %s", code, b.String())
		}
	}
	execWT(1)
	runWT(1, "down", "--destroy")
	runWT(1, "up")
	original := state("preparing")
	write(plugin, "#!/bin/sh\ncat >/dev/null\n")
	runWT(0, "up")
	runWT(0, "down") // v0.1.0 settlement action
	runWT(0, "env")
	execWT(0)
	runWT(0, "up")
	if state("ready").Owner != original.Owner {
		t.Fatal("changed ownership on retry")
	}
	held, lockErr := store.Use(root)
	if lockErr != nil {
		t.Fatal(lockErr)
	}
	runWT(1, "down", "--destroy")
	if closeErr := held.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	state("ready")
	write(filepath.Join(root, "gov.toml"), cfg+"port=5555\n")
	runWT(1, "down", "--destroy")
	state("ready")
	write(filepath.Join(root, "gov.toml"), cfg)
	write(plugin, "#!/bin/sh\ncat >/dev/null\nexit 1\n")
	runWT(1, "down", "--destroy")
	state("deleting")
	execWT(1)
	runWT(1, "env")
	write(plugin, "#!/bin/sh\ncat >/dev/null\n")
	runWT(0, "down", "--destroy")
	if _, ok, err := store.Get(root); ok || err != nil {
		t.Fatalf("cleanup: %v %v", ok, err)
	}
}
