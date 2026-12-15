package blobcache

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// memStore is a blob store in memory that counts reads.
type memStore struct {
	mu    sync.Mutex
	blobs map[string][]byte
	gets  int
	lie   bool // serve other bytes than the digest names
}

type nopCloser struct{ *bytes.Reader }

func (nopCloser) Close() error { return nil }

func (m *memStore) Put(_ context.Context, r io.Reader) (core.Digest, int64, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return "", 0, err
	}
	d := core.SHA256Of(b)
	m.mu.Lock()
	m.blobs[d.Hex()] = b
	m.mu.Unlock()
	return d, int64(len(b)), nil
}

func (m *memStore) Get(_ context.Context, d core.Digest) (io.ReadSeekCloser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gets++
	b, ok := m.blobs[d.Hex()]
	if !ok {
		return nil, core.ErrNotFound
	}
	if m.lie {
		b = append(append([]byte{}, b...), 'x')
	}
	return nopCloser{bytes.NewReader(b)}, nil
}

func (m *memStore) Stat(_ context.Context, d core.Digest) (core.BlobInfo, error) {
	return core.BlobInfo{Size: int64(len(m.blobs[d.Hex()]))}, nil
}

func (m *memStore) Delete(_ context.Context, d core.Digest) error {
	m.mu.Lock()
	delete(m.blobs, d.Hex())
	m.mu.Unlock()
	return nil
}

func (m *memStore) count() int { m.mu.Lock(); defer m.mu.Unlock(); return m.gets }

