package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDetectRepoAndGenerateValidGovTOML(t *testing.T) {
	t.Parallel()

	t.Run("multi-service monorepo with dual postgres", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()

		compose := `services:
  postgres:
    image: postgres:17-alpine
    ports:
      - "5432:5432"
  analytics-postgres:
    image: postgres:18-alpine
    ports:
      - "127.0.0.1:5433:5432"
  clickhouse:
    image: clickhouse/clickhouse-server:24.8
    ports:
      - "8123:8123"
  valkey:
    image: valkey/valkey:8-alpine
    ports:
      - "6379:6379"
  api:
    build: ./backend
`
		if err := os.WriteFile(filepath.Join(dir, "docker-compose.yml"), []byte(compose), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "package-lock.json"), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		pkgJSON := `{"devDependencies":{"@playwright/test":"1.50.0","next":"16.0.0","storybook":"8.0.0"}}`
		if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(pkgJSON), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "pyproject.toml"), []byte("[project]\nname='api'\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		st := DetectRepo(dir)
		if len(st.Services) != 4 {
			t.Fatalf("detected %d compose services, want 4: %+v", len(st.Services), st.Services)
		}
		if !st.HasPlaywright || !st.HasStorybook || !st.HasNextOrVite || !st.HasPython {
			t.Fatalf("incomplete stack detection: %+v", st)
		}

		tomlText := GenerateGovTOML(st)
		outPath := filepath.Join(dir, "gov.toml")
		if err := os.WriteFile(outPath, []byte(tomlText), 0o600); err != nil {
			t.Fatal(err)
		}

		// Generated gov.toml MUST pass config.Load + Validate cleanly!
		cfg, err := Load("", outPath)
		if err != nil {
			t.Fatalf("generated gov.toml invalid: %v\n---\n%s", err, tomlText)
		}
		if _, ok := cfg.Classes["browser-e2e"]; !ok {
			t.Errorf("missing browser-e2e class")
		}
		if _, ok := cfg.Classes["compose-guard"]; !ok {
			t.Errorf("missing compose-guard class")
		}
		if !strings.Contains(tomlText, `type = "pg-template"`) {
			t.Errorf("expected multi-instance secondary pg-template block in:\n%s", tomlText)
		}
		// Primary [plugins.pg-template] must pick `postgres` (port 5432) ahead of alphabetically earlier `analytics-postgres` (5433).
		if !strings.Contains(tomlText, "[plugins.pg-template]\nhost = \"127.0.0.1\"\nport = 5432\n") {
			t.Errorf("expected primary pg-template to bind port 5432, got:\n%s", tomlText)
		}
	})

	t.Run("go repo", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/app\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		st := DetectRepo(dir)
		if !st.HasGo {
			t.Fatal("expected HasGo=true")
		}
		tomlText := GenerateGovTOML(st)
		outPath := filepath.Join(dir, "gov.toml")
		if err := os.WriteFile(outPath, []byte(tomlText), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load("", outPath)
		if err != nil {
			t.Fatalf("Load generated go gov.toml failed: %v", err)
		}
		if _, ok := cfg.Classes["go-test"]; !ok {
			t.Errorf("expected go-test class")
		}
	})
}
