// Package blobcache keeps blobs of remote blob stores (S3) on this node's
// disk, bounded in size with least-recently-used eviction, so the same
// Docker layer or jar pulled by many CI runners leaves the bucket once per
// node instead of once per pull.
//
// Blobs are content-addressed, so one cache serves every store: an entry is
// its digest. A read that misses streams the store's bytes to the client
// and to a temporary file at once; when the client has read the blob to
// the end and its sha256 matches, the file joins the cache. A range read
// (the client seeks elsewhere first) is served from the store without
// caching. Uploads are written through: the bytes sent to the store also
// fill the cache. Deleting a blob (GC, compaction) removes it here too.
//
// The cache survives restarts: on start it lists its directory, oldest
// file first, and drops what exceeds the bound. Files are never trusted
// beyond their name and size; a blob whose file is damaged on disk is
// still verified by the clients that check digests (OCI, npm, Maven).
package blobcache

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// MinSize is the smallest accepted cache bound.
const MinSize = 64 << 20

var (
	readsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "hangar_blob_cache_reads_total",
		Help: "Blob reads of cached stores by result: hit (served from this node's disk) or miss (read from the store).",
	}, []string{"result"})
	sizeBytes = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "hangar_blob_cache_size_bytes",
		Help: "Bytes held by this node's blob cache.",
	})
	evictedTotal = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "hangar_blob_cache_evictions_total",
		Help: "Blobs dropped from this node's blob cache to stay within storage.cache.max_size.",
	})
)

// RegisterMetrics adds the cache metrics to r. Registering twice is not an error.
func RegisterMetrics(r prometheus.Registerer) error {
	for _, c := range []prometheus.Collector{readsTotal, sizeBytes, evictedTotal} {
		if err := r.Register(c); err != nil {
			if _, ok := err.(prometheus.AlreadyRegisteredError); !ok { //nolint:errorlint // Register returns the value type
				return err
			}
		}
	}
	return nil
}

// Cache is a bounded directory of blobs.
type Cache struct {
	dir  string
	max  int64
	log  *slog.Logger
	mu   sync.Mutex
	lru  *list.List // front: most recently used
	byID map[string]*list.Element
	size int64
	// filling are the blobs being copied in from reads, and fillBytes
	// their total size: one copy per blob, and at most half the bound
	// in tmp/ at a time, however many readers miss at once.
	filling   map[string]bool
	fillBytes int64
}

type entry struct {
	hex  string
	size int64
	// touched is when the file's modification time last recorded a use.
	touched time.Time
}

// touchEvery bounds how often a hit records its use on disk (the order of
// use survives a restart through modification times): once a minute is
// enough for an order kept in memory meanwhile.
const touchEvery = time.Minute

// New opens (creating) the cache in dir, bounded to max bytes.
func New(dir string, max int64, log *slog.Logger) (*Cache, error) {
	if max < MinSize {
		return nil, fmt.Errorf("blob cache: max size %d is below %d bytes: %w", max, MinSize, core.ErrInvalid)
	}
	if log == nil {
		log = slog.Default()
	}
	c := &Cache{dir: dir, max: max, log: log, lru: list.New(), byID: map[string]*list.Element{}, filling: map[string]bool{}}
	for _, d := range []string{c.blobDir(), c.tmpDir()} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			return nil, fmt.Errorf("blob cache: %w", err)
		}
	}
	// Uploads and fills that a crash interrupted.
	if tmps, err := os.ReadDir(c.tmpDir()); err == nil {
		for _, t := range tmps {
			_ = os.Remove(filepath.Join(c.tmpDir(), t.Name()))
		}
	}
	type found struct {
		hex  string
		size int64
		at   time.Time
	}
	var files []found
	err := filepath.WalkDir(c.blobDir(), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return nil //nolint:nilerr // a file removed meanwhile
		}
		if name := d.Name(); validHex(name) && filepath.Base(filepath.Dir(p)) == name[:2] {
			files = append(files, found{hex: name, size: info.Size(), at: info.ModTime()})
		}
		// Anything else in the directory is not the cache's: left alone.
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("blob cache: list %s: %w", dir, err)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].at.Before(files[j].at) })
	for _, f := range files {
		c.byID[f.hex] = c.lru.PushFront(&entry{hex: f.hex, size: f.size})
		c.size += f.size
	}
	c.mu.Lock()
	c.evict()
	c.mu.Unlock()
	log.Info("blob cache ready", "dir", dir, "blobs", len(c.byID), "bytes", c.size, "max_bytes", max)
	return c, nil
}

func (c *Cache) blobDir() string { return filepath.Join(c.dir, "blobs") }
func (c *Cache) tmpDir() string  { return filepath.Join(c.dir, "tmp") }

func (c *Cache) path(hex string) string { return filepath.Join(c.blobDir(), hex[:2], hex) }

// maxBlob is the largest blob the cache keeps: one blob may not push out
// most of it, and a larger one is not copied to tmp/ at all.
func (c *Cache) maxBlob() int64 { return c.max / 4 }

func validHex(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil && strings.ToLower(s) == s
}

