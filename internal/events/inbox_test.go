package events

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// notification is what another node's Publish sends for an inline event.
func notification(t *testing.T, typ string) string {
	t.Helper()
	e, err := json.Marshal(core.Event{ID: newID(), Type: typ, At: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	w, err := json.Marshal(wire{O: "another-node", E: e})
	if err != nil {
		t.Fatal(err)
	}
	return string(w)
}

func collect(t *testing.T, b *Bus) (func() []string, func(n int)) {
	t.Helper()
	var mu sync.Mutex
	var got []string
	if _, err := b.Subscribe(context.Background(), ">", func(_ context.Context, e core.Event) {
		mu.Lock()
		got = append(got, e.Type)
		mu.Unlock()
	}); err != nil {
		t.Fatal(err)
	}
	read := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), got...)
	}
	wait := func(n int) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for len(read()) < n {
			if time.Now().After(deadline) {
				t.Fatalf("got %v, want %d events", read(), n)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	return read, wait
}

// The listener only queues notifications; they are dispatched in order.
func TestInboxDispatchesInOrder(t *testing.T) {
	b := newBus(nil, "test", slog.New(slog.DiscardHandler))
	t.Cleanup(b.close)
	read, wait := collect(t, b)
	for _, typ := range []string{"a.one", "a.two", "a.three"} {
		b.enqueue(notification(t, typ))
	}
	wait(3)
	if got := read(); got[0] != "a.one" || got[1] != "a.two" || got[2] != "a.three" {
		t.Fatalf("dispatched %v", got)
	}
}

// A full inbox drops notifications, and the subscribers hear of it as a
// resync before the events that were still queued.
func TestInboxOverflowResyncs(t *testing.T) {
	b := &Bus{channel: "test", origin: newID(), log: slog.New(slog.DiscardHandler), subs: map[*subscription]struct{}{},
		inbox: make(chan string, 2), stopInbox: make(chan struct{}), inboxDone: make(chan struct{})}
	read, wait := collect(t, b)
	for _, typ := range []string{"a.one", "a.two", "a.lost"} {
		b.enqueue(notification(t, typ))
	}
	go b.dispatchLoop()
	t.Cleanup(b.close)
	wait(3)
	got := read()
	if got[0] != core.EventResync || got[1] != "a.one" || got[2] != "a.two" {
		t.Fatalf("dispatched %v, want a resync, then the queued events", got)
	}
}

func TestJitteredStaysWithinTwentyPercent(t *testing.T) {
	seen := map[time.Duration]bool{}
	for range 1000 {
		d := jittered(5 * time.Second)
		if d < 4*time.Second || d > 6*time.Second {
			t.Fatalf("jittered(5s) = %s", d)
		}
		seen[d] = true
	}
	if len(seen) < 100 {
		t.Fatalf("only %d distinct waits in 1000", len(seen))
	}
}
