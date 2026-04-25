package db

import (
	"context"
	"testing"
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
