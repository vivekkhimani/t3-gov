package mcpmux

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// TestHelperMockMCPBackend acts as a minimal JSON-RPC 2.0 stdio MCP server
// returning its own OS PID so tests can prove 4 clients share 1 backend process.
func TestHelperMockMCPBackend(t *testing.T) {
	if os.Getenv("T3GOV_MOCK_MCP_BACKEND") != "1" {
		return
	}
	pid := os.Getpid()
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		var req struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil || len(req.ID) == 0 {
			continue
		}
		var result any
		if req.Method == "initialize" {
			result = map[string]any{
				"protocolVersion": "2025-03-26",
				"serverInfo":      map[string]any{"name": "mock-mcp", "pid": pid},
			}
		} else {
			result = map[string]any{
				"pid":    pid,
				"method": req.Method,
				"params": req.Params,
			}
		}
		resp, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  result,
		})
		_, _ = fmt.Fprintln(os.Stdout, string(resp))
	}
}

func TestFourParallelSessionsShareOneMCPBackend(t *testing.T) {
	t.Setenv("T3GOV_MOCK_MCP_BACKEND", "1")

	// Short path in /tmp to respect macOS 104-byte Unix socket limit.
	//nolint:usetesting // t.TempDir() path exceeds 104-byte Darwin Unix socket limit
	dir, err := os.MkdirTemp("/tmp", "t3mux-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	sock := filepath.Join(dir, "mux.sock")
	srv, err := NewServer(sock, []string{os.Args[0], "-test.run=^TestHelperMockMCPBackend$"})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	ctx := context.Background()
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	wantPID := srv.BackendPID()
	if wantPID <= 0 {
		t.Fatalf("invalid backend pid: %d", wantPID)
	}

	const sessions = 4
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		pids = make(map[int]int)
	)

	for i := range sessions {
		wg.Add(1)
		go func(sessionIdx int) {
			defer wg.Done()
			var d net.Dialer
			conn, dialErr := d.DialContext(ctx, "unix", sock)
			if dialErr != nil {
				t.Errorf("session %d dial: %v", sessionIdx, dialErr)
				return
			}
			defer func() { _ = conn.Close() }()

			reader := bufio.NewScanner(conn)
			// 1. Send initialize with integer ID 1.
			_, _ = fmt.Fprintf(conn, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`+"\n")
			if !reader.Scan() {
				t.Errorf("session %d no initialize response", sessionIdx)
				return
			}
			var initMsg struct {
				ID     int `json:"id"`
				Result struct {
					ProtocolVersion string `json:"protocolVersion"`
				} `json:"result"`
			}
			if unmErr := json.Unmarshal(reader.Bytes(), &initMsg); unmErr != nil || initMsg.ID != 1 || initMsg.Result.ProtocolVersion == "" {
				t.Errorf("session %d bad initialize response: %s (%v)", sessionIdx, reader.Text(), unmErr)
				return
			}

			// 2. Send a tool call with session-specific string ID.
			reqID := fmt.Sprintf("sess-%d-call", sessionIdx)
			_, _ = fmt.Fprintf(conn, `{"jsonrpc":"2.0","id":%q,"method":"tools/list","params":{"session":%d}}`+"\n", reqID, sessionIdx)
			if !reader.Scan() {
				t.Errorf("session %d no tools/list response", sessionIdx)
				return
			}
			var toolMsg struct {
				ID     string `json:"id"`
				Result struct {
					PID int `json:"pid"`
				} `json:"result"`
			}
			if unmErr := json.Unmarshal(reader.Bytes(), &toolMsg); unmErr != nil {
				t.Errorf("session %d decode tools/list: %v", sessionIdx, unmErr)
				return
			}
			if toolMsg.ID != reqID {
				t.Errorf("session %d id mismatch: got %q, want %q", sessionIdx, toolMsg.ID, reqID)
			}
			mu.Lock()
			pids[toolMsg.Result.PID]++
			mu.Unlock()
		}(i)
	}
	wg.Wait()

	if len(pids) != 1 || pids[wantPID] != sessions {
		t.Fatalf("expected all %d sessions to share 1 backend PID (%d), got %+v", sessions, wantPID, pids)
	}
}
