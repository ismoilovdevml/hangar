package modelscan

import (
	"errors"
	"io"
)

// pageSize is how much a pager reads at once.
const pageSize = 1 << 20

var errTruncated = errors.New("truncated")

// pager reads a file front to back through a one-page buffer, so a walk
// that reads many small fields and skips large ones (tensor data) costs a
// few reads, not one per field.
type pager struct {
	ra   io.ReaderAt
	size int64
	off  int64  // the next byte to read
	base int64  // file offset of buf[0]
	buf  []byte // the page
}

func newPager(ra io.ReaderAt, size int64) *pager { return &pager{ra: ra, size: size} }

// read returns the next n bytes. The slice is valid until the next call.
func (p *pager) read(n int) ([]byte, error) {
	if n < 0 || int64(n) > p.size-p.off {
		return nil, errTruncated
	}
	if p.off >= p.base && p.off+int64(n) <= p.base+int64(len(p.buf)) {
		b := p.buf[p.off-p.base : p.off-p.base+int64(n)]
		p.off += int64(n)
		return b, nil
	}
	want := max(n, pageSize)
	want = int(min(int64(want), p.size-p.off))
	buf := make([]byte, want)
	k, err := p.ra.ReadAt(buf, p.off)
	if k < n {
		if err == nil {
			err = errTruncated
		}
		return nil, err
	}
	p.buf, p.base = buf[:k], p.off
	p.off += int64(n)
	return p.buf[:n], nil
}

// skip moves past the next n bytes without reading them.
func (p *pager) skip(n uint64) error {
	if n > p.left() {
		return errTruncated
	}
	p.off += int64(n) //nolint:gosec // n <= left()
	return nil
}

// left is how many bytes are after the next one to read.
func (p *pager) left() uint64 {
	return uint64(p.size - p.off) //nolint:gosec // off <= size
}

// at reports whether the walk has reached end.
func (p *pager) at(end int64) bool { return p.off >= end }
