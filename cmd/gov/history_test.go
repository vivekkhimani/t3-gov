package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/vivekkhimani/t3-gov/internal/history"
)

func TestHistoryCLI(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", dir)
	var out, stderr bytes.Buffer
	invoke := func(args ...string) int {
		t.Helper()
		out.Reset()
		return run(t.Context(), args, &out, &stderr, fakeOSAdapter{})
	}
	if invoke("history", "enable") != 0 {
		t.Fatal(stderr.String())
	}
	if invoke("run", "--socket", filepath.Join(dir, "missing"), "--", "echo", "sensitive-project") != 0 {
		t.Fatal(stderr.String())
	}
	if invoke("history", "--json") != 0 {
		t.Fatal(stderr.String())
	}
	var r history.Report
	if err := json.Unmarshal(out.Bytes(), &r); err != nil || r.Total.Commands != 1 || r.Total.Failures != 0 || bytes.Contains(out.Bytes(), []byte("sensitive-project")) || bytes.Contains(out.Bytes(), []byte(dir)) {
		t.Fatalf("unexpected history: %s", out.String())
	}
	if invoke("history", "--offset", "7") != 0 || !bytes.Contains(out.Bytes(), []byte("No observations")) {
		t.Fatal(out.String())
	}
}
