package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"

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
	Key  QueryKey
	Hash string
}

type memoEntry struct {
	revision Revision
	value    any
	hash     string
	deps     []Dependency
}

type inflightCall struct {
	done  chan struct{}
	value any
	hash  string
	err   error
}

// QueryStats records lightweight per-query counters and timings.
type QueryStats struct {
	Hits          int64
	Misses        int64
	Coalesced     int64
	Errors        int64
	TotalCompute  time.Duration
	TotalWait     time.Duration
	LastCompute   time.Duration
	LastWait      time.Duration
	LastErrorText string
}

// DB owns direct inputs and memoized query results for the current workspace.
type DB struct {
	mu       sync.RWMutex
	rev      Revision
	files    map[golemfile.ID]golemfile.Snapshot
	memo     map[QueryKey]memoEntry
	inflight map[QueryKey]*inflightCall
	stats    map[QueryKey]QueryStats
}

// New creates an empty query database.
func New() *DB {
	return &DB{
		files:    make(map[golemfile.ID]golemfile.Snapshot),
		memo:     make(map[QueryKey]memoEntry),
		inflight: make(map[QueryKey]*inflightCall),
		stats:    make(map[QueryKey]QueryStats),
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

func (db *DB) ClearMemo() {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.rev++
	db.memo = make(map[QueryKey]memoEntry)
}

// QueryStats returns a point-in-time copy of per-query counters and timings.
func (db *DB) QueryStats() map[QueryKey]QueryStats {
	db.mu.RLock()
	defer db.mu.RUnlock()

	stats := make(map[QueryKey]QueryStats, len(db.stats))
	for key, value := range db.stats {
		stats[key] = value
	}
	return stats
}

// ResetQueryStats clears accumulated query instrumentation without touching
// inputs, memoized values, or the workspace revision.
func (db *DB) ResetQueryStats() {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.stats = make(map[QueryKey]QueryStats)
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

// FileContent returns an input file's content and records it as a query
// dependency. This makes file contents the leaves of the query graph.
func (db *DB) FileContent(ctx context.Context, id golemfile.ID) ([]byte, bool) {
	snapshot, ok := db.File(id)
	key := FileContentKey(id)
	if !ok {
		recordDependency(ctx, key, missingHash)
		return nil, false
	}
	recordDependency(ctx, key, snapshot.Hash)
	return snapshot.Content, true
}

// FileHash returns an input file's content hash and records the same input
// dependency as FileContent without copying the file bytes.
func (db *DB) FileHash(ctx context.Context, id golemfile.ID) (string, bool) {
	db.mu.RLock()
	snapshot, ok := db.files[id]
	db.mu.RUnlock()

	key := FileContentKey(id)
	if !ok {
		recordDependency(ctx, key, missingHash)
		return "", false
	}
	recordDependency(ctx, key, snapshot.Hash)
	return snapshot.Hash, true
}

// FileContentKey identifies the direct file-content input for id.
func FileContentKey(id golemfile.ID) QueryKey {
	return QueryKey{Kind: "input.file.content", Key: string(id)}
}

// FileIDs returns the currently known input files and records the file set as a
// direct input dependency.
func (db *DB) FileIDs(ctx context.Context) []golemfile.ID {
	db.mu.RLock()
	ids := make([]golemfile.ID, 0, len(db.files))
	for id := range db.files {
		ids = append(ids, id)
	}
	db.mu.RUnlock()

	slices.Sort(ids)
	recordDependency(ctx, FileSetKey(), stableHash(ids))
	return ids
}

// FileSetKey identifies the direct input containing the current file ID set.
func FileSetKey() QueryKey {
	return QueryKey{Kind: "input.file.set", Key: "open"}
}

// Get returns a memoized query value, computing it on demand. Cached values are
// re-used across revisions when all recorded dependency hashes are still green.
func Get[T any](ctx context.Context, database *DB, key QueryKey, compute func(context.Context) (T, error)) (T, error) {
	if currentRecorder(ctx) == nil {
		ctx = WithRecorder(ctx)
	}

	database.mu.RLock()
	entry, ok := database.memo[key]
	database.mu.RUnlock()
	if ok && database.entryValid(key, entry, make(map[QueryKey]bool)) {
		if value, ok := entry.value.(T); ok {
			database.recordQueryStats(key, func(stats *QueryStats) {
				stats.Hits++
			})
			recordDependency(ctx, key, entry.hash)
			return value, nil
		}
		var zero T
		err := fmt.Errorf("memoized query %s has unexpected type %T", key, entry.value)
		database.recordQueryError(key, err)
		return zero, err
	}

	call, leader := database.joinInflight(key)
	if !leader {
		waitStart := time.Now()
		select {
		case <-call.done:
			wait := time.Since(waitStart)
			if call.err != nil {
				var zero T
				database.recordCoalescedQuery(key, wait, call.err)
				return zero, call.err
			}
			value, ok := call.value.(T)
			if !ok {
				var zero T
				err := fmt.Errorf("coalesced query %s has unexpected type %T", key, call.value)
				database.recordCoalescedQuery(key, wait, err)
				return zero, err
			}
			database.recordCoalescedQuery(key, wait, nil)
			recordDependency(ctx, key, call.hash)
			return value, nil
		case <-ctx.Done():
			var zero T
			err := ctx.Err()
			database.recordCoalescedQuery(key, time.Since(waitStart), err)
			return zero, err
		}
	}
	defer database.finishInflight(key, call)
	database.recordQueryStats(key, func(stats *QueryStats) {
		stats.Misses++
	})

	recorder := currentRecorder(ctx)
	frame := &queryFrame{key: key}
	recorder.push(frame)
	defer recorder.pop()

	computeStart := time.Now()
	value, err := compute(ctx)
	computeDuration := time.Since(computeStart)
	database.recordComputedQuery(key, computeDuration, err)
	if err != nil {
		call.err = err
		var zero T
		return zero, err
	}

	deps := append([]Dependency(nil), frame.deps...)
	hash := stableHash(value)
	database.mu.Lock()
	database.memo[key] = memoEntry{
		revision: database.rev,
		value:    value,
		hash:     hash,
		deps:     deps,
	}
	database.mu.Unlock()

	call.value = value
	call.hash = hash
	recordDependency(ctx, key, hash)
	return value, nil
}

func (db *DB) joinInflight(key QueryKey) (*inflightCall, bool) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if call, ok := db.inflight[key]; ok {
		return call, false
	}
	call := &inflightCall{done: make(chan struct{})}
	db.inflight[key] = call
	return call, true
}

func (db *DB) recordComputedQuery(key QueryKey, duration time.Duration, err error) {
	db.recordQueryStats(key, func(stats *QueryStats) {
		stats.TotalCompute += duration
		stats.LastCompute = duration
		if err != nil {
			stats.Errors++
			stats.LastErrorText = err.Error()
		}
	})
}

func (db *DB) recordCoalescedQuery(key QueryKey, wait time.Duration, err error) {
	db.recordQueryStats(key, func(stats *QueryStats) {
		stats.Coalesced++
		stats.TotalWait += wait
		stats.LastWait = wait
		if err != nil {
			stats.Errors++
			stats.LastErrorText = err.Error()
		}
	})
}

func (db *DB) recordQueryError(key QueryKey, err error) {
	db.recordQueryStats(key, func(stats *QueryStats) {
		stats.Errors++
		stats.LastErrorText = err.Error()
	})
}

func (db *DB) recordQueryStats(key QueryKey, update func(*QueryStats)) {
	db.mu.Lock()
	defer db.mu.Unlock()

	stats := db.stats[key]
	update(&stats)
	db.stats[key] = stats
}

func (db *DB) finishInflight(key QueryKey, call *inflightCall) {
	db.mu.Lock()
	if db.inflight[key] == call {
		delete(db.inflight, key)
	}
	db.mu.Unlock()
	close(call.done)
}

func (db *DB) entryValid(key QueryKey, entry memoEntry, seen map[QueryKey]bool) bool {
	if seen[key] {
		return true
	}
	seen[key] = true

	for _, dep := range entry.deps {
		hash, ok := db.currentHash(dep.Key, seen)
		if !ok || hash != dep.Hash {
			return false
		}
	}
	return true
}

func (db *DB) currentHash(key QueryKey, seen map[QueryKey]bool) (string, bool) {
	if key.Kind == "input.file.set" {
		db.mu.RLock()
		ids := make([]golemfile.ID, 0, len(db.files))
		for id := range db.files {
			ids = append(ids, id)
		}
		db.mu.RUnlock()
		slices.Sort(ids)
		return stableHash(ids), true
	}

	if key.Kind == "input.file.content" {
		db.mu.RLock()
		snapshot, ok := db.files[golemfile.ID(key.Key)]
		db.mu.RUnlock()
		if !ok {
			return missingHash, true
		}
		return snapshot.Hash, true
	}

	db.mu.RLock()
	entry, ok := db.memo[key]
	db.mu.RUnlock()
	if !ok {
		return "", false
	}
	if !db.entryValid(key, entry, seen) {
		return "", false
	}
	return entry.hash, true
}

const missingHash = "missing"

func stableHash(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		data = []byte(fmt.Sprintf("%#v", value))
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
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

func recordDependency(ctx context.Context, key QueryKey, hash string) {
	recorder := currentRecorder(ctx)
	if recorder == nil || len(recorder.stack) == 0 {
		return
	}
	parent := recorder.stack[len(recorder.stack)-1]
	if parent.key == key {
		return
	}
	parent.deps = append(parent.deps, Dependency{Key: key, Hash: hash})
}
