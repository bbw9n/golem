package db

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	golemfile "github.com/bbw9n/golem/internal/file"
)

func TestGetMemoizesWithinRevision(t *testing.T) {
	database := New()
	key := QueryKey{Kind: "test", Key: "value"}
	calls := 0

	compute := func(context.Context) (int, error) {
		calls++
		return 42, nil
	}

	for range 2 {
		got, err := Get(context.Background(), database, key, compute)
		if err != nil {
			t.Fatal(err)
		}
		if got != 42 {
			t.Fatalf("Get() = %d, want 42", got)
		}
	}

	if calls != 1 {
		t.Fatalf("compute calls = %d, want 1", calls)
	}
}

func TestQueryStatsTracksHitsAndMisses(t *testing.T) {
	database := New()
	key := QueryKey{Kind: "test", Key: "stats"}

	compute := func(context.Context) (int, error) {
		time.Sleep(time.Millisecond)
		return 42, nil
	}

	for range 2 {
		got, err := Get(context.Background(), database, key, compute)
		if err != nil {
			t.Fatal(err)
		}
		if got != 42 {
			t.Fatalf("Get() = %d, want 42", got)
		}
	}

	stats := database.QueryStats()[key]
	if stats.Misses != 1 {
		t.Fatalf("stats.Misses = %d, want 1", stats.Misses)
	}
	if stats.Hits != 1 {
		t.Fatalf("stats.Hits = %d, want 1", stats.Hits)
	}
	if stats.TotalCompute <= 0 {
		t.Fatalf("stats.TotalCompute = %s, want positive duration", stats.TotalCompute)
	}
}

func TestGetCoalescesConcurrentComputes(t *testing.T) {
	database := New()
	key := QueryKey{Kind: "test", Key: "coalesced"}
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32

	compute := func(context.Context) (int, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		return 42, nil
	}

	var wg sync.WaitGroup
	results := make(chan int, 8)
	errors := make(chan error, 8)
	wg.Add(1)
	go func() {
		defer wg.Done()
		got, err := Get(context.Background(), database, key, compute)
		if err != nil {
			errors <- err
			return
		}
		results <- got
	}()
	<-started

	for range 7 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := Get(context.Background(), database, key, compute)
			if err != nil {
				errors <- err
				return
			}
			results <- got
		}()
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	close(results)
	close(errors)

	for err := range errors {
		t.Fatal(err)
	}
	for got := range results {
		if got != 42 {
			t.Fatalf("Get() = %d, want 42", got)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("compute calls = %d, want 1", calls.Load())
	}
}

func TestQueryStatsTracksCoalescedWaiters(t *testing.T) {
	database := New()
	key := QueryKey{Kind: "test", Key: "coalesced-stats"}
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32

	compute := func(context.Context) (int, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		return 42, nil
	}

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err := Get(context.Background(), database, key, compute)
		errs <- err
	}()
	<-started

	for range 7 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := Get(context.Background(), database, key, compute)
			errs <- err
		}()
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}

	stats := database.QueryStats()[key]
	if stats.Misses != 1 {
		t.Fatalf("stats.Misses = %d, want 1", stats.Misses)
	}
	if stats.Coalesced != 7 {
		t.Fatalf("stats.Coalesced = %d, want 7", stats.Coalesced)
	}
	if stats.TotalWait <= 0 {
		t.Fatalf("stats.TotalWait = %s, want positive duration", stats.TotalWait)
	}
}

func TestGetCoalescesConcurrentErrors(t *testing.T) {
	database := New()
	key := QueryKey{Kind: "test", Key: "coalesced-error"}
	wantErr := errors.New("boom")
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32

	compute := func(context.Context) (int, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		return 0, wantErr
	}

	var wg sync.WaitGroup
	errs := make(chan error, 4)
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err := Get(context.Background(), database, key, compute)
		errs <- err
	}()
	<-started

	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := Get(context.Background(), database, key, compute)
			errs <- err
		}()
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)

	for err := range errs {
		if !errors.Is(err, wantErr) {
			t.Fatalf("Get() error = %v, want %v", err, wantErr)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("compute calls = %d, want 1", calls.Load())
	}
}

