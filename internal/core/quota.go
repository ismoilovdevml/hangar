package core

import (
	"context"
	"fmt"
	"io"
)

// QuotaRoomer is a ComponentService that keeps repository quotas and can
// say, before any bytes are stored, how many more a repository may take.
type QuotaRoomer interface {
	// QuotaRoom is the bytes repo may still take (0 or more), or -1 when no
	// quota applies to it.
	QuotaRoom(ctx context.Context, repo *Repository) (int64, error)
}

// QuotaRoom is the bytes repo may still take under its quota and its
// projects' quotas, or -1 when none applies (or cs keeps none). Publish
// checks the quotas again when the write lands; this lets a writer refuse
// an upload before storing it.
func QuotaRoom(ctx context.Context, cs any, repo *Repository) (int64, error) {
	if repo == nil {
		return -1, nil
	}
	q, ok := cs.(QuotaRoomer)
	if !ok {
		return -1, nil
	}
	return q.QuotaRoom(ctx, repo)
}

// CheckQuota fails with ErrQuotaExceeded when n more bytes do not fit in
// repo's quota.
func CheckQuota(ctx context.Context, cs any, repo *Repository, n int64) error {
	room, err := QuotaRoom(ctx, cs, repo)
	if err != nil || room < 0 || n <= room {
		return err
	}
	return fmt.Errorf("repository %q: this upload needs %d bytes, %d left of its quota: %w", repo.Name, n, room, ErrQuotaExceeded)
}

// LimitQuota returns r, failing with ErrQuotaExceeded once it has read
// more than room bytes; room < 0 means no limit.
func LimitQuota(r io.Reader, room int64, repo string) io.Reader {
	if room < 0 {
		return r
	}
	return &quotaReader{r: r, left: room, repo: repo}
}

type quotaReader struct {
	r    io.Reader
	left int64
	repo string
}

func (q *quotaReader) Read(p []byte) (int, error) {
	if q.left < 0 {
		return 0, fmt.Errorf("repository %q: upload is larger than what is left of its quota: %w", q.repo, ErrQuotaExceeded)
	}
	if int64(len(p)) > q.left+1 {
		p = p[:q.left+1]
	}
	n, err := q.r.Read(p)
	q.left -= int64(n)
	if q.left < 0 {
		return n, fmt.Errorf("repository %q: upload is larger than what is left of its quota: %w", q.repo, ErrQuotaExceeded)
	}
	return n, err
}
