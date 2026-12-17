package plugins

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParallelReservations(t *testing.T) {
	dir := t.TempDir()
	store := NewStateStore(filepath.Join(dir, "state.json"))
	type result struct {
		state WorktreeState
		err   error
	}
	results := make(chan result, 4)
	for _, name := range []string{"feature-a", "feature_a"} {
		root := filepath.Join(dir, name)
		if err := os.Mkdir(root, 0700); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			go func() {
				st, err := store.Reserve(WorktreeRef{Name: name, Root: root}, nil, ".env.gov", true)
				results <- result{st, err}
			}()
		}
	}
	byRoot := map[string]WorktreeState{}
	for range 4 {
		r := <-results
		if r.err != nil {
			t.Fatal(r.err)
		}
		for root, prev := range byRoot {
			if (root == r.state.Root) != (prev.Slug == r.state.Slug) || (root == r.state.Root) != (prev.PortBlock == r.state.PortBlock) {
				t.Fatalf("conflicting reservation %+v %+v", prev, r.state)
			}
		}
		byRoot[r.state.Root] = r.state
	}
	if len(byRoot) != 2 {
		t.Fatal("missing allocation")
	}
	for root, st := range byRoot {
		if err := os.Rename(root, root+".old"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(root, 0700); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Reserve(st.WorktreeRef, nil, ".env.gov", true); err == nil {
			t.Fatal("adopted replacement checkout")
		}
	}
}
