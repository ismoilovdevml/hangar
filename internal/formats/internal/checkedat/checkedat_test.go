package checkedat

import (
	"strconv"
	"testing"
	"time"
)

func TestTimesIsBoundedAndKeepsRecent(t *testing.T) {
	ts := Times{Max: 100}
	base := time.Unix(1_000_000, 0)
	for i := range 1000 {
		ts.Set(strconv.Itoa(i), base.Add(time.Duration(i)*time.Second))
		if ts.Len() > 100 {
			t.Fatalf("%d entries after %d sets, bound 100", ts.Len(), i+1)
		}
	}
	if got := ts.Get("999"); !got.Equal(base.Add(999 * time.Second)) {
		t.Fatalf("the newest entry was dropped: %v", got)
	}
	if !ts.Get("0").IsZero() {
		t.Fatal("the oldest entry survived")
	}
	// Updating a present key at the bound drops nothing.
	n := ts.Len()
	ts.Set("999", base.Add(2000*time.Second))
	if ts.Len() != n {
		t.Fatalf("updating a present key changed the size from %d to %d", n, ts.Len())
	}
}

func TestTimesSameInstant(t *testing.T) {
	ts := Times{Max: 10}
	now := time.Now()
	for i := range 50 {
		ts.Set(strconv.Itoa(i), now)
	}
	if ts.Len() > 10 {
		t.Fatalf("%d entries with equal times, bound 10", ts.Len())
	}
	if ts.Get("49").IsZero() {
		t.Fatal("the entry just set is missing")
	}
}
