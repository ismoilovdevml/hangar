package replication

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
)

func TestValidateLimits(t *testing.T) {
	ok := []struct {
		bps int64
		ws  []Window
		tz  string
	}{
		{0, nil, "UTC"},
		{MinBytesPerSecond, []Window{{"02:00", "03:00"}}, "Asia/Tashkent"},
		{100 << 20, []Window{{"22:00", "06:00"}, {"12:30", "24:00"}}, "Europe/Berlin"},
	}
	for _, c := range ok {
		if _, err := validateLimits(c.bps, c.ws, c.tz); err != nil {
			t.Errorf("%+v: %v", c, err)
		}
	}
	bad := []struct {
		bps int64
		ws  []Window
		tz  string
	}{
		{1000, nil, "UTC"},
		{MaxBytesPerSecond + 1, nil, "UTC"},
		{-1, nil, "UTC"},
		{0, nil, "Mars/Olympus"},
		{0, nil, "Local"},
		{0, []Window{{"2:00", "03:00"}}, "UTC"},
		{0, []Window{{"24:00", "03:00"}}, "UTC"},
		{0, []Window{{"02:00", "02:60"}}, "UTC"},
		{0, []Window{{"02:00", "02:00"}}, "UTC"},
		{0, []Window{{"00:00", "24:00"}}, "UTC"},
		{0, make([]Window, maxWindows+1), "UTC"},
	}
	for _, c := range bad {
		if _, err := validateLimits(c.bps, c.ws, c.tz); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%+v accepted: %v", c, err)
		}
	}
}

func TestPauseWindows(t *testing.T) {
	tash, _ := time.LoadLocation("Asia/Tashkent") // UTC+5, no daylight saving
	at := func(day, h, m int) time.Time { return time.Date(2026, 12, day, h, m, 0, 0, tash) }
	ws := []Window{{"02:00", "03:00"}, {"22:00", "06:00"}}
	cases := []struct {
		now         time.Time
		until, next time.Time
	}{
		{at(17, 1, 0), at(17, 6, 0), at(17, 2, 0)},   // in the night window (from the 16th); 02:00 overlaps it
		{at(17, 2, 30), at(17, 6, 0), at(17, 22, 0)}, // both: one pause until 06:00
		{at(17, 6, 0), time.Time{}, at(17, 22, 0)},   // the end is outside
		{at(17, 12, 0), time.Time{}, at(17, 22, 0)},
		{at(17, 22, 0), at(18, 6, 0), at(18, 2, 0)}, // the start is inside
		{at(17, 23, 59), at(18, 6, 0), at(18, 2, 0)},
	}
	for _, c := range cases {
		// The windows are on Tashkent's clock whatever the server's zone.
		now := c.now.UTC()
		if got := pausedUntil(ws, tash, now); !got.Equal(c.until) {
			t.Errorf("pausedUntil(%s) = %s, want %s", c.now, got, c.until)
		}
		if got := nextPause(ws, tash, now); !got.Equal(c.next) {
			t.Errorf("nextPause(%s) = %s, want %s", c.now, got, c.next)
		}
	}
	// 02:00 to 03:00 alone.
	one := []Window{{"02:00", "03:00"}}
	if got := pausedUntil(one, tash, at(17, 1, 59)); !got.IsZero() {
		t.Errorf("01:59 paused until %s", got)
	}
	if got := pausedUntil(one, tash, at(17, 2, 0)); !got.Equal(at(17, 3, 0)) {
		t.Errorf("02:00 paused until %s", got)
	}
	if got := pausedUntil(nil, tash, at(17, 2, 0)); !got.IsZero() {
		t.Errorf("no windows paused until %s", got)
	}

	// Daylight saving: a window stays on the wall clock.
	berlin, _ := time.LoadLocation("Europe/Berlin")
	summer := time.Date(2026, 7, 1, 2, 30, 0, 0, berlin)
	if got := pausedUntil(one, berlin, summer); !got.Equal(time.Date(2026, 7, 1, 3, 0, 0, 0, berlin)) {
		t.Errorf("summer: %s", got)
	}
}

// The pacer holds a sync to its rate across bundles and gives at most
// maxBurst of credit for time it did not send.
func TestPacer(t *testing.T) {
	clock := time.Unix(0, 0)
	slept := time.Duration(0)
	p := &pacer{rate: 100 << 10, start: clock, now: func() time.Time { return clock },
		sleep: func(_ context.Context, d time.Duration) error { clock = clock.Add(d); slept += d; return nil }}
	data := bytes.Repeat([]byte("x"), 500<<10)
	for range 2 { // two bundles of 500 KiB at 100 KiB/s
		n, err := io.Copy(io.Discard, p.reader(context.Background(), bytes.NewReader(data)))
		if err != nil || n != int64(len(data)) {
			t.Fatal(n, err)
		}
	}
	if elapsed := clock.Sub(time.Unix(0, 0)); elapsed != 10*time.Second {
		t.Errorf("1000 KiB at 100 KiB/s took %s", elapsed)
	}
	// The target imports for a minute; then only maxBurst is credited.
	clock = clock.Add(time.Minute)
	before := clock
	if _, err := io.Copy(io.Discard, p.reader(context.Background(), bytes.NewReader(data))); err != nil {
		t.Fatal(err)
	}
	if elapsed := clock.Sub(before); elapsed != 5*time.Second-maxBurst {
		t.Errorf("after an idle minute 500 KiB took %s, want %s", elapsed, 5*time.Second-maxBurst)
	}
	// A cancelled sync stops waiting.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p.sleep = sleepCtx
	if _, err := io.Copy(io.Discard, p.reader(ctx, bytes.NewReader(data))); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
}
