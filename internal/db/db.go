package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sync"

	golemfile "github.com/bbw9n/golem/internal/file"
)

// Revision identifies a coherent view of all direct inputs.
type Revision uint64

// QueryKey identifies one memoized query result.
type QueryKey struct {
	Kind string
	Key  string
}

func (k QueryKey) String() string {
	return k.Kind + ":" + k.Key
}

// Dependency records that one query used another query while computing.
type Dependency struct {
	Key      QueryKey
	Revision Revision
}

type memoEntry struct {
	revision Revision
	value    any
	deps     []Dependency
}

// DB owns direct inputs and memoized query results for the current workspace.
type DB struct {
	mu    sync.RWMutex
	rev   Revision
	files map[golemfile.ID]golemfile.Snapshot
	memo  map[QueryKey]memoEntry
}

// New creates an empty query database.
func New() *DB {
	return &DB{
		files: make(map[golemfile.ID]golemfile.Snapshot),
		memo:  make(map[QueryKey]memoEntry),
	}
}

// Revision returns the current input revision.
func (db *DB) Revision() Revision {
	db.mu.RLock()
	defer db.mu.RUnlock()
	return db.rev
}

// SetFile records an overlay and advances the global revision if content changed.
func (db *DB) SetFile(id golemfile.ID, version int32, content []byte) {
	hash := sha256.Sum256(content)
	snapshot := golemfile.Snapshot{
		ID:      id,
		Version: version,
		Content: append([]byte(nil), content...),
		Hash:    hex.EncodeToString(hash[:]),
	}

	db.mu.Lock()
	defer db.mu.Unlock()

	if old, ok := db.files[id]; ok && old.Version == version && old.Hash == snapshot.Hash {
		return
	}
	db.rev++
	db.files[id] = snapshot
}

// DeleteFile removes an overlay and advances the global revision.
func (db *DB) DeleteFile(id golemfile.ID) {
	db.mu.Lock()
	defer db.mu.Unlock()

	if _, ok := db.files[id]; !ok {
		return
	}
	db.rev++
	delete(db.files, id)
}

// File returns a copy of the current file snapshot.
func (db *DB) File(id golemfile.ID) (golemfile.Snapshot, bool) {
	db.mu.RLock()
	defer db.mu.RUnlock()

	snapshot, ok := db.files[id]
	if !ok {
		return golemfile.Snapshot{}, false
	}
	snapshot.Content = append([]byte(nil), snapshot.Content...)
	return snapshot, true
}

// Get returns a memoized query value for the current revision, computing it on
// demand. The dependency list is intentionally recorded now even though the
// first invalidation strategy is revision-wide; later red/green validation can
// reuse this shape without changing callers.
func Get[T any](ctx context.Context, database *DB, key QueryKey, compute func(context.Context) (T, error)) (T, error) {
	rev := database.Revision()

	database.mu.RLock()
	entry, ok := database.memo[key]
	database.mu.RUnlock()
	if ok && entry.revision == rev {
		if value, ok := entry.value.(T); ok {
			recordDependency(ctx, key, rev)
			return value, nil
		}
		var zero T
		return zero, fmt.Errorf("memoized query %s has unexpected type %T", key, entry.value)
	}

	recorder := currentRecorder(ctx)
	frame := &queryFrame{key: key}
	if recorder != nil {
		recorder.push(frame)
		defer recorder.pop()
	}

	value, err := compute(ctx)
	if err != nil {
		var zero T
		return zero, err
	}

	deps := append([]Dependency(nil), frame.deps...)
	database.mu.Lock()
	database.memo[key] = memoEntry{
		revision: rev,
		value:    value,
		deps:     deps,
	}
	database.mu.Unlock()

	recordDependency(ctx, key, rev)
	return value, nil
}

// WithRecorder enables query dependency recording beneath ctx.
func WithRecorder(ctx context.Context) context.Context {
	return context.WithValue(ctx, recorderKey{}, &queryRecorder{})
}

type recorderKey struct{}

type queryRecorder struct {
	stack []*queryFrame
}

type queryFrame struct {
	key  QueryKey
	deps []Dependency
}

func currentRecorder(ctx context.Context) *queryRecorder {
	recorder, _ := ctx.Value(recorderKey{}).(*queryRecorder)
	return recorder
}

func (r *queryRecorder) push(frame *queryFrame) {
	r.stack = append(r.stack, frame)
}

func (r *queryRecorder) pop() {
	r.stack = r.stack[:len(r.stack)-1]
}

func recordDependency(ctx context.Context, key QueryKey, rev Revision) {
	recorder := currentRecorder(ctx)
	if recorder == nil || len(recorder.stack) == 0 {
		return
	}
	parent := recorder.stack[len(recorder.stack)-1]
	if parent.key == key {
		return
	}
	parent.deps = append(parent.deps, Dependency{Key: key, Revision: rev})
}
