package config

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadFullstackMonorepoExampleConfig(t *testing.T) {
	t.Parallel()

	examplePath := filepath.Join("..", "..", "examples", "fullstack-monorepo", "gov.toml")
	cfg, err := Load("", examplePath)
	if err != nil {
		t.Fatalf("Load(fullstack-monorepo/gov.toml) failed: %v", err)
	}
	if cfg.Host.MaxReservedRAMRatio != 0.75 {
		t.Errorf("MaxReservedRAMRatio = %.2f, want 0.75", cfg.Host.MaxReservedRAMRatio)
	}
	if cfg.Host.IdleDevServerTTL.Duration != 20*time.Minute {
		t.Errorf("IdleDevServerTTL = %v, want 20m", cfg.Host.IdleDevServerTTL.Duration)
	}
	if cfg.Classes["browser-e2e"].MaxConcurrent != 1 || cfg.Classes["browser-e2e"].EstRAMMB != 3500 {
		t.Errorf("unexpected browser-e2e class: %+v", cfg.Classes["browser-e2e"])
	}
	if cfg.Classes["compose-guard"].Action != "redirect" {
		t.Errorf("compose-guard action = %q, want redirect", cfg.Classes["compose-guard"].Action)
	}
	if len(cfg.Plugins) == 0 {
		t.Fatal("expected plugins parsed from fullstack-monorepo/gov.toml")
	}
}

func TestValidateRejectsForbiddenAndInvalidValues(t *testing.T) {
	t.Parallel()

	t.Run("taskpolicy forbidden", func(t *testing.T) {
		t.Parallel()
		cfg := Default()
		cfg.Host.OverflowMode = "taskpolicy"
		if err := cfg.Validate(); err == nil {
			t.Fatal("expected error when overflow_mode=taskpolicy")
		}
	})

	t.Run("invalid RAM ratio", func(t *testing.T) {
		t.Parallel()
		cfg := Default()
		cfg.Host.MaxReservedRAMRatio = 1.2
		if err := cfg.Validate(); err == nil {
			t.Fatal("expected error for ratio > 0.95")
		}
	})

	t.Run("redirect requires message", func(t *testing.T) {
		t.Parallel()
		cfg := Default()
		cfg.Classes["bad"] = ClassConfig{Match: []string{"foo"}, Action: "redirect"}
		if err := cfg.Validate(); err == nil {
			t.Fatal("expected error for redirect without message")
		}
	})
}

func TestLoaderHotReloadOnMtimeChange(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	repoFile := filepath.Join(dir, "gov.toml")

	initial := `version = 1
[host]
max_reserved_ram_ratio = 0.70
`
	if err := os.WriteFile(repoFile, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	loader := NewLoader("", repoFile)
	cfg1, err := loader.Current()
	if err != nil {
		t.Fatalf("first Current() failed: %v", err)
	}
	if cfg1.Host.MaxReservedRAMRatio != 0.70 {
		t.Fatalf("ratio = %.2f, want 0.70", cfg1.Host.MaxReservedRAMRatio)
	}

	// Update file and bump mtime explicitly so test never depends on filesystem clock granularity.
	updated := `version = 1
[host]
max_reserved_ram_ratio = 0.80
`
	if writeErr := os.WriteFile(repoFile, []byte(updated), 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	future := time.Now().Add(2 * time.Second)
	if chtimesErr := os.Chtimes(repoFile, future, future); chtimesErr != nil {
		t.Fatal(chtimesErr)
	}

	cfg2, err := loader.Current()
	if err != nil {
		t.Fatalf("second Current() failed: %v", err)
	}
	if cfg2.Host.MaxReservedRAMRatio != 0.80 {
		t.Fatalf("ratio after reload = %.2f, want 0.80", cfg2.Host.MaxReservedRAMRatio)
	}
}

func TestAllExamplesValidate(t *testing.T) {
	t.Parallel()

	examplesDir := filepath.Join("..", "..", "examples")
	var tomlCount, t3JSONCount int

	err := filepath.WalkDir(examplesDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		base := filepath.Base(path)
		switch {
		case base == "gov.toml" || strings.HasSuffix(base, ".gov.toml"):
			tomlCount++
			cfg, loadErr := Load("", path)
			if loadErr != nil {
				t.Errorf("example %s failed Load/Validate: %v", path, loadErr)
				return nil
			}
			if len(cfg.Classes) == 0 {
				t.Errorf("example %s defines zero classes", path)
			}
		case base == "t3.json" || strings.HasSuffix(base, ".t3.json"):
			t3JSONCount++
			raw, readErr := os.ReadFile(path)
			if readErr != nil {
				t.Errorf("read %s: %v", path, readErr)
				return nil
			}
			var parsed struct {
				Scripts []struct {
					ID      string `json:"id"`
					Command string `json:"command"`
				} `json:"scripts"`
			}
			if unmarshalErr := json.Unmarshal(raw, &parsed); unmarshalErr != nil {
				t.Errorf("example %s invalid JSON: %v", path, unmarshalErr)
				return nil
			}
			if len(parsed.Scripts) == 0 {
				t.Errorf("example %s has empty scripts array", path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk examples: %v", err)
	}
	if tomlCount < 5 || t3JSONCount < 5 {
		t.Fatalf("expected at least 5 gov.toml and 5 t3.json examples, found toml=%d json=%d", tomlCount, t3JSONCount)
	}
}

func TestFindRepoConfigFallsBackToMainWorktreeRepo(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	mainRepo := filepath.Join(tmp, "my-app")
	wtGitDir := filepath.Join(mainRepo, ".git", "worktrees", "feat-a")
	wtDir := filepath.Join(tmp, "worktrees", "feat-a")

	if err := os.MkdirAll(wtGitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(wtDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	mainGov := filepath.Join(mainRepo, "gov.toml")
	if err := os.WriteFile(mainGov, []byte("version = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtDir, ".git"), []byte("gitdir: "+wtGitDir+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	got := FindRepoConfig(filepath.Join(wtDir, "sub"))
	if got != mainGov {
		t.Fatalf("FindRepoConfig(worktree subdir) = %q, want %q", got, mainGov)
	}

	// If the worktree itself has a gov.toml, worktree-local wins over main repo.
	wtGov := filepath.Join(wtDir, "gov.toml")
	if err := os.WriteFile(wtGov, []byte("version = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if gotLocal := FindRepoConfig(filepath.Join(wtDir, "sub")); gotLocal != wtGov {
		t.Fatalf("FindRepoConfig(worktree with own gov.toml) = %q, want %q", gotLocal, wtGov)
	}
}

func TestT3CheckoutLifecycle(t *testing.T) {
	files, err := filepath.Glob("../../examples/*/t3.json")
	if err != nil || len(files) < 5 {
		t.Fatalf("example files: %v, %v", files, err)
	}
	for _, name := range append(files, "generated") {
		raw := []byte(GenerateT3JSON())
		if name != "generated" {
			raw, err = os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
		}
		var doc struct {
			Scripts []struct {
				Command             string
				RunOnWorktreeCreate bool
				Async               *bool
			}
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		setups := 0
		for _, s := range doc.Scripts {
			if strings.Contains(s.Command, "gov wt down") {
				t.Errorf("%s: destructive action", name)
			}
			if s.RunOnWorktreeCreate {
				setups++
				if s.Command != "gov wt up" || s.Async == nil || *s.Async {
					t.Errorf("%s: setup must block", name)
				}
			}
		}
		if setups != 1 {
			t.Errorf("%s: got %d setup actions", name, setups)
		}
	}
}
