package plugins

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestSlugifyAndValidateIdentifier(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   string
		want string
	}{
		{"feat/My-Branch", "feat_my_branch"},
		{"123-numeric", "w_123_numeric"},
		{"t3-8d1ac4be-1748ba6d5d38ec52-super-long-name", ""},
	}

	for _, tc := range tests {
		got := Slugify(tc.in)
		if err := ValidateIdentifier("wt_" + got); err != nil {
			t.Errorf("Slugify(%q) = %q failed ValidateIdentifier: %v", tc.in, got, err)
		}
		if len(got) > 32 {
			t.Errorf("Slugify(%q) length = %d > 32", tc.in, len(got))
		}
		if tc.want != "" && got != tc.want {
			t.Errorf("Slugify(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// SQL injection attempts MUST fail ValidateIdentifier.
	for _, bad := range []string{"wt_a; DROP TABLE users;--", "wt_foo' OR '1'='1", "1starts_digit", "UPPER", ""} {
		if err := ValidateIdentifier(bad); err == nil {
			t.Errorf("ValidateIdentifier(%q) unexpectedly succeeded", bad)
		}
	}
}

func TestPGTemplatePluginEnsureProvisionTeardown(t *testing.T) {
	t.Parallel()

	migDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(migDir, "001_init.sql"), []byte("CREATE TABLE t(id int);\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var calls []string
	var mu sync.Mutex
	markers := map[string]string{}

	plug := NewPGTemplatePlugin(PluginConfig{
		"host":           "127.0.0.1",
		"port":           5432,
		"user":           "postgres",
		"template_db":    "app_tpl",
		"migrations_dir": migDir,
		"migrate_cmd":    "echo migrated",
		"strategy":       "FILE_COPY",
	})

	plug.execFn = func(_ context.Context, _ string, _ []string, name string, args ...string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		joined := name + " " + strings.Join(args, " ")
		calls = append(calls, joined)

		if filepath.Base(name) == "psql" {
			sql := args[len(args)-1]
			if strings.HasPrefix(sql, "SELECT COALESCE") {
				return markers[strings.Split(sql, "'")[5]], nil
			}
			if strings.HasPrefix(sql, "COMMENT ON DATABASE ") {
				markers[strings.Fields(sql)[3]] = strings.Split(sql, "'")[1]
			}
		}
		return "OK\n", nil
	}

	ctx := context.Background()
	if err := plug.EnsureShared(ctx, nil); err != nil {
		t.Fatalf("EnsureShared 1 failed: %v", err)
	}

	// Second EnsureShared with unchanged migrations MUST skip template rebuild!
	beforeCalls := len(calls)
	if err := plug.EnsureShared(ctx, nil); err != nil {
		t.Fatalf("EnsureShared 2 failed: %v", err)
	}
	for _, c := range calls[beforeCalls:] {
		if strings.Contains(c, "CREATE DATABASE app_tpl") {
			t.Fatalf("unexpected template rebuild when migrations hash was unchanged: %s", c)
		}
	}

	wt := WorktreeRef{Repo: "acme-app", Name: "feat-a", Slug: "feat_a", Owner: "0123456789abcdef01234567"}
	res, err := plug.Provision(ctx, wt)
	if err != nil {
		t.Fatalf("Provision failed: %v", err)
	}
	if !strings.Contains(res.Env["DATABASE_URL"], "/wt_feat_a") {
		t.Errorf("DATABASE_URL = %q, want /wt_feat_a", res.Env["DATABASE_URL"])
	}

	foundClone := false
	for _, c := range calls {
		if strings.Contains(c, "CREATE DATABASE wt_feat_a TEMPLATE app_tpl_") {
			foundClone = true
		}
	}
	if !foundClone {
		t.Fatalf("expected FILE_COPY clone SQL in calls: %v", calls)
	}

	other := wt
	other.Owner = "111111111111111111111111"
	if _, err := plug.Provision(ctx, other); err == nil {
		t.Fatal("adopted another checkout's database")
	}
	if err := plug.Teardown(ctx, other); err == nil {
		t.Fatal("accepted wrong owner")
	}
	prev := plug.prepared
	if err := os.WriteFile(filepath.Join(migDir, "002.sql"), []byte("SELECT 2"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := plug.EnsureShared(ctx, nil); err != nil || plug.prepared == prev {
		t.Fatalf("new template: %v", err)
	}
	if err := plug.Teardown(ctx, wt); err != nil {
		t.Fatalf("Teardown failed: %v", err)
	}
}

func TestClickHousePluginHTTPQueries(t *testing.T) {
	t.Parallel()

	var (
		mu      sync.Mutex
		queries []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		queries = append(queries, strings.TrimSpace(string(body)))
		mu.Unlock()
		_, _ = w.Write([]byte("1\n"))
	}))
	t.Cleanup(srv.Close)

	host, portStr, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	port, _ := strconv.Atoi(portStr)

	plug := NewClickHousePlugin(PluginConfig{
		"host":             host,
		"http_port":        port,
		"max_memory_usage": "2G",
	})

	ctx := context.Background()
	if err := plug.EnsureShared(ctx, nil); err != nil {
		t.Fatalf("EnsureShared failed: %v", err)
	}
	wt := WorktreeRef{Name: "wt-alpha", Slug: "wt_alpha"}
	res, err := plug.Provision(ctx, wt)
	if err != nil {
		t.Fatalf("Provision failed: %v", err)
	}
	if res.Env["CLICKHOUSE_DATABASE"] != "wt_wt_alpha" {
		t.Errorf("CLICKHOUSE_DATABASE = %q, want wt_wt_alpha", res.Env["CLICKHOUSE_DATABASE"])
	}
	if err := plug.Teardown(ctx, wt); err != nil {
		t.Fatalf("Teardown failed: %v", err)
	}

	joined := strings.Join(queries, "\n")
	for _, want := range []string{"SELECT 1", "CREATE DATABASE IF NOT EXISTS wt_wt_alpha", "DROP DATABASE IF EXISTS wt_wt_alpha"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing expected query %q in:\n%s", want, joined)
		}
	}
}

func TestValkeyPluginRESPACL(t *testing.T) {
	t.Parallel()

	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	var (
		mu   sync.Mutex
		cmds []string
	)
	go func() {
		for {
			conn, accErr := ln.Accept()
			if accErr != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				r := bufio.NewReader(c)
				header, readErr := r.ReadString('\n')
				if readErr != nil || !strings.HasPrefix(header, "*") {
					return
				}
				n, _ := strconv.Atoi(strings.TrimSpace(header[1:]))
				parts := make([]string, 0, n)
				for range n {
					_, _ = r.ReadString('\n') // $len
					val, _ := r.ReadString('\n')
					parts = append(parts, strings.TrimSpace(val))
				}
				mu.Lock()
				cmds = append(cmds, strings.Join(parts, " "))
				mu.Unlock()
				_, _ = c.Write([]byte("+OK\r\n"))
			}(conn)
		}
	}()

	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)

	plug := NewValkeyPlugin(PluginConfig{"host": host, "port": port, "env_var": "VALKEY_KEY_PREFIX"})
	ctx := context.Background()
	if ensErr := plug.EnsureShared(ctx, nil); ensErr != nil {
		t.Fatalf("EnsureShared: %v", ensErr)
	}
	wt := WorktreeRef{Name: "beta", Slug: "beta"}
	res, err := plug.Provision(ctx, wt)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if res.Env["VALKEY_KEY_PREFIX"] != "wt_beta:" {
		t.Errorf("VALKEY_KEY_PREFIX = %q, want wt_beta:", res.Env["VALKEY_KEY_PREFIX"])
	}
	if err := plug.Teardown(ctx, wt); err != nil {
		t.Fatalf("Teardown: %v", err)
	}

	mu.Lock()
	joined := strings.Join(cmds, "\n")
	mu.Unlock()
	for _, want := range []string{"PING", "ACL SETUSER wt_beta on nopass ~wt_beta:* +@all", "ACL DELUSER wt_beta"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing RESP command %q in:\n%s", want, joined)
		}
	}
}

