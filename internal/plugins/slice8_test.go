package plugins

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vivekkhimani/t3-gov/internal/core"
	"github.com/vivekkhimani/t3-gov/internal/osadapter"
)

func TestCowDirPluginWarmAndClone(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	cacheDir := filepath.Join(tmp, "cache")
	repoDir := filepath.Join(tmp, "acme-app")
	wtDir := filepath.Join(tmp, "wt-a")

	// Seed primary repo with lockfile + node_modules.
	if err := os.MkdirAll(filepath.Join(repoDir, "node_modules", "pkg"), 0o750); err != nil {
		t.Fatal(err)
	}
	lockData := []byte(`{"name":"acme-app","lockfileVersion":3}`)
	if err := os.WriteFile(filepath.Join(repoDir, "package-lock.json"), lockData, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "node_modules", "pkg", "index.js"), []byte("module.exports=42;\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// New worktree has matching lockfile but no node_modules yet.
	if err := os.MkdirAll(wtDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtDir, "package-lock.json"), lockData, 0o600); err != nil {
		t.Fatal(err)
	}

	plug := NewCowDirPlugin(PluginConfig{
		"dirs":       []any{"node_modules"},
		"lockfile":   "package-lock.json",
		"_repo_root": repoDir,
	}, osadapter.New())
	plug.cacheDir = cacheDir

	ctx := context.Background()
	if err := plug.EnsureShared(ctx, nil); err != nil {
		t.Fatalf("EnsureShared failed: %v", err)
	}

	start := time.Now()
	res, err := plug.Provision(ctx, WorktreeRef{Repo: "acme-app", Name: "wt-a", Slug: "wt_a", Root: wtDir})
	if err != nil {
		t.Fatalf("Provision failed: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("CoW clone took %v, expected <1s", elapsed)
	}
	if res.Metadata["lock_sha"] == "" {
		t.Error("expected non-empty lock_sha metadata")
	}

	clonedFile, err := os.ReadFile(filepath.Join(wtDir, "node_modules", "pkg", "index.js"))
	if err != nil || string(clonedFile) != "module.exports=42;\n" {
		t.Fatalf("cloned node_modules file = (%q, %v), want module.exports=42;", string(clonedFile), err)
	}
}

func TestLocalProxyPluginPortAllocation(t *testing.T) {
	t.Parallel()

	plug := NewLocalProxyPlugin(PluginConfig{
		"domain": "app.localhost",
		"ports": map[string]any{
			"frontend": int64(13000),
			"backend":  int64(18000),
		},
	})

	env0, err := plug.Env(context.Background(), WorktreeRef{Name: "wt-a", Slug: "wt_a", PortBlock: 0})
	if err != nil {
		t.Fatal(err)
	}
	env1, err := plug.Env(context.Background(), WorktreeRef{Name: "wt-b", Slug: "wt_b", PortBlock: 1})
	if err != nil {
		t.Fatal(err)
	}

	if env0["FRONTEND_PORT"] != "13000" || env0["BACKEND_PORT"] != "18000" || env0["GOV_LOCAL_HOST"] != "wt-a.app.localhost" {
		t.Errorf("unexpected env0: %+v", env0)
	}
	if env1["FRONTEND_PORT"] != "13001" || env1["BACKEND_PORT"] != "18001" || env1["GOV_LOCAL_HOST"] != "wt-b.app.localhost" {
		t.Errorf("unexpected env1: %+v", env1)
	}
}

// TestHelperWakeServer is a subprocess helper invoked by TestLocalProxyWakeOnHitAndHibernation.
func TestHelperWakeServer(t *testing.T) {
	addr := os.Getenv("T3GOV_TEST_HELPER_ADDR")
	if addr == "" {
		return
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, "awake-pid=%d", os.Getpid())
	})
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	_ = srv.ListenAndServe()
}

func TestLocalProxyWakeOnHitAndHibernation(t *testing.T) {
	// Pick a free ephemeral localhost port for the hibernatable dev server.
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ephemeral port: %v", err)
	}
	backendAddr := ln.Addr().String()
	_ = ln.Close()

	hib := core.NewHibernator(50 * time.Millisecond)
	t.Cleanup(hib.StopAll)

	hib.Register(core.DevServerSpec{
		Key:         "wt-a.frontend",
		Worktree:    "wt-a",
		Command:     []string{os.Args[0], "-test.run=^TestHelperWakeServer$"},
		Env:         map[string]string{"T3GOV_TEST_HELPER_ADDR": backendAddr},
		TargetAddr:  backendAddr,
		WakeTimeout: 5 * time.Second,
	})

	proxy := NewLocalProxy(hib)
	proxy.RegisterRoute(ProxyRoute{
		Host:          "wt-a.app.localhost",
		TargetAddr:    backendAddr,
		HibernatorKey: "wt-a.frontend",
	})

	proxyAddr, err := proxy.Start(context.Background(), "127.0.0.1:0")
	if err != nil {
		t.Fatalf("proxy.Start: %v", err)
	}
	t.Cleanup(func() { _ = proxy.Close(context.Background()) })

	httpClient := &http.Client{Timeout: 8 * time.Second}
	hitProxy := func() string {
		req, reqErr := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+proxyAddr+"/", nil)
		if reqErr != nil {
			t.Fatalf("NewRequest: %v", reqErr)
		}
		req.Host = "wt-a.app.localhost"
		resp, doErr := httpClient.Do(req)
		if doErr != nil {
			t.Fatalf("proxy GET failed: %v", doErr)
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, body = %q", resp.StatusCode, string(body))
		}
		return string(body)
	}

	// 1. First hit transparently wakes the hibernated dev server.
	firstResp := hitProxy()
	if firstResp == "" {
		t.Fatal("expected non-empty response from woken server")
	}

	// 2. Wait past idleTTL (50ms) and sweep -> dev server stops cleanly.
	time.Sleep(80 * time.Millisecond)
	stopped := hib.SweepIdle()
	if len(stopped) != 1 || stopped[0] != "wt-a.frontend" {
		t.Fatalf("SweepIdle = %v, want [wt-a.frontend]", stopped)
	}

	// Verify status reflects hibernated state.
	st := hib.Status()
	if len(st) != 1 || st[0].Running {
		t.Fatalf("expected hibernated status, got %+v", st)
	}

	// 3. Second hit transparently re-wakes a fresh server process!
	secondResp := hitProxy()
	if secondResp == firstResp {
		t.Fatalf("expected fresh woken PID after hibernation, both returned %q", secondResp)
	}
}
