// Package core implements the govd local resource governor daemon, Unix socket
// NDJSON IPC protocol, and (in Slices 4–5) scheduling, deduplication, reaping,
// and memory-pressure watchdogs.
package core

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// RPCMethod names a newline-delimited JSON RPC request over govd.sock.
type RPCMethod string

const (
	MethodPing          RPCMethod = "ping"
	MethodSnapshot      RPCMethod = "snapshot"
	MethodShutdown      RPCMethod = "shutdown"
	MethodAcquireLease  RPCMethod = "acquire_lease"
	MethodRegisterPGID  RPCMethod = "register_pgid"
	MethodPublishOutput RPCMethod = "publish_output"
	MethodReleaseLease  RPCMethod = "release_lease"
)

// RPCRequest is a single NDJSON line sent from a CLI client to govd.
type RPCRequest struct {
	ID     string          `json:"id,omitempty"`
	Method RPCMethod       `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// RPCResponse is a single NDJSON line streamed back from govd to the client.
type RPCResponse struct {
	ID     string          `json:"id,omitempty"`
	Type   string          `json:"type"` // "ok" | "error" | "queued" | "granted" | "dedup" | "output" | "exit"
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// ClientConn wraps a persistent Unix socket connection with thread-safe NDJSON
// writing and a Done channel closed immediately upon client EOF/disconnect.
type ClientConn struct {
	ID      uint64
	raw     net.Conn
	writeMu sync.Mutex
	done    chan struct{}
	once    sync.Once
}

func newClientConn(id uint64, c net.Conn) *ClientConn {
	return &ClientConn{
		ID:   id,
		raw:  c,
		done: make(chan struct{}),
	}
}

// Send writes one newline-delimited JSON response to the client.
func (c *ClientConn) Send(resp RPCResponse) error {
	payload, err := json.Marshal(resp)
	if err != nil {
		return fmt.Errorf("marshaling rpc response: %w", err)
	}
	payload = append(payload, '\n')

	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if _, err := c.raw.Write(payload); err != nil {
		return fmt.Errorf("writing rpc response: %w", err)
	}
	return nil
}

// Done is closed when the client disconnects or the connection closes.
func (c *ClientConn) Done() <-chan struct{} {
	return c.done
}

// Close closes the underlying socket and signals Done.
func (c *ClientConn) Close() error {
	var closeErr error
	c.once.Do(func() {
		close(c.done)
		closeErr = c.raw.Close()
	})
	return closeErr
}

// RPCHandler processes one incoming request on a persistent ClientConn.
type RPCHandler func(ctx context.Context, conn *ClientConn, req RPCRequest)

// IPCServer serves newline-delimited JSON RPC over a mode-0600 Unix domain socket.
type IPCServer struct {
	socketPath string
	handler    RPCHandler
	onClose    func(connID uint64)

	ln       net.Listener
	nextID   atomic.Uint64
	mu       sync.RWMutex
	conns    map[uint64]*ClientConn
	wg       sync.WaitGroup
	stopOnce sync.Once
}

// NewIPCServer creates an IPCServer bound to socketPath.
func NewIPCServer(socketPath string, handler RPCHandler, onClose func(connID uint64)) *IPCServer {
	return &IPCServer{
		socketPath: socketPath,
		handler:    handler,
		onClose:    onClose,
		conns:      make(map[uint64]*ClientConn),
	}
}

// Listen recovers any stale socket, binds socketPath with 0600 permissions, and starts accepting.
func (s *IPCServer) Listen(ctx context.Context) error {
	dir := filepath.Dir(s.socketPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating socket dir %s: %w", dir, err)
	}

	if err := recoverStaleSocket(ctx, s.socketPath); err != nil {
		return err
	}

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "unix", s.socketPath)
	if err != nil {
		return fmt.Errorf("listening on %s: %w", s.socketPath, err)
	}
	if err := os.Chmod(s.socketPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(s.socketPath)
		return fmt.Errorf("chmod 0600 %s: %w", s.socketPath, err)
	}
	s.ln = ln

	s.wg.Add(1)
	go s.acceptLoop(ctx)
	return nil
}

// ErrDaemonAlreadyRunning indicates a live govd is already serving the socket.
var ErrDaemonAlreadyRunning = errors.New("govd is already running on this socket")

func recoverStaleSocket(ctx context.Context, socketPath string) error {
	if _, err := os.Lstat(socketPath); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	// Probe the existing socket with a Ping RPC; if a live govd answers, refuse to clobber it.
	dialCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	client, err := Dial(dialCtx, socketPath)
	if err == nil {
		_ = client.conn.SetDeadline(time.Now().Add(200 * time.Millisecond))
		resp, pingErr := client.Call(RPCRequest{ID: "probe", Method: MethodPing})
		_ = client.Close()
		if pingErr == nil && resp.Type == "ok" {
			return ErrDaemonAlreadyRunning
		}
	}
	// Socket is stale (e.g. unclean SIGKILL) — remove it safely.
	if rmErr := os.Remove(socketPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
		return fmt.Errorf("removing stale socket %s: %w", socketPath, rmErr)
	}
	return nil
}

func (s *IPCServer) acceptLoop(ctx context.Context) {
	defer s.wg.Done()
	for {
		raw, err := s.ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}

		id := s.nextID.Add(1)
		cc := newClientConn(id, raw)
		s.mu.Lock()
		s.conns[id] = cc
		s.mu.Unlock()

		s.wg.Add(1)
		go s.serveConn(ctx, cc)
	}
}

func (s *IPCServer) serveConn(ctx context.Context, cc *ClientConn) {
	defer s.wg.Done()
	defer func() {
		_ = cc.Close()
		s.mu.Lock()
		delete(s.conns, cc.ID)
		s.mu.Unlock()
		if s.onClose != nil {
			s.onClose(cc.ID)
		}
	}()

	scanner := bufio.NewScanner(cc.raw)
	// Allow up to 1 MiB NDJSON lines for large command/env payloads.
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var req RPCRequest
		if err := json.Unmarshal(line, &req); err != nil {
			_ = cc.Send(RPCResponse{Type: "error", Error: fmt.Sprintf("invalid json: %v", err)})
			continue
		}
		if s.handler != nil {
			s.handler(ctx, cc, req)
		}
	}
}

// ActiveConnections returns the count of live persistent client connections.
func (s *IPCServer) ActiveConnections() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.conns)
}

// Close stops accepting, closes all active client connections, waits for goroutines,
// and removes the socket file.
func (s *IPCServer) Close() error {
	var closeErr error
	s.stopOnce.Do(func() {
		if s.ln != nil {
			closeErr = s.ln.Close()
		}
		s.mu.RLock()
		conns := make([]*ClientConn, 0, len(s.conns))
		for _, c := range s.conns {
			conns = append(conns, c)
		}
		s.mu.RUnlock()
		for _, c := range conns {
			_ = c.Close()
		}
		s.wg.Wait()
		_ = os.Remove(s.socketPath)
	})
	return closeErr
}

// IPCClient talks NDJSON RPC to govd over a Unix domain socket.
type IPCClient struct {
	conn    net.Conn
	scanner *bufio.Scanner
	writeMu sync.Mutex
}

// Dial connects to govd at socketPath.
func Dial(ctx context.Context, socketPath string) (*IPCClient, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", socketPath)
	if err != nil {
		return nil, fmt.Errorf("connecting to govd at %s: %w", socketPath, err)
	}
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	return &IPCClient{conn: conn, scanner: sc}, nil
}

// Send writes a single NDJSON RPCRequest.
func (c *IPCClient) Send(req RPCRequest) error {
	payload, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("marshaling rpc request: %w", err)
	}
	payload = append(payload, '\n')
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.conn.Write(payload)
	return err
}

// Recv reads the next NDJSON RPCResponse from the daemon stream.
func (c *IPCClient) Recv() (RPCResponse, error) {
	if !c.scanner.Scan() {
		if err := c.scanner.Err(); err != nil {
			return RPCResponse{}, err
		}
		return RPCResponse{}, io.EOF
	}
	var resp RPCResponse
	if err := json.Unmarshal(c.scanner.Bytes(), &resp); err != nil {
		return RPCResponse{}, fmt.Errorf("decoding rpc response: %w", err)
	}
	return resp, nil
}

// Call sends one request and reads one response.
func (c *IPCClient) Call(req RPCRequest) (RPCResponse, error) {
	if err := c.Send(req); err != nil {
		return RPCResponse{}, err
	}
	return c.Recv()
}

// Close closes the underlying Unix socket connection.
func (c *IPCClient) Close() error {
	return c.conn.Close()
}
