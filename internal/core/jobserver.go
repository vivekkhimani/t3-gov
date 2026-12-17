package core

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
)

// Jobserver manages a standalone POSIX GNU Make jobserver FIFO so parallel
// make/cargo/ninja builds share a bounded CPU token pool cooperatively.
type Jobserver struct {
	path   string
	tokens int
	rwFile *os.File // kept open O_RDWR so writers/readers never hit EOF/ENXIO
}

// StartJobserver creates a mode-0600 FIFO at path pre-loaded with tokens bytes.
// If tokens <= 0, defaults to max(NumCPU - 2, 1).
func StartJobserver(path string, tokens int) (*Jobserver, error) {
	if tokens <= 0 {
		tokens = max(runtime.NumCPU()-2, 1)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("creating jobserver dir: %w", err)
	}
	_ = os.Remove(path)
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		return nil, fmt.Errorf("creating jobserver fifo %s: %w", path, err)
	}

	// Open O_RDWR|O_NONBLOCK so writing initial tokens never blocks waiting for a reader.
	//nolint:gosec // path is created inside ~/.local/run or test temp dir
	f, err := os.OpenFile(path, os.O_RDWR|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		_ = os.Remove(path)
		return nil, fmt.Errorf("opening jobserver fifo: %w", err)
	}

	payload := bytes.Repeat([]byte{'+'}, tokens)
	if _, err := f.Write(payload); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return nil, fmt.Errorf("seeding %d jobserver tokens: %w", tokens, err)
	}

	return &Jobserver{
		path:   path,
		tokens: tokens,
		rwFile: f,
	}, nil
}

// Path returns the filesystem path of the FIFO for `--jobserver-auth=fifo:<path>`.
func (j *Jobserver) Path() string {
	if j == nil {
		return ""
	}
	return j.path
}

// Tokens returns the configured token count.
func (j *Jobserver) Tokens() int {
	if j == nil {
		return 0
	}
	return j.tokens
}

// Close closes the FIFO handle and removes the FIFO file.
func (j *Jobserver) Close() error {
	if j == nil {
		return nil
	}
	var err error
	if j.rwFile != nil {
		err = j.rwFile.Close()
	}
	_ = os.Remove(j.path)
	return err
}
