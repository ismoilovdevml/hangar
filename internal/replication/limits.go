package replication

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
)

const (
	// maxWindows bounds a target's pause windows.
	maxWindows = 10
	// MinBytesPerSecond is the lowest bandwidth limit: below it a bundle of
	// one large image would not finish in a day.
	MinBytesPerSecond = 64 << 10
	// MaxBytesPerSecond is the highest limit (4 GiB/s, 32 Gbit/s).
	MaxBytesPerSecond = 4 << 30
	// maxBurst is how far ahead of its limit a sync may get after a pause
	// in its own sending (the target importing a bundle).
	maxBurst = time.Second
)

// Window is a daily time when the scheduled sync of a target does not run,
// in the target's time zone: 02:00 to 03:00 for a nightly backup, 22:00 to
// 06:00 across midnight. End may be 24:00.
type Window struct {
	Start string `json:"start"`
	End   string `json:"end"`
}

// clock parses "HH:MM" into minutes after midnight; 24:00 only as an end.
func clock(s string, end bool) (int, error) {
	digit := func(c byte) bool { return c >= '0' && c <= '9' }
	if len(s) != 5 || s[2] != ':' || !digit(s[0]) || !digit(s[1]) || !digit(s[3]) || !digit(s[4]) {
		return 0, fmt.Errorf("%q is not HH:MM", s)
	}
	h := int(s[0]-'0')*10 + int(s[1]-'0')
	m := int(s[3]-'0')*10 + int(s[4]-'0')
	if end && h == 24 && m == 0 {
		return 24 * 60, nil
	}
	if h > 23 || m > 59 {
		return 0, fmt.Errorf("%q is not a time of day", s)
	}
	return h*60 + m, nil
}

// validateLimits checks the pause windows and time zone of in.
func validateLimits(bps int64, ws []Window, tz string) (*time.Location, error) {
	if bps != 0 && (bps < MinBytesPerSecond || bps > MaxBytesPerSecond) {
		return nil, fmt.Errorf("max_bytes_per_second: 0 for no limit, or %d (64 KiB/s) to %d (4 GiB/s): %w", MinBytesPerSecond, int64(MaxBytesPerSecond), core.ErrInvalid)
	}
	loc, err := time.LoadLocation(tz)
	if err != nil || tz == "" || tz == "Local" {
		return nil, fmt.Errorf("timezone: an IANA time zone such as UTC or Asia/Tashkent: %w", core.ErrInvalid)
	}
	if len(ws) > maxWindows {
		return nil, fmt.Errorf("pause_windows: at most %d: %w", maxWindows, core.ErrInvalid)
	}
	for _, w := range ws {
		s, err := clock(w.Start, false)
		if err != nil {
			return nil, fmt.Errorf("pause_windows: start %w: %w", err, core.ErrInvalid)
		}
		e, err := clock(w.End, true)
		if err != nil {
			return nil, fmt.Errorf("pause_windows: end %w: %w", err, core.ErrInvalid)
		}
		if s == e || (s == 0 && e == 24*60) {
			return nil, fmt.Errorf("pause_windows: %s to %s: a window must be shorter than a day; disable the target instead: %w", w.Start, w.End, core.ErrInvalid)
		}
	}
	return loc, nil
}

// interval is one occurrence of a window.
type interval struct{ start, end time.Time }

// occurrences are the windows' occurrences that start on the day before
// now, its day and the day after, in loc. Dates are built per day, so a
// daylight saving change keeps windows on the wall clock.
func occurrences(ws []Window, loc *time.Location, now time.Time) []interval {
	local := now.In(loc)
	var out []interval
	for _, w := range ws {
		s, err1 := clock(w.Start, false)
		e, err2 := clock(w.End, true)
		if err1 != nil || err2 != nil {
			continue
		}
		for day := -1; day <= 1; day++ {
			y, m, d := local.AddDate(0, 0, day).Date()
			start := time.Date(y, m, d, s/60, s%60, 0, 0, loc)
			endDay := d
			if e <= s {
				endDay++ // across midnight
			}
			end := time.Date(y, m, endDay, e/60, e%60, 0, 0, loc)
			out = append(out, interval{start, end})
		}
	}
	return out
}

// pausedUntil is when the pause that now is in ends (windows that touch or
// overlap count as one), or the zero time outside every window.
func pausedUntil(ws []Window, loc *time.Location, now time.Time) time.Time {
	occ := occurrences(ws, loc, now)
	var until time.Time
	at := now
	for {
		extended := false
		for _, iv := range occ {
			if !iv.start.After(at) && iv.end.After(at) && iv.end.After(until) {
				until, extended = iv.end, true
			}
		}
		if !extended {
			return until
		}
		at = until
	}
}

// nextPause is the start of the first window after now, or the zero time
// without windows.
func nextPause(ws []Window, loc *time.Location, now time.Time) time.Time {
	var next time.Time
	for _, iv := range occurrences(ws, loc, now) {
		if iv.start.After(now) && (next.IsZero() || iv.start.Before(next)) {
			next = iv.start
		}
	}
	return next
}

// pacer holds the bytes of one sync to a rate: every bundle of the sync
// reads through it, so the limit is the target's, not each bundle's.
type pacer struct {
	rate  int64 // bytes per second
	start time.Time
	sent  int64
	now   func() time.Time
	sleep func(context.Context, time.Duration) error
}

func newPacer(rate int64, now func() time.Time) *pacer {
	return &pacer{rate: rate, start: now(), now: now, sleep: sleepCtx}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// due is how long sending what was sent takes at the rate (exact, and
// without overflow at rates up to MaxBytesPerSecond).
func (p *pacer) due() time.Duration {
	return time.Duration(p.sent/p.rate)*time.Second + time.Duration(p.sent%p.rate*int64(time.Second)/p.rate)
}

// reader returns r read at the pacer's rate.
func (p *pacer) reader(ctx context.Context, r io.Reader) io.Reader {
	return &pacedReader{ctx: ctx, p: p, r: r}
}

type pacedReader struct {
	ctx context.Context
	p   *pacer
	r   io.Reader
}

func (pr *pacedReader) Read(b []byte) (int, error) {
	p := pr.p
	// Small reads keep the stream smooth: about ten a second.
	if chunk := max(p.rate/10, 4<<10); int64(len(b)) > chunk {
		b = b[:chunk]
	}
	n, err := pr.r.Read(b)
	if n == 0 {
		return n, err
	}
	// Time not used for sending (the target importing the last bundle) is
	// credit up to maxBurst, not more.
	if idle := p.now().Sub(p.start) - p.due(); idle > maxBurst {
		p.start = p.start.Add(idle - maxBurst)
	}
	p.sent += int64(n)
	if wait := p.due() - p.now().Sub(p.start); wait > 0 {
		if serr := p.sleep(pr.ctx, wait); serr != nil {
			return n, serr
		}
	}
	return n, err
}
