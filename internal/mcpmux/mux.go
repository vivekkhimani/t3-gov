// Package mcpmux implements a shared stdio JSON-RPC 2.0 multiplexer (`gov mcp-mux`)
// so N parallel standalone coding-harness sessions share 1 persistent backend process
// per stateless stdio MCP server instead of spawning N duplicates.
package mcpmux

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// SocketPathForCommand returns a deterministic short Unix socket path under baseDir
// for a given MCP backend command + args (stays well under macOS 104-byte SUN_LEN).
func SocketPathForCommand(baseDir string, cmdArgs []string) string {
	h := sha256.Sum256([]byte(strings.Join(cmdArgs, "\x00")))
	return filepath.Join(baseDir, "mcpmux-"+hex.EncodeToString(h[:4])+".sock")
}

type pendingReq struct {
	client *muxClient
	origID json.RawMessage
}

type muxClient struct {
	id      uint64
	conn    net.Conn
	writeMu sync.Mutex
}

func (c *muxClient) writeLine(line []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	buf := make([]byte, len(line)+1)
	copy(buf, line)
	buf[len(line)] = '\n'
	_, err := c.conn.Write(buf)
	return err
}

// Server owns 1 persistent stdio MCP backend process and multiplexes N Unix-socket clients.
type Server struct {
	socketPath string
	cmdArgs    []string

	cmd     *exec.Cmd
	stdin   io.WriteCloser
	stdout  io.ReadCloser
	stdinMu sync.Mutex

	ln       net.Listener
	nextCID  atomic.Uint64
	nextSeq  atomic.Uint64
	mu       sync.Mutex
	clients  map[uint64]*muxClient
	pending  map[string]pendingReq
	initResp json.RawMessage // cached `initialize` result for subsequent clients
	initDone chan struct{}
	initOnce sync.Once

	wg       sync.WaitGroup
	stopOnce sync.Once
	cancel   context.CancelFunc
}

// NewServer constructs a mux server for cmdArgs listening at socketPath.
func NewServer(socketPath string, cmdArgs []string) (*Server, error) {
	if len(cmdArgs) == 0 {
		return nil, errors.New("mcpmux: backend command is required")
	}
	return &Server{
		socketPath: filepath.Clean(socketPath),
		cmdArgs:    cmdArgs,
		clients:    make(map[uint64]*muxClient),
		pending:    make(map[string]pendingReq),
		initDone:   make(chan struct{}),
	}, nil
}

// Start spawns the single backend process and binds the mode-0600 Unix socket.
func (s *Server) Start(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel

	//nolint:gosec // socketPath is cleaned in NewServer and lives in ~/.local/run or CLI-specified socket path
	if err := os.MkdirAll(filepath.Dir(s.socketPath), 0o700); err != nil {
		cancel()
		return fmt.Errorf("mcpmux: creating socket dir: %w", err)
	}
	//nolint:gosec // removing stale local Unix socket at cleaned socketPath
	_ = os.Remove(s.socketPath)

	//nolint:gosec // mcp-mux intentionally launches the user-configured stdio MCP backend executable
	cmd := exec.CommandContext(runCtx, s.cmdArgs[0], s.cmdArgs[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return fmt.Errorf("mcpmux: stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return fmt.Errorf("mcpmux: stdout pipe: %w", err)
	}
	cmd.Stderr = io.Discard

	if startErr := cmd.Start(); startErr != nil {
		cancel()
		return fmt.Errorf("mcpmux: starting backend %q: %w", s.cmdArgs[0], startErr)
	}
	s.cmd = cmd
	s.stdin = stdin
	s.stdout = stdout

	var lc net.ListenConfig
	ln, err := lc.Listen(runCtx, "unix", s.socketPath)
	if err != nil {
		cancel()
		_ = cmd.Wait()
		return fmt.Errorf("mcpmux: listen %s: %w", s.socketPath, err)
	}
	//nolint:gosec // tightening socket permissions to 0600 at cleaned socketPath
	if err := os.Chmod(s.socketPath, 0o600); err != nil {
		_ = ln.Close()
		cancel()
		_ = cmd.Wait()
		return fmt.Errorf("mcpmux: chmod 0600: %w", err)
	}
	s.ln = ln

	s.wg.Add(2)
	go s.readBackendLoop()
	go s.acceptLoop(runCtx)
	return nil
}

// BackendPID returns the PID of the single shared backend process.
func (s *Server) BackendPID() int {
	if s.cmd == nil || s.cmd.Process == nil {
		return 0
	}
	return s.cmd.Process.Pid
}

// Close stops accepting clients, terminates the backend process group, and removes the socket.
func (s *Server) Close() error {
	var err error
	s.stopOnce.Do(func() {
		if s.cancel != nil {
			s.cancel()
		}
		if s.ln != nil {
			err = s.ln.Close()
		}
		s.mu.Lock()
		for _, c := range s.clients {
			_ = c.conn.Close()
		}
		s.mu.Unlock()
		if s.stdin != nil {
			_ = s.stdin.Close()
		}
		if s.cmd != nil && s.cmd.Process != nil {
			_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGTERM)
			_ = s.cmd.Wait()
		}
		s.wg.Wait()
		//nolint:gosec // removing own Unix socket at cleaned socketPath on shutdown
		_ = os.Remove(s.socketPath)
	})
	return err
}

func (s *Server) acceptLoop(ctx context.Context) {
	defer s.wg.Done()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		cid := s.nextCID.Add(1)
		cl := &muxClient{id: cid, conn: conn}
		s.mu.Lock()
		s.clients[cid] = cl
		s.mu.Unlock()

		s.wg.Add(1)
		go s.serveClient(cl)
	}
}

