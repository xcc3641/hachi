package spool

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// A consumer restarted in-process must replay what it read but did not commit.
func TestConsumerRewindReplaysUncommitted(t *testing.T) {
	opts := DefaultOptions()
	opts.Consumers = []string{"c"}
	opts.Sync = SyncPlain
	s, err := Open(t.TempDir(), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	for i := 0; i < 10; i++ {
		if _, err := s.Append(ctx, []byte(fmt.Sprintf("r%d", i))); err != nil {
			t.Fatal(err)
		}
	}
	c := s.Consumer("c")
	first, err := c.Read(ctx, 4, 100*time.Millisecond)
	if err != nil || len(first) != 4 {
		t.Fatalf("first read: %d %v", len(first), err)
	}
	if err := c.Commit(first[3].Pos); err != nil {
		t.Fatal(err)
	}
	second, err := c.Read(ctx, 3, 100*time.Millisecond) // read, never committed
	if err != nil || len(second) != 3 {
		t.Fatalf("second read: %d %v", len(second), err)
	}

	c.Rewind()

	again, err := c.Read(ctx, 10, 100*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 6 {
		t.Fatalf("after rewind got %d entries, want 6", len(again))
	}
	for i, e := range again {
		if want := fmt.Sprintf("r%d", i+4); string(e.Data) != want {
			t.Fatalf("entry %d = %q, want %q", i, e.Data, want)
		}
	}
	if err := c.Commit(again[len(again)-1].Pos); err != nil {
		t.Fatal(err)
	}
}
