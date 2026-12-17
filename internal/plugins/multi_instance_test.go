package plugins

import (
	"context"
	"maps"
	"testing"
)

func TestMultiInstancePGTemplateResolution(t *testing.T) {
	t.Parallel()

	reg := NewDefaultRegistry()
	blocks := map[string]any{
		"pg-template": map[string]any{
			"host":        "127.0.0.1",
			"port":        5432,
			"template_db": "main_tpl",
		},
		"pg-template-analytics": map[string]any{
			"type":        "pg-template",
			"host":        "127.0.0.1",
			"port":        5433,
			"template_db": "analytics_tpl",
			"env_prefix":  "ANALYTICS_",
			"db_prefix":   "analytics",
		},
	}

	plugs, cfgs, err := reg.Resolve(blocks)
	if err != nil {
		t.Fatalf("Resolve multi-instance pg-template failed: %v", err)
	}
	if len(plugs) != 2 || len(cfgs) != 2 {
		t.Fatalf("got %d plugins, want 2", len(plugs))
	}

	wt := WorktreeRef{Repo: "acme-app", Name: "feat-multi", Slug: "feat_multi"}
	envAll := make(map[string]string)
	for _, p := range plugs {
		env, envErr := p.Env(context.Background(), wt)
		if envErr != nil {
			t.Fatalf("Env(%s): %v", p.Name(), envErr)
		}
		maps.Copy(envAll, env)
	}

	if envAll["PGDATABASE"] != "wt_feat_multi" || envAll["PGPORT"] != "5432" {
		t.Errorf("primary pg env unexpected: %+v", envAll)
	}
	if envAll["ANALYTICS_PGDATABASE"] != "analytics_wt_feat_multi" || envAll["ANALYTICS_PGPORT"] != "5433" {
		t.Errorf("secondary pg env unexpected: %+v", envAll)
	}
}

func TestApplyEnvMap(t *testing.T) {
	t.Parallel()

	base := map[string]string{
		"PGHOST":       "127.0.0.1",
		"PGPORT":       "5432",
		"PGUSER":       "postgres",
		"PGDATABASE":   "wt_feat_a",
		"DATABASE_URL": "postgresql://postgres:postgres@127.0.0.1:5432/wt_feat_a",
	}

	t.Run("maps valid keys", func(t *testing.T) {
		t.Parallel()
		cfg := PluginConfig{
			"env_map": map[string]any{
				"POSTGRES_HOST": "PGHOST",
				"POSTGRES_PORT": "PGPORT",
				"POSTGRES_DB":   "PGDATABASE",
				"POSTGRES_USER": "PGUSER",
			},
		}
		got, err := ApplyEnvMap(base, cfg)
		if err != nil {
			t.Fatalf("ApplyEnvMap: %v", err)
		}
		if got["POSTGRES_DB"] != "wt_feat_a" || got["POSTGRES_HOST"] != "127.0.0.1" || got["PGDATABASE"] != "wt_feat_a" {
			t.Fatalf("unexpected mapped env: %+v", got)
		}
	})

	t.Run("rejects unknown source key visibly", func(t *testing.T) {
		t.Parallel()
		cfg := PluginConfig{
			"env_map": map[string]any{
				"POSTGRES_DB": "PGDATABSE", // intentional typo
			},
		}
		if _, err := ApplyEnvMap(base, cfg); err == nil {
			t.Fatal("expected error for unknown source key")
		}
	})

	t.Run("rejects invalid destination variable name", func(t *testing.T) {
		t.Parallel()
		cfg := PluginConfig{
			"env_map": map[string]any{
				"BAD-NAME": "PGDATABASE",
			},
		}
		if _, err := ApplyEnvMap(base, cfg); err == nil {
			t.Fatal("expected error for invalid env key")
		}
	})
}