func TestQueryStatsTracksErrors(t *testing.T) {
	database := New()
	key := QueryKey{Kind: "test", Key: "error-stats"}
	wantErr := errors.New("boom")

	_, err := Get(context.Background(), database, key, func(context.Context) (int, error) {
		return 0, wantErr
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("Get() error = %v, want %v", err, wantErr)
	}

	stats := database.QueryStats()[key]
	if stats.Misses != 1 {
		t.Fatalf("stats.Misses = %d, want 1", stats.Misses)
	}
	if stats.Errors != 1 {
		t.Fatalf("stats.Errors = %d, want 1", stats.Errors)
	}
	if stats.LastErrorText != wantErr.Error() {
		t.Fatalf("stats.LastErrorText = %q, want %q", stats.LastErrorText, wantErr.Error())
	}
}

func TestGetReusesWhenDependencyHashIsUnchanged(t *testing.T) {
	database := New()
	ctx := WithRecorder(context.Background())
	fileID := golemfile.ID("file:///sample.go")
	database.SetFile(fileID, 1, []byte("package sample\n"))

	key := QueryKey{Kind: "test", Key: "file-backed"}
	calls := 0
	compute := func(ctx context.Context) (int, error) {
		calls++
		content, ok := database.FileContent(ctx, fileID)
		if !ok {
			return 0, nil
		}
		return len(content), nil
	}

	got, err := Get(ctx, database, key, compute)
	if err != nil {
		t.Fatal(err)
	}
	if got != len("package sample\n") {
		t.Fatalf("Get() = %d, want file length", got)
	}

	database.SetFile(golemfile.ID("file:///other.go"), 1, []byte("package other\n"))
	got, err = Get(ctx, database, key, compute)
	if err != nil {
		t.Fatal(err)
	}
	if got != len("package sample\n") {
		t.Fatalf("Get() after unrelated edit = %d, want file length", got)
	}
	if calls != 1 {
		t.Fatalf("compute calls = %d, want 1", calls)
	}

	database.SetFile(fileID, 2, []byte("package changed\n"))
	got, err = Get(ctx, database, key, compute)
	if err != nil {
		t.Fatal(err)
	}
	if got != len("package changed\n") {
		t.Fatalf("Get() after dependency edit = %d, want updated length", got)
	}
	if calls != 2 {
		t.Fatalf("compute calls after dependency edit = %d, want 2", calls)
	}
}

func TestClearMemoForcesRecompute(t *testing.T) {
	database := New()
	key := QueryKey{Kind: "test", Key: "clear"}
	calls := 0
	compute := func(context.Context) (int, error) {
		calls++
		return calls, nil
	}

	got, err := Get(context.Background(), database, key, compute)
	if err != nil {
		t.Fatal(err)
	}
	if got != 1 {
		t.Fatalf("first Get = %d, want 1", got)
	}
	database.ClearMemo()
	got, err = Get(context.Background(), database, key, compute)
	if err != nil {
		t.Fatal(err)
	}
	if got != 2 {
		t.Fatalf("Get after ClearMemo = %d, want 2", got)
	}
}

func TestResetQueryStats(t *testing.T) {
	database := New()
	key := QueryKey{Kind: "test", Key: "reset-stats"}

	_, err := Get(context.Background(), database, key, func(context.Context) (int, error) {
		return 1, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(database.QueryStats()) == 0 {
		t.Fatal("QueryStats() unexpectedly empty before reset")
	}

	database.ResetQueryStats()
	if got := database.QueryStats(); len(got) != 0 {
		t.Fatalf("len(QueryStats()) after reset = %d, want 0", len(got))
	}
}

func TestFileHashTracksContentChanges(t *testing.T) {
	database := New()
	ctx := WithRecorder(context.Background())
	fileID := golemfile.ID("file:///sample.go")

	database.SetFile(fileID, 1, []byte("one"))
	first, ok := database.FileHash(ctx, fileID)
	if !ok {
		t.Fatal("FileHash() missing file")
	}

	database.SetFile(fileID, 2, []byte("two"))
	second, ok := database.FileHash(ctx, fileID)
	if !ok {
		t.Fatal("FileHash() missing file after update")
	}

	if first == second {
		t.Fatal("FileHash() did not change after content update")
	}
}

func TestFileIDsTracksFileSetChanges(t *testing.T) {
	database := New()
	ctx := WithRecorder(context.Background())

	ids := database.FileIDs(ctx)
	if len(ids) != 0 {
		t.Fatalf("len(FileIDs()) = %d, want 0", len(ids))
	}

	database.SetFile(golemfile.ID("file:///a.go"), 1, []byte("package sample\n"))
	ids = database.FileIDs(ctx)
	if len(ids) != 1 || ids[0] != "file:///a.go" {
		t.Fatalf("FileIDs() = %v, want [file:///a.go]", ids)
	}
}
