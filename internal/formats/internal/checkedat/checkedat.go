// Package checkedat remembers when proxied documents were last confirmed
// fresh by their remote, within a bound.
package checkedat

import (
	"slices"
	"sync"
	"time"
)

// DefaultMax is the bound of a Times whose Max is zero. An entry is a key
// of about 100 bytes and a time: the bound keeps the map to a few MB.
const DefaultMax = 50_000

// Times maps a document key (repository ID and path) to the time its remote
// last confirmed it. A proxy keeps one entry for every package anyone ever
// asked for, so the map is bounded: when it is full, the older half goes.
// A forgotten entry costs one more revalidation, nothing else. The zero
// value is ready to use and safe for concurrent use.
type Times struct {
	Max int

	mu sync.Mutex
	m  map[string]time.Time
}

// Get returns the time recorded for key, or the zero time.
func (t *Times) Get(key string) time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.m[key]
}

// Set records at for key.
func (t *Times) Set(key string, at time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.m == nil {
		t.m = map[string]time.Time{}
	}
	limit := t.Max
	if limit <= 0 {
		limit = DefaultMax
	}
	if _, ok := t.m[key]; !ok && len(t.m) >= limit {
		t.dropOlderHalf()
	}
	t.m[key] = at
}

// Len returns the number of entries.
func (t *Times) Len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.m)
}

// dropOlderHalf deletes the older half of the entries. It runs once per
// Max/2 new keys, so its sort costs O(log n) per Set on average.
func (t *Times) dropOlderHalf() {
	times := make([]time.Time, 0, len(t.m))
	for _, at := range t.m {
		times = append(times, at)
	}
	slices.SortFunc(times, func(a, b time.Time) int { return a.Compare(b) })
	cut := times[len(times)/2]
	for k, at := range t.m {
		if at.Before(cut) {
			delete(t.m, k)
		}
	}
	// Equal times at the cut (a burst within one clock tick) could keep the
	// map full: then drop entries until half remain.
	for k := range t.m {
		if len(t.m) <= len(times)/2 {
			break
		}
		delete(t.m, k)
	}
}
