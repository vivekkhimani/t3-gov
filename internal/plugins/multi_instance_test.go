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
