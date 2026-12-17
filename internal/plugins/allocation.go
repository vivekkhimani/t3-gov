package plugins

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// Lock serializes one checkout or service. The OS releases the lock on process exit.
// The empty key is reserved for short state-file read/modify/write operations.
func (s *StateStore) Lock(key string) (*os.File, error) {
	return s.lock(key, syscall.LOCK_EX)
}

// Use keeps explicitly managed commands from racing with checkout changes.
func (s *StateStore) Use(root string) (*os.File, error) {
	return s.lock(root, syscall.LOCK_SH)
}

// TryDestroy refuses to wait behind active commands and then unexpectedly delete their data.
func (s *StateStore) TryDestroy(root string) (*os.File, error) {
	return s.lock(root, syscall.LOCK_EX|syscall.LOCK_NB)
}

func (s *StateStore) lock(key string, mode int) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
		return nil, err
	}
	path := fmt.Sprintf("%s.%x.lock", s.path, sha256.Sum256([]byte(key)))
	//nolint:gosec // generated filename in the user's private state directory
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), mode); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// Reserve returns a previous allocation only for the same checkout and plugin configuration.
// Callers hold the checkout lock until provisioning or teardown has finished.
func (s *StateStore) Reserve(ref WorktreeRef, blocks map[string]any, envFile string, create bool) (WorktreeState, error) {
	var zero WorktreeState
	if !filepath.IsLocal(envFile) || filepath.Base(envFile) != envFile || envFile == "." {
		return zero, errors.New("expected an environment file name inside the checkout")
	}
	raw, err := json.Marshal(blocks)
	if err != nil {
		return zero, err
	}
	fingerprint := fmt.Sprintf("%x", sha256.Sum256(raw))
	var stat syscall.Stat_t
	if err = syscall.Stat(ref.Root, &stat); err != nil {
		return zero, err
	}
	identity := fmt.Sprintf("%d:%d", stat.Dev, stat.Ino)
	lock, err := s.Lock("")
	if err != nil {
		return zero, err
	}
	defer func() { _ = lock.Close() }()
	saved, ok, err := s.Get(ref.Root)
	if err != nil {
		return zero, err
	}
	if ok {
		if saved.Owner == "" || saved.Checkout != identity || saved.ConfigHash != fingerprint || saved.EnvFile != envFile {
			return zero, fmt.Errorf("allocation mismatch or legacy state at %s; review the saved checkout, plugin settings and env file before retrying", ref.Root)
		}
		return saved, nil
	}
	if !create {
		return zero, fmt.Errorf("no recorded allocation for %s", ref.Root)
	}
	if _, err = os.Lstat(filepath.Join(ref.Root, envFile)); !os.IsNotExist(err) {
		return zero, fmt.Errorf("cannot claim existing or unreadable %s", envFile)
	}
	ref.PortBlock, err = s.AllocatePortBlock(ref.Root)
	if err != nil {
		return zero, err
	}
	var id [12]byte
	if _, err := rand.Read(id[:]); err != nil {
		return zero, err
	}
	ref.Owner = hex.EncodeToString(id[:])
	slug := Slugify(ref.Name)
	ref.Slug = slug[:min(len(slug), 11)] + "_" + ref.Owner[:20]
	saved = WorktreeState{WorktreeRef: ref, Checkout: identity, ConfigHash: fingerprint, EnvFile: envFile, Phase: "preparing"}
	return saved, s.upsert(saved)
}
