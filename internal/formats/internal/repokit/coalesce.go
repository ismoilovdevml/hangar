package repokit

import (
	"context"
	"sync"
)

// Coalescer merges calls for the same key that arrive while one is running
// into a single next run, which starts after they all arrived. It serves
// metadata regeneration: a CI job uploading 200 packages in parallel would
// otherwise rebuild a repository's whole index 200 times, one after the
// other behind the index lock. Every caller still returns only once a run
// that started after its call finished, so an upload's response still
// means its package is in the index. The zero value is ready to use.
type Coalescer struct {
	mu   sync.Mutex
	keys map[string]*coalesced
}

// coalesced is the state of one key: the run in progress and the run
// waiting for it, each shared by its callers.
type coalesced struct {
	cur, next *coalesceRun
}

type coalesceRun struct {
	done chan struct{}
	err  error
}

// Do runs fn for key, or waits for a run of key that starts after this call,
// and returns that run's error. fn gets ctx without its cancellation: the
// run serves other callers too. A caller whose ctx ends stops waiting.
func (c *Coalescer) Do(ctx context.Context, key string, fn func(context.Context) error) error {
	c.mu.Lock()
	if c.keys == nil {
		c.keys = map[string]*coalesced{}
	}
	st := c.keys[key]
	if st == nil {
		st = &coalesced{}
		c.keys[key] = st
	}
	if st.cur == nil && st.next == nil {
		run := &coalesceRun{done: make(chan struct{})}
		st.cur = run
		c.mu.Unlock()
		c.run(ctx, key, st, run, fn)
		return run.err
	}
	leader := st.next == nil
	if leader {
		st.next = &coalesceRun{done: make(chan struct{})}
	}
	run, cur := st.next, st.cur
	c.mu.Unlock()

	if !leader {
		select {
		case <-run.done:
			return run.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	// The leader starts the next run when the current one ends, even if its
	// own caller has gone: the others wait for it.
	if cur != nil {
		<-cur.done
	}
	c.mu.Lock()
	st.cur, st.next = run, nil
	c.mu.Unlock()
	c.run(ctx, key, st, run, fn)
	return run.err
}

func (c *Coalescer) run(ctx context.Context, key string, st *coalesced, run *coalesceRun, fn func(context.Context) error) {
	defer func() {
		c.mu.Lock()
		st.cur = nil
		if st.next == nil {
			delete(c.keys, key)
		}
		c.mu.Unlock()
		close(run.done)
	}()
	run.err = fn(context.WithoutCancel(ctx))
}