// open returns the cached file of hex, marking it used.
func (c *Cache) open(hex string) (*os.File, bool) {
	if !validHex(hex) {
		return nil, false
	}
	now := time.Now()
	touch := false
	c.mu.Lock()
	e, ok := c.byID[hex]
	if ok {
		c.lru.MoveToFront(e)
		if en := e.Value.(*entry); now.Sub(en.touched) >= touchEvery {
			en.touched, touch = now, true
		}
	}
	c.mu.Unlock()
	if !ok {
		return nil, false
	}
	f, err := os.Open(c.path(hex))
	if err != nil {
		c.remove(hex) // gone from disk: forget it
		return nil, false
	}
	if touch {
		_ = os.Chtimes(c.path(hex), now, now) // the order survives a restart
	}
	return f, true
}

// commit moves a complete, verified temporary file into the cache.
func (c *Cache) commit(tmp, hex string, size int64) {
	if size > c.maxBlob() {
		_ = os.Remove(tmp) // one blob may not push out most of the cache
		return
	}
	dst := c.path(hex)
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		_ = os.Remove(tmp)
		return
	}
	// Renamed under mu: an eviction or remove of the same blob cannot run
	// between the file appearing and the index knowing it.
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.byID[hex]; ok {
		_ = os.Remove(tmp) // kept already (another fill or upload)
		c.lru.MoveToFront(e)
		return
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		c.log.Warn("blob cache: keeping a blob failed", "digest", hex, "err", err)
		return
	}
	c.byID[hex] = c.lru.PushFront(&entry{hex: hex, size: size, touched: time.Now()})
	c.size += size
	c.evict()
}

// remove drops hex from the cache.
func (c *Cache) remove(hex string) {
	if !validHex(hex) {
		return // not a sha256 digest: never cached
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.byID[hex]; ok {
		c.size -= e.Value.(*entry).size
		c.lru.Remove(e)
		delete(c.byID, hex)
	}
	_ = os.Remove(c.path(hex))
	sizeBytes.Set(float64(c.size))
}

// evict drops least recently used blobs until the cache is within 90% of
// its bound. Called with mu held.
func (c *Cache) evict() {
	if c.size > c.max {
		for c.size > c.max*9/10 && c.lru.Len() > 0 {
			e := c.lru.Back()
			en := e.Value.(*entry)
			c.lru.Remove(e)
			delete(c.byID, en.hex)
			c.size -= en.size
			_ = os.Remove(c.path(en.hex))
			evictedTotal.Inc()
		}
	}
	sizeBytes.Set(float64(c.size))
}

// Size reports the bytes held.
func (c *Cache) Size() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.size
}

// Wrap returns s with reads served from and writes copied to the cache.
func (c *Cache) Wrap(s core.BlobStore) core.BlobStore { return &store{BlobStore: s, c: c} }

type store struct {
	core.BlobStore
	c *Cache
}

// Ping passes a health check on to the store when it has one.
// Unwrap returns the cached store: blob GC cleans its temporary uploads and
// walks its blobs, monitoring names its driver.
func (s *store) Unwrap() core.BlobStore { return s.BlobStore }

// Holds implements core.LocalHolder: a blob on this node's disk is served
// from it rather than redirected to the bucket.
func (s *store) Holds(d core.Digest) bool {
	hex := d.Hex()
	if !validHex(hex) {
		return false
	}
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	_, ok := s.c.byID[hex]
	return ok
}

func (s *store) Ping(ctx context.Context) error {
	if p, ok := s.BlobStore.(interface{ Ping(context.Context) error }); ok {
		return p.Ping(ctx)
	}
	return nil
}

// Get serves d from the cache, or from the store while filling the cache.
func (s *store) Get(ctx context.Context, d core.Digest) (io.ReadSeekCloser, error) {
	if f, ok := s.c.open(d.Hex()); ok {
		readsTotal.WithLabelValues("hit").Inc()
		return f, nil
	}
	readsTotal.WithLabelValues("miss").Inc()
	rc, err := s.BlobStore.Get(ctx, d)
	if err != nil {
		return nil, err
	}
	if !validHex(d.Hex()) {
		return rc, nil
	}
	// The size, from the reader when it knows it (the S3 driver's does,
	// from its response), else from the store: one request less per miss.
	var size int64
	if sz, ok := rc.(interface{ Size() int64 }); ok {
		size = sz.Size()
	} else {
		info, err := s.Stat(ctx, d)
		if err != nil {
			return rc, nil //nolint:nilerr // unknown size: served without a copy
		}
		size = info.Size
	}
	if size > s.c.maxBlob() {
		return rc, nil // too large to keep
	}
	if !s.c.startFill(d.Hex(), size) {
		return rc, nil // copied in by another read already, or tmp/ is full
	}
	tmp, err := os.CreateTemp(s.c.tmpDir(), "fill-*")
	if err != nil {
		s.c.endFill(d.Hex(), size)
		return rc, nil //nolint:nilerr // serving matters more than caching
	}
	return &fill{ReadSeekCloser: rc, c: s.c, hex: d.Hex(), size: size, tmp: tmp, h: sha256.New(), teeing: true}, nil
}