func TestExternalExecPluginAndStateStore(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	script := filepath.Join(tmp, "custom-plugin.sh")
	body := `#!/bin/sh
cat >/dev/null
printf '{"ok":true,"env":{"CUSTOM_DB":"ok_123"},"detail":"custom provisioned"}\n'
`
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}

	reg := NewDefaultRegistry()
	list, cfgs, err := reg.Resolve(map[string]any{
		"custom": map[string]any{"exec": script},
	})
	if err != nil || len(list) != 1 {
		t.Fatalf("Resolve exec plugin = (%d, %v), want 1", len(list), err)
	}

	ctx := context.Background()
	if ensErr := list[0].EnsureShared(ctx, cfgs[0]); ensErr != nil {
		t.Fatalf("exec EnsureShared: %v", ensErr)
	}
	res, err := list[0].Provision(ctx, WorktreeRef{Name: "wt-1", Slug: "wt_1"})
	if err != nil || res.Env["CUSTOM_DB"] != "ok_123" {
		t.Fatalf("exec Provision = (%+v, %v), want CUSTOM_DB=ok_123", res, err)
	}

	// Verify deterministic collision-free port block allocation & reuse.
	store := NewStateStore(filepath.Join(tmp, "worktrees.json"))
	b1, err := store.AllocatePortBlock("/repo/wt-1")
	if err != nil || b1 != 0 {
		t.Fatalf("b1 = (%d, %v), want 0", b1, err)
	}
	_ = store.Upsert(WorktreeState{WorktreeRef: WorktreeRef{Root: "/repo/wt-1", Slug: "wt_1", PortBlock: b1}})
	b2, err := store.AllocatePortBlock("/repo/wt-2")
	if err != nil || b2 != 1 {
		t.Fatalf("b2 = (%d, %v), want 1", b2, err)
	}
	_ = store.Upsert(WorktreeState{WorktreeRef: WorktreeRef{Root: "/repo/wt-2", Slug: "wt_2", PortBlock: b2}})
	_ = store.Delete("/repo/wt-1")
	b3, err := store.AllocatePortBlock("/repo/wt-3")
	if err != nil || b3 != 0 {
		t.Fatalf("reused freed port block b3 = (%d, %v), want 0", b3, err)
	}
}
