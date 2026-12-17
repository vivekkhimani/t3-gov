package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadSeamindExampleConfig(t *testing.T) {
	t.Parallel()

	examplePath := filepath.Join("..", "..", "examples", "seamind.gov.toml")
	cfg, err := Load("", examplePath)
	if err != nil {
		t.Fatalf("Load(seamind.gov.toml) failed: %v", err)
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
		t.Fatal("expected plugins parsed from seamind.gov.toml")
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