// startFill reserves a copy of hex (size bytes) into tmp/: false when one
// is under way or the copies in progress would take more than half the
// cache's bound.
func (c *Cache) startFill(hex string, size int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.filling[hex] || c.fillBytes+size > c.max/2 {
		return false
	}
	c.filling[hex] = true
	c.fillBytes += size
	return true
}

func (c *Cache) endFill(hex string, size int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.filling[hex] {
		delete(c.filling, hex)
		c.fillBytes -= size
	}
}

// Put stores r and copies it into the cache.
func (s *store) Put(ctx context.Context, r io.Reader) (core.Digest, int64, error) {
	tmp, err := os.CreateTemp(s.c.tmpDir(), "put-*")
	if err != nil {
		return s.BlobStore.Put(ctx, r)
	}
	name := tmp.Name()
	h := sha256.New()
	// A blob too large to keep frees its partial copy at once rather than
	// when the store has taken all of it.
	w := &failSafeWriter{w: io.MultiWriter(tmp, h), limit: s.c.maxBlob(), abandon: func() { _ = tmp.Truncate(0) }}
	d, n, err := s.BlobStore.Put(ctx, io.TeeReader(r, w))
	closeErr := tmp.Close()
	if err != nil || w.err != nil || closeErr != nil || hex.EncodeToString(h.Sum(nil)) != d.Hex() {
		_ = os.Remove(name)
		return d, n, err
	}
	s.c.commit(name, d.Hex(), n)
	return d, n, nil
}

// Delete removes d from the store and the cache.
func (s *store) Delete(ctx context.Context, d core.Digest) error {
	err := s.BlobStore.Delete(ctx, d)
	s.c.remove(d.Hex())
	return err
}

// failSafeWriter stops writing after the first error instead of failing
// the upload: the cache copy is abandoned, the store copy goes on.
type failSafeWriter struct {
	w       io.Writer
	err     error
	limit   int64 // bytes the copy may take; more abandons it
	written int64
	abandon func() // called once when the copy is given up
}

var errTooLarge = errors.New("larger than the cache keeps")

func (f *failSafeWriter) Write(p []byte) (int, error) {
	if f.err == nil && f.limit > 0 && f.written+int64(len(p)) > f.limit {
		f.err = errTooLarge
		if f.abandon != nil {
			f.abandon()
		}
	}
	if f.err == nil {
		if _, err := f.w.Write(p); err != nil {
			f.err = err
			if f.abandon != nil {
				f.abandon()
			}
		}
		f.written += int64(len(p))
	}
	return len(p), nil
}

// fill reads a blob from the store and copies what is read in order from
// the start to a temporary file; a complete, verified copy joins the cache.
type fill struct {
	io.ReadSeekCloser
	c      *Cache
	hex    string
	size   int64 // reserved with startFill
	tmp    *os.File
	h      hash.Hash
	pos    int64 // read position of the client
	copied int64 // bytes written to tmp, from offset 0
	teeing bool
	done   bool
}

func (f *fill) Read(p []byte) (int, error) {
	n, err := f.ReadSeekCloser.Read(p)
	if n > 0 {
		end := f.pos + int64(n)
		switch {
		case !f.teeing || end <= f.copied:
			// Not copying, or bytes copied already (a reader that went back,
			// as http.ServeContent does after sniffing the type).
		case f.pos > f.copied:
			f.abandon() // a gap: the copy cannot be completed in order
		case end > f.c.maxBlob():
			f.abandon() // larger than the cache keeps
		default:
			tail := p[f.copied-f.pos : n]
			if _, werr := f.tmp.Write(tail); werr != nil {
				f.abandon()
			} else {
				f.h.Write(tail)
				f.copied = end
			}
		}
		f.pos = end
	}
	// Whole once every byte is copied: a reader that knows the size (io.CopyN,
	// as http.ServeContent uses) stops there and never sees io.EOF.
	if f.teeing && f.pos == f.copied && (f.copied == f.size || errors.Is(err, io.EOF)) {
		f.finish()
	}
	return n, err
}

func (f *fill) Seek(offset int64, whence int) (int64, error) {
	p, err := f.ReadSeekCloser.Seek(offset, whence)
	if err == nil {
		f.pos = p
	}
	return p, err
}

// finish keeps the copy when it is the blob it claims to be.
func (f *fill) finish() {
	if f.done {
		return
	}
	f.done, f.teeing = true, false
	defer f.c.endFill(f.hex, f.size)
	name := f.tmp.Name()
	if err := f.tmp.Close(); err != nil || hex.EncodeToString(f.h.Sum(nil)) != f.hex {
		_ = os.Remove(name)
		return
	}
	f.c.commit(name, f.hex, f.copied)
}

func (f *fill) abandon() {
	if f.teeing {
		f.teeing = false
		name := f.tmp.Name()
		_ = f.tmp.Close()
		_ = os.Remove(name)
		f.c.endFill(f.hex, f.size)
	}
}

func (f *fill) Close() error {
	err := f.ReadSeekCloser.Close()
	if !f.done {
		f.abandon()
	}
	return err
}