func (s *Server) serveClient(cl *muxClient) {
	defer s.wg.Done()
	defer func() {
		_ = cl.conn.Close()
		s.mu.Lock()
		delete(s.clients, cl.id)
		for k, p := range s.pending {
			if p.client.id == cl.id {
				delete(s.pending, k)
			}
		}
		s.mu.Unlock()
	}()

	sc := bufio.NewScanner(cl.conn)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		s.handleClientMessage(cl, line)
	}
}

func (s *Server) handleClientMessage(cl *muxClient, raw []byte) {
	var msg map[string]json.RawMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		return
	}

	var method string
	if mRaw, ok := msg["method"]; ok {
		_ = json.Unmarshal(mRaw, &method)
	}

	origID, hasID := msg["id"]
	if !hasID {
		// Notification (e.g. notifications/initialized) — only forward first initialized.
		if method == "notifications/initialized" {
			s.mu.Lock()
			hasCached := len(s.initResp) > 0
			s.mu.Unlock()
			if hasCached {
				return
			}
		}
		s.writeBackend(raw)
		return
	}

	// Serve cached `initialize` response to subsequent clients so backend isn't re-initialized.
	if method == "initialize" {
		s.mu.Lock()
		cached := s.initResp
		s.mu.Unlock()
		if len(cached) > 0 {
			s.replyWithOriginalID(cl, cached, origID)
			return
		}
	}

	muxID := fmt.Sprintf("c%d:%d", cl.id, s.nextSeq.Add(1))
	muxIDJSON, _ := json.Marshal(muxID)

	s.mu.Lock()
	s.pending[muxID] = pendingReq{client: cl, origID: append(json.RawMessage(nil), origID...)}
	s.mu.Unlock()

	msg["id"] = muxIDJSON
	rewritten, err := json.Marshal(msg)
	if err != nil {
		return
	}
	s.writeBackend(rewritten)
}

func (s *Server) readBackendLoop() {
	defer s.wg.Done()
	sc := bufio.NewScanner(s.stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var msg map[string]json.RawMessage
		if err := json.Unmarshal(line, &msg); err != nil {
			continue
		}

		idRaw, hasID := msg["id"]
		if !hasID {
			// Broadcast server-initiated notifications to all connected clients.
			s.mu.Lock()
			for _, cl := range s.clients {
				_ = cl.writeLine(line)
			}
			s.mu.Unlock()
			continue
		}

		var muxID string
		if err := json.Unmarshal(idRaw, &muxID); err != nil {
			continue
		}

		s.mu.Lock()
		pend, ok := s.pending[muxID]
		delete(s.pending, muxID)
		// Cache first initialize result (identified by serverInfo/protocolVersion in result).
		if ok && len(s.initResp) == 0 {
			if resRaw, hasRes := msg["result"]; hasRes && strings.Contains(string(resRaw), "protocolVersion") {
				s.initResp = append(json.RawMessage(nil), line...)
				s.initOnce.Do(func() { close(s.initDone) })
			}
		}
		s.mu.Unlock()

		if !ok {
			continue
		}
		s.replyWithOriginalID(pend.client, line, pend.origID)
	}
}

func (s *Server) replyWithOriginalID(cl *muxClient, backendLine []byte, origID json.RawMessage) {
	var msg map[string]json.RawMessage
	if err := json.Unmarshal(backendLine, &msg); err != nil {
		return
	}
	msg["id"] = origID
	out, err := json.Marshal(msg)
	if err != nil {
		return
	}
	_ = cl.writeLine(out)
}

func (s *Server) writeBackend(line []byte) {
	s.stdinMu.Lock()
	defer s.stdinMu.Unlock()
	if s.stdin == nil {
		return
	}
	buf := make([]byte, len(line)+1)
	copy(buf, line)
	buf[len(line)] = '\n'
	_, _ = s.stdin.Write(buf)
}

// BridgeStdio connects stdin/stdout to an existing mux server at socketPath.
func BridgeStdio(ctx context.Context, socketPath string, in io.Reader, out io.Writer) error {
	var d net.Dialer
	dialCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	conn, err := d.DialContext(dialCtx, "unix", socketPath)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	errCh := make(chan error, 2)
	go func() {
		_, copyErr := io.Copy(conn, in)
		if uc, ok := conn.(*net.UnixConn); ok {
			_ = uc.CloseWrite()
		}
		errCh <- copyErr
	}()
	go func() {
		_, copyErr := io.Copy(out, conn)
		errCh <- copyErr
	}()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case e := <-errCh:
		return e
	}
}