func readAll(t *testing.T, s core.BlobStore, d core.Digest) []byte {
	t.Helper()
	rc, err := s.Get(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func newCache(t *testing.T, dir string) *Cache {
	t.Helper()
	c, err := New(dir, MinSize, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestMissFillsThenHits(t *testing.T) {
	inner := &memStore{blobs: map[string][]byte{}}
	body := []byte(strings.Repeat("layer", 1000))
	d, _, _ := inner.Put(context.Background(), bytes.NewReader(body))
	c := newCache(t, t.TempDir())
	s := c.Wrap(inner)
	if got := readAll(t, s, d); !bytes.Equal(got, body) {
		t.Fatal("first read")
	}
	if got := readAll(t, s, d); !bytes.Equal(got, body) {
		t.Fatal("second read")
	}
	if inner.count() != 1 || c.Size() != int64(len(body)) {
		t.Fatalf("store reads = %d, cache bytes = %d; want 1 read and the blob cached", inner.count(), c.Size())
	}
	// Deleting (GC) drops it from the cache too.
	if err := s.Delete(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(context.Background(), d); !errors.Is(err, core.ErrNotFound) || c.Size() != 0 {
		t.Fatalf("after delete: %v, cache bytes %d", err, c.Size())
	}
}

// http.ServeContent copies exactly the blob's size (io.CopyN) and never
// reads the io.EOF after it: the blob is still kept, small or large.
func TestServeContentFills(t *testing.T) {
	for _, size := range []int{10, 64 << 10, 300 << 10} {
		inner := &memStore{blobs: map[string][]byte{}}
		body := bytes.Repeat([]byte("j"), size)
		d, _, _ := inner.Put(context.Background(), bytes.NewReader(body))
		c := newCache(t, t.TempDir())
		s := c.Wrap(inner)
		rc, err := s.Get(context.Background(), d)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		http.ServeContent(rec, httptest.NewRequest(http.MethodGet, "/blob", nil), "", time.Time{}, rc)
		_ = rc.Close()
		if rec.Body.Len() != size {
			t.Fatalf("size %d: served %d bytes", size, rec.Body.Len())
		}
		if c.Size() != int64(size) {
			t.Errorf("size %d: cache holds %d bytes after a whole download", size, c.Size())
		}
	}
}

func TestUploadsAreWrittenThrough(t *testing.T) {
	inner := &memStore{blobs: map[string][]byte{}}
	c := newCache(t, t.TempDir())
	s := c.Wrap(inner)
	d, _, err := s.Put(context.Background(), strings.NewReader("pushed by CI"))
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, s, d); string(got) != "pushed by CI" || inner.count() != 0 {
		t.Fatalf("read after put = %q with %d store reads, want the cached copy", got, inner.count())
	}
}

func TestRangeReadsAndBadBytesAreNotCached(t *testing.T) {
	inner := &memStore{blobs: map[string][]byte{}}
	d, _, _ := inner.Put(context.Background(), strings.NewReader("0123456789"))
	c := newCache(t, t.TempDir())
	s := c.Wrap(inner)

	// http.ServeContent first seeks to the end for the size and back: that
	// still caches. A read from the middle does not.
	rc, _ := s.Get(context.Background(), d)
	_, _ = rc.Seek(0, io.SeekEnd)
	_, _ = rc.Seek(5, io.SeekStart)
	b, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(b) != "56789" || c.Size() != 0 {
		t.Fatalf("range read = %q, cache bytes %d; want no copy", b, c.Size())
	}
	// A partial read (client went away) leaves nothing.
	rc, _ = s.Get(context.Background(), d)
	_, _ = rc.Read(make([]byte, 3))
	_ = rc.Close()
	if c.Size() != 0 {
		t.Fatal("partial read cached")
	}
	// Bytes that do not match the digest are never kept.
	inner.lie = true
	readAll(t, s, d)
	if c.Size() != 0 {
		t.Fatal("mismatching bytes cached")
	}
	inner.lie = false
	rc, _ = s.Get(context.Background(), d)
	_, _ = rc.Seek(0, io.SeekEnd)
	_, _ = rc.Seek(0, io.SeekStart)
	b, _ = io.ReadAll(rc)
	_ = rc.Close()
	if string(b) != "0123456789" || c.Size() != 10 {
		t.Fatalf("whole read after size probe = %q, cache bytes %d", b, c.Size())
	}
}

func TestEvictsLeastRecentlyUsedAndSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	inner := &memStore{blobs: map[string][]byte{}}
	c := newCache(t, dir)
	c.max = 400 // four 100-byte blobs (a blob may use at most a quarter)
	s := c.Wrap(inner)
	var ds []core.Digest
	for _, ch := range "abcde" {
		d, _, err := s.Put(context.Background(), strings.NewReader(strings.Repeat(string(ch), 100)))
		if err != nil {
			t.Fatal(err)
		}
		ds = append(ds, d)
		if ch == 'd' {
			readAll(t, s, ds[0]) // a is used again: b and c are now the oldest
		}
		time.Sleep(10 * time.Millisecond) // distinct modification times for the restart
	}
	// Over 400 after e: evicted down to 90% (360), oldest first: b, then c.
	for i, want := range []bool{true, false, false, true, true} {
		if _, err := os.Stat(c.path(ds[i].Hex())); (err == nil) != want {
			t.Errorf("blob %c cached = %v, want %v", "abcde"[i], err == nil, want)
		}
	}
	// A new cache on the same directory finds what is there.
	c2 := newCache(t, dir)
	if c2.Size() != 300 {
		t.Fatalf("restarted cache holds %d bytes, want 300", c2.Size())
	}
	if _, ok := c2.open(ds[3].Hex()); !ok {
		t.Fatal("blob d lost across a restart")
	}
}

// A blob larger than the cache keeps (a quarter of it) is passed through
// without a copy in tmp/, on upload and on read; a malformed digest is
// harmless.
func TestLargeBlobsPassThrough(t *testing.T) {
	inner := &memStore{blobs: map[string][]byte{}}
	dir := t.TempDir()
	c := newCache(t, dir)
	s := c.Wrap(inner)
	big := strings.Repeat("x", int(MinSize/4)+1)
	d, _, err := s.Put(context.Background(), strings.NewReader(big))
	if err != nil {
		t.Fatal(err)
	}
	if c.Size() != 0 {
		t.Fatalf("a blob over a quarter of the cache was kept: %d bytes", c.Size())
	}
	if got := readAll(t, s, d); len(got) != len(big) || c.Size() != 0 {
		t.Fatalf("read of a large blob: %d bytes, cache %d", len(got), c.Size())
	}
	if left, _ := os.ReadDir(filepath.Join(dir, "tmp")); len(left) != 0 {
		t.Fatalf("tmp/ holds %d files", len(left))
	}
	if err := s.Delete(context.Background(), core.Digest("sha256:x")); err != nil && !strings.Contains(err.Error(), "not") {
		t.Fatalf("delete of a malformed digest: %v", err)
	}
}

// Readers that miss the same blob at once copy it to tmp/ once; the others
// are served straight from the store. The reservation ends with the copy.
func TestOneFillPerBlob(t *testing.T) {
	inner := &memStore{blobs: map[string][]byte{}}
	body := []byte(strings.Repeat("model", 4000))
	d, _, _ := inner.Put(context.Background(), bytes.NewReader(body))
	dir := t.TempDir()
	c := newCache(t, dir)
	s := c.Wrap(inner)
	first, err := s.Get(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Get(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := first.(*fill); !ok {
		t.Fatal("the first miss does not fill the cache")
	}
	if _, ok := second.(*fill); ok {
		t.Fatal("a second concurrent miss copies the blob again")
	}
	if tmps, _ := os.ReadDir(filepath.Join(dir, "tmp")); len(tmps) != 1 {
		t.Fatalf("tmp/ holds %d copies, want 1", len(tmps))
	}
	_, _ = io.ReadAll(second)
	_ = second.Close()
	if b, _ := io.ReadAll(first); !bytes.Equal(b, body) {
		t.Fatal("first read")
	}
	_ = first.Close()
	if c.Size() != int64(len(body)) || len(c.filling) != 0 || c.fillBytes != 0 {
		t.Fatalf("after the fill: size %d, filling %v, fillBytes %d", c.Size(), c.filling, c.fillBytes)
	}
}

// An upload too large to keep frees its partial copy at once.
func TestLargeUploadFreesItsCopy(t *testing.T) {
	var truncated bool
	w := &failSafeWriter{w: io.Discard, limit: 4, abandon: func() { truncated = true }}
	_, _ = w.Write([]byte("abc"))
	_, _ = w.Write([]byte("def"))
	if !truncated || !errors.Is(w.err, errTooLarge) {
		t.Fatalf("abandon called = %v, err = %v", truncated, w.err)
	}
}

// sizedStore answers Get with a reader that knows its size, as the S3
// driver's does, and counts Stat calls.
type sizedStore struct {
	*memStore
	stats atomic.Int32
}

type sizedReader struct {
	io.ReadSeekCloser
	n int64
}

func (r sizedReader) Size() int64 { return r.n }

func (s *sizedStore) Get(ctx context.Context, d core.Digest) (io.ReadSeekCloser, error) {
	rc, err := s.memStore.Get(ctx, d)
	if err != nil {
		return nil, err
	}
	return sizedReader{rc, int64(len(s.blobs[d.Hex()]))}, nil
}

func (s *sizedStore) Stat(ctx context.Context, d core.Digest) (core.BlobInfo, error) {
	s.stats.Add(1)
	return s.memStore.Stat(ctx, d)
}

// A miss whose reader knows its size fills the cache without asking the
// store for the size again.
func TestMissUsesTheReadersSize(t *testing.T) {
	inner := &sizedStore{memStore: &memStore{blobs: map[string][]byte{}}}
	body := []byte(strings.Repeat("weights", 1000))
	d, _, _ := inner.Put(context.Background(), bytes.NewReader(body))
	c := newCache(t, t.TempDir())
	s := c.Wrap(inner)
	if got := readAll(t, s, d); !bytes.Equal(got, body) {
		t.Fatal("first read")
	}
	if n := inner.stats.Load(); n != 0 || c.Size() != int64(len(body)) {
		t.Fatalf("Stat calls = %d, cache bytes = %d; want none and the blob cached", n, c.Size())
	}
}
