package core

import (
	"crypto/sha256"
	"encoding/hex"
	"sync"
)

// OutputChunk represents a live stdout/stderr chunk mirrored from a primary run
// to deduplicated subscribers.
type OutputChunk struct {
	Stream string `json:"stream"` // "stdout" | "stderr"
	Data   string `json:"data"`
}

// DedupEvent delivers either an output chunk or the terminal exit code.
type DedupEvent struct {
	Chunk    *OutputChunk
	Done     bool
	ExitCode int
}

// DedupKey uniquely identifies an idempotent read-only command execution.
type DedupKey struct {
	Repo    string
	TreeSHA string
	Command string
	EnvHash string
}

// String returns a compact collision-resistant hash key.
func (k DedupKey) String() string {
	h := sha256.New()
	_, _ = h.Write([]byte(k.Repo))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(k.TreeSHA))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(k.Command))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(k.EnvHash))
	return hex.EncodeToString(h.Sum(nil))
}

type dedupFlight struct {
	runID    string
	backlog  []OutputChunk
	subs     map[uint64]chan DedupEvent
	finished bool
	exitCode int
}

// DedupRegistry coalesces identical in-flight read-only runs (test, lint, typecheck)
// and mirrors live stdout/stderr + exit code to attached subscribers.
type DedupRegistry struct {
	mu      sync.Mutex
	flights map[string]*dedupFlight
	byRunID map[string]string // runID -> key string
	nextSub uint64
}

// NewDedupRegistry creates an empty DedupRegistry.
func NewDedupRegistry() *DedupRegistry {
	return &DedupRegistry{
		flights: make(map[string]*dedupFlight),
		byRunID: make(map[string]string),
	}
}

// DedupSubscription receives replayed backlog + live output + final exit code.
type DedupSubscription struct {
	RunID  string
	Events <-chan DedupEvent
	Cancel func()
}

// TryAttach checks whether an identical run is already in flight for key.
// If found, it returns a DedupSubscription receiving all prior buffered chunks
// plus live output until exit.
func (r *DedupRegistry) TryAttach(key DedupKey) (*DedupSubscription, bool) {
	if key.TreeSHA == "" || key.Command == "" {
		return nil, false
	}
	k := key.String()

	r.mu.Lock()
	defer r.mu.Unlock()

	f, ok := r.flights[k]
	if !ok || f.finished {
		return nil, false
	}

	r.nextSub++
	subID := r.nextSub
	ch := make(chan DedupEvent, len(f.backlog)+64)
	for i := range f.backlog {
		c := f.backlog[i]
		ch <- DedupEvent{Chunk: &c}
	}
	f.subs[subID] = ch

	return &DedupSubscription{
		RunID:  f.runID,
		Events: ch,
		Cancel: func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			if cur, exists := r.flights[k]; exists {
				if subCh, subExists := cur.subs[subID]; subExists {
					delete(cur.subs, subID)
					close(subCh)
				}
			}
		},
	}, true
}

// Register marks runID as the primary in-flight execution for key.
func (r *DedupRegistry) Register(key DedupKey, runID string) {
	if key.TreeSHA == "" || key.Command == "" || runID == "" {
		return
	}
	k := key.String()

	r.mu.Lock()
	defer r.mu.Unlock()

	r.flights[k] = &dedupFlight{
		runID: runID,
		subs:  make(map[uint64]chan DedupEvent),
	}
	r.byRunID[runID] = k
}

// Publish mirrors one stdout/stderr chunk from runID to all attached subscribers.
func (r *DedupRegistry) Publish(runID string, chunk OutputChunk) {
	r.mu.Lock()
	defer r.mu.Unlock()

	k, ok := r.byRunID[runID]
	if !ok {
		return
	}
	f, ok := r.flights[k]
	if !ok || f.finished {
		return
	}

	// Cap retained backlog at 512 chunks so long noisy runs stay bounded in memory.
	if len(f.backlog) < 512 {
		f.backlog = append(f.backlog, chunk)
	}
	c := chunk
	ev := DedupEvent{Chunk: &c}
	for _, ch := range f.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

// Finish completes runID, delivers exitCode to all subscribers, and removes the flight.
func (r *DedupRegistry) Finish(runID string, exitCode int) {
	r.mu.Lock()
	defer r.mu.Unlock()

	k, ok := r.byRunID[runID]
	if !ok {
		return
	}
	delete(r.byRunID, runID)

	f, ok := r.flights[k]
	if !ok {
		return
	}
	delete(r.flights, k)

	f.finished = true
	f.exitCode = exitCode
	ev := DedupEvent{Done: true, ExitCode: exitCode}
	for id, ch := range f.subs {
		delete(f.subs, id)
		// Deliver terminal event non-blocking if buffer full by draining one stale chunk first.
		select {
		case ch <- ev:
		default:
			select {
			case <-ch:
			default:
			}
			ch <- ev
		}
		close(ch)
	}
}
