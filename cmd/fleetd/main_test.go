package main

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
)

func TestFleetdCLI(t *testing.T) {
	t.Parallel()

	t.Run("version json", func(t *testing.T) {
		t.Parallel()
		var out, errBuf bytes.Buffer
		if code := run(context.Background(), []string{"version", "--json"}, &out, &errBuf); code != 0 {
			t.Fatalf("exit=%d stderr=%s", code, errBuf.String())
		}
		var m map[string]string
		if err := json.Unmarshal(out.Bytes(), &m); err != nil {
			t.Fatalf("invalid json: %v", err)
		}
		if m["binary"] != "fleetd" {
			t.Fatalf("binary=%q, want fleetd", m["binary"])
		}
	})

	t.Run("help exits 0", func(t *testing.T) {
		t.Parallel()
		var out, errBuf bytes.Buffer
		if code := run(context.Background(), []string{"--help"}, &out, &errBuf); code != 0 {
			t.Fatalf("exit=%d", code)
		}
	})

	t.Run("unknown command exits 2", func(t *testing.T) {
		t.Parallel()
		var out, errBuf bytes.Buffer
		if code := run(context.Background(), []string{"bogus"}, &out, &errBuf); code != 2 {
			t.Fatalf("exit=%d, want 2", code)
		}
	})
}

func TestPrototypeCannotClaimOrStop(t *testing.T) {
	for _, name := range []string{"worker", "hub"} {
		var out, errOut bytes.Buffer
		if run(t.Context(), []string{name, "--once", "--ddb-table", "test"}, &out, &errOut) == 0 || !bytes.Contains(errOut.Bytes(), []byte("disabled")) {
			t.Fatalf("unexpected %s result %s", name, errOut.String())
		}
	}
}
