package repokit

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Callers that arrive while a run is in progress share one next run, and
// none returns before a run that started after its call finished.
func TestCoalescerMergesWaitingCalls(t *testing.T) {
	var c Coalescer
	var runs atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	first := func(context.Context) error {
		runs.Add(1)
		close(started)
		<-release
		return nil
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := c.Do(context.Background(), "repo", first); err != nil {
			t.Error(err)
		}
	}()
	<-started

	var calledAt [20]atomic.Int64
	var ranAt atomic.Int64
	later := func(context.Context) error {
		runs.Add(1)
		ranAt.Store(time.Now().UnixNano())
		return errors.New("boom")
	}
	for i := range calledAt {
		wg.Add(1)
		go func() {
			defer wg.Done()
			calledAt[i].Store(time.Now().UnixNano())
			if err := c.Do(context.Background(), "repo", later); err == nil || err.Error() != "boom" {
				t.Errorf("waiter got %v, want the shared run's error", err)
			}
		}()
	}
	// Let every waiter register before the first run ends.
	time.Sleep(100 * time.Millisecond)
	close(release)
	wg.Wait()

	if got := runs.Load(); got != 2 {
		t.Fatalf("%d runs for 21 calls, want 2 (the first and one shared next)", got)
	}
	for i := range calledAt {
		if calledAt[i].Load() > ranAt.Load() {
			t.Fatalf("waiter %d called after the run it got started", i)
		}
	}
	c.mu.Lock()
	left := len(c.keys)
	c.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d keys left after all runs ended", left)
	}
}

// Different keys do not wait for each other, and a caller whose context
// ends stops waiting while the run still happens for the others.
func TestCoalescerKeysAndCancel(t *testing.T) {
	var c Coalescer
	release := make(chan struct{})
	started := make(chan struct{})
	go func() {
		_ = c.Do(context.Background(), "a", func(context.Context) error { close(started); <-release; return nil })
	}()
	<-started
	if err := c.Do(context.Background(), "b", func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	var ran atomic.Bool
	done := make(chan error, 1)
	go func() {
		done <- c.Do(ctx, "a", func(ctx context.Context) error {
			if ctx.Err() != nil {
				t.Error("the run got the leaving caller's cancellation")
			}
			ran.Store(true)
			return nil
		})
	}()
	time.Sleep(50 * time.Millisecond)
	waiter := make(chan error, 1)
	wctx, wcancel := context.WithCancel(context.Background())
	go func() { waiter <- c.Do(wctx, "a", func(context.Context) error { return nil }) }()
	time.Sleep(50 * time.Millisecond)
	wcancel()
	if err := <-waiter; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled waiter got %v", err)
	}
	cancel()
	close(release)
	<-done
	if !ran.Load() {
		t.Fatal("the next run did not happen after its leader's caller left")
	}
}
