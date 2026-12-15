package huggingface

// Xet uploads to hosted repositories.
//
// huggingface_hub with hf_xet installed (the default) uploads through Xet
// only: it asks api/{models|datasets}/{repo_id}/xet-write-token/{rev} for a
// CAS endpoint and token, chunks every file, uploads the chunks in xorbs
// and describes the files in a shard, then commits them by sha256 as for
// LFS. Hangar serves that CAS under /repository/{repo}/_xet:
//
//	POST _xet/v1/xorbs/default/{hash}  a xorb: chunks, kept (with their offsets) for later shards
//	POST _xet/v1/shards                file descriptions: each file is rebuilt from its
//	                                   chunks, checked against its sha256 and stored like an
//	                                   LFS upload, so the commit that follows names it
//	GET  _xet/v1/chunks/...            global deduplication: none (404)
//	POST _xet/v1/telemetry             accepted and dropped
//
// Upload grants and /v2/shards answer 404, which makes the client use the
// endpoints above. Downloads stay plain HTTP: resolve/ never names a Xet
// hash, so clients do not ask for a read token.
//
// Formats (xet-core): a xorb is a run of chunks, each an 8-byte header
// (version 0, 3-byte little-endian compressed length, scheme, 3-byte
// uncompressed length) and its data, uncompressed, LZ4 frame or byte
// grouped by 4 then LZ4, followed by a footer starting "XETBLOB". A shard
// is a 48-byte header, then file entries of 48-byte records: a header
// (file hash, flags, entry count), one record per xorb range (xorb hash,
// flags, unpacked bytes, first and end chunk index), optional verification
// records, and an optional record holding the sha256; a bookend of 0xff
// ends them. Hashes are four little-endian u64, written as hex u64 by u64.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/pierrec/lz4/v4"

	"github.com/ismoilovdevml/hangar/internal/core"
)

const (
	// xorbPrefix holds the uploaded xorbs, by hash.
	xorbPrefix = "_xet/xorbs/"
	// maxXorbBytes bounds a xorb (xet-core targets 64 MiB of chunks).
	maxXorbBytes = 80 << 20
	// maxShardBytes bounds a shard.
	maxShardBytes = 64 << 20
	// maxShardFiles and maxShardRebuild bound what one shard makes the
	// server rebuild: its records can point at the same chunks again and
	// again, so a small shard could otherwise ask for terabytes.
	maxShardFiles   = 100000
	maxShardRebuild = 1 << 40
	// xorbKeep is how long a chunk store (xorb) no shard used is kept.
	// hf_xet remembers the xorbs it uploaded for three weeks and leaves them
	// out of later uploads of the same content, so they must outlive that.
	xorbKeep = 30 * 24 * time.Hour
	// xorbTouchAfter: a xorb a shard uses is marked used again at most
	// this often.
	xorbTouchAfter = 24 * time.Hour
	// xetCollectEvery bounds how often a repository's unused xorbs are
	// looked for, after a shard.
	xetCollectEvery = time.Hour
	// maxXetChunk is the largest uncompressed chunk (2 x 64 KiB).
	maxXetChunk = 128 << 10
	// maxXorbChunks bounds the chunks of a xorb.
	maxXorbChunks = 64 << 10
	// xetTokenTTL is the lifetime of a CAS token; the client refreshes it.
	xetTokenTTL = time.Hour
	// shardRecord is the size of every shard record.
	shardRecord = 48
	// shardHeaderSize is the size of the shard header.
	shardHeaderSize = 48
)

// shardTag starts every shard.
var shardTag = []byte{'H', 'F', 'R', 'e', 'p', 'o', 'M', 'e', 't', 'a', 'D', 'a', 't', 'a', 0, 85, 105, 103, 69, 106, 123,
	129, 87, 131, 165, 189, 217, 92, 205, 209, 74, 169}

const (
	fileFlagVerification = 1 << 31
	fileFlagMetadataExt  = 1 << 30
)

// xetHex writes a Xet hash (32 bytes, four little-endian u64) as Xet does.
func xetHex(b []byte) string {
	var s strings.Builder
	for i := range 4 {
		fmt.Fprintf(&s, "%016x", binary.LittleEndian.Uint64(b[8*i:]))
	}
	return s.String()
}

// isBookend reports a record of all 0xff, which ends a shard section.
func isBookend(b []byte) bool {
	for _, c := range b[:32] {
		if c != 0xff {
			return false
		}
	}
	return true
}

// xetToken serves api/{kind}/{repo_id}/xet-write-token/{rev}: a CAS
// endpoint of this repository and a token for it, as JSON (what hf_xet
// reads) and in the X-Xet-* headers (what huggingface_hub reads). The token
// is a Hangar token limited to reading and writing this repository for an
// hour; the client asks for another before it expires.
func (h *handler) xetToken(w http.ResponseWriter, r *http.Request) {
	repo, ctx, p, ok := h.write(w, r)
	if !ok {
		return
	}
	if h.deps.Tokens == nil {
		h.writeError(w, r, fmt.Errorf("xet uploads need token issuing: %w", core.ErrNotImplemented))
		return
	}
	token, exp, err := h.deps.Tokens.Issue(ctx, p, core.TokenRequest{
		Scopes: []core.Privilege{core.RepoPrivilege(repo.Name, core.ActionRead), core.RepoPrivilege(repo.Name, core.ActionWrite)},
		TTL:    xetTokenTTL,
		Name:   "hf xet upload (" + repo.Name + ")",
	})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	cas := strings.TrimSuffix(h.deps.BaseURL, "/") + "/repository/" + repo.Name + "/_xet"
	w.Header().Set("X-Xet-Cas-Url", cas)
	w.Header().Set("X-Xet-Access-Token", token)
	w.Header().Set("X-Xet-Token-Expiration", strconv.FormatInt(exp.Unix(), 10))
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"casUrl": cas, "exp": exp.Unix(), "accessToken": token})
}

// xetAuth authorizes a write to the hosted repository of a CAS request.
func (h *handler) xetAuth(w http.ResponseWriter, r *http.Request) (*core.Repository, context.Context, bool) {
	repo, ctx, _, ok := h.write(w, r)
	return repo, ctx, ok
}

// xetNotFound answers the CAS endpoints Hangar does not offer (upload
// grants, /v2/shards, global deduplication) so the client uses others.
func (h *handler) xetNotFound(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := h.xetAuth(w, r); !ok {
		return
	}
	h.writeError(w, r, fmt.Errorf("%s: %w", r.URL.Path, core.ErrNotFound))
}

// xetTelemetry accepts the client's telemetry and drops it.
func (h *handler) xetTelemetry(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := h.xetAuth(w, r); !ok {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 1<<20))
	w.WriteHeader(http.StatusOK)
}

// xorbChunks reads the chunk offsets of a xorb from its headers. The chunks
// run from offset 0 to the footer ("XETBLOB").
func xorbChunks(r io.ReaderAt, size int64) ([]uint32, error) {
	var offsets []uint32
	var hd [8]byte
	pos := int64(0)
	for pos < size {
		if _, err := r.ReadAt(hd[:min(8, size-pos)], pos); err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if size-pos >= 7 && string(hd[:7]) == "XETBLOB" {
			break
		}
		if size-pos < 8 {
			return nil, errors.New("truncated chunk header")
		}
		comp, scheme, raw := int64(hd[1])|int64(hd[2])<<8|int64(hd[3])<<16, hd[4], int64(hd[5])|int64(hd[6])<<8|int64(hd[7])<<16
		switch {
		case hd[0] != 0:
			return nil, fmt.Errorf("chunk %d: version %d", len(offsets), hd[0])
		case scheme > 2:
			return nil, fmt.Errorf("chunk %d: compression scheme %d", len(offsets), scheme)
		case raw > maxXetChunk || comp > 2*maxXetChunk || (scheme == 0 && comp != raw):
			return nil, fmt.Errorf("chunk %d: lengths %d/%d", len(offsets), comp, raw)
		case pos+8+comp > size:
			return nil, fmt.Errorf("chunk %d: runs past the xorb", len(offsets))
		case len(offsets) == maxXorbChunks:
			return nil, fmt.Errorf("more than %d chunks", maxXorbChunks)
		}
		offsets = append(offsets, uint32(pos))
		pos += 8 + comp
	}
	if len(offsets) == 0 {
		return nil, errors.New("no chunks")
	}
	return offsets, nil
}

// xetXorb serves POST _xet/v1/xorbs/default/{hash}.
func (h *handler) xetXorb(w http.ResponseWriter, r *http.Request) {
	repo, ctx, ok := h.xetAuth(w, r)
	if !ok {
		return
	}
	hash := chi.URLParam(r, "hash")
	if chi.URLParam(r, "prefix") != "default" || !oidRE.MatchString(hash) {
		h.writeError(w, r, fmt.Errorf("xorb %q: %w", hash, core.ErrInvalid))
		return
	}
	if a, err := h.deps.Components.GetAsset(ctx, repo.ID, xorbPrefix+hash); err == nil && a != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, maxXorbBytes))
		h.touchXorb(ctx, repo, a)
		writeJSON(w, http.StatusOK, map[string]any{"was_inserted": false})
		return
	}
	tmp, err := os.CreateTemp("", "hangar-xorb-*")
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	defer func() { _ = tmp.Close(); _ = os.Remove(tmp.Name()) }()
	n, err := io.Copy(tmp, io.LimitReader(r.Body, maxXorbBytes+1))
	if err != nil {
		h.writeError(w, r, fmt.Errorf("read xorb: %w", err))
		return
	}
	if n > maxXorbBytes {
		h.writeError(w, r, fmt.Errorf("xorb larger than %d bytes: %w", maxXorbBytes, core.ErrInvalid))
		return
	}
	offsets, err := xorbChunks(tmp, n)
	if err != nil {
		h.writeError(w, r, fmt.Errorf("xorb %s: %w: %w", hash, err, core.ErrInvalid))
		return
	}
	if err := core.CheckQuota(ctx, h.deps.Components, repo, n); err != nil {
		h.writeError(w, r, err)
		return
	}
	bs, err := h.deps.Blobs.ForRepository(ctx, repo)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		h.writeError(w, r, err)
		return
	}
	d, size, err := bs.Put(ctx, tmp)
	if err != nil {
		h.writeError(w, r, fmt.Errorf("store xorb: %w", err))
		return
	}
	packed := make([]byte, 4*len(offsets))
	for i, o := range offsets {
		binary.LittleEndian.PutUint32(packed[4*i:], o)
	}
	if _, _, err := h.deps.Components.Publish(ctx, repo, core.PublishRequest{Assets: []*core.Asset{{
		Path: xorbPrefix + hash, Kind: core.AssetMetadata, BlobDigest: d, Size: size, ContentType: "application/octet-stream",
		Attributes: map[string]any{"chunks": base64.StdEncoding.EncodeToString(packed)},
	}}, Replace: true}); err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"was_inserted": true})
}

// xetHeadXorb serves HEAD _xet/v1/xorbs/default/{hash}: 200 when stored.
func (h *handler) xetHeadXorb(w http.ResponseWriter, r *http.Request) {
	repo, ctx, ok := h.xetAuth(w, r)
	if !ok {
		return
	}
	if a, err := h.deps.Components.GetAsset(ctx, repo.ID, xorbPrefix+chi.URLParam(r, "hash")); err != nil || a == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// xetRange is one xorb range of a shard's file: chunks [start, end).
type xetRange struct {
	xorb       string
	bytes      int64
	start, end uint32
}

// xetFile is a file a shard describes.
type xetFile struct {
	hash   string
	sha256 string // empty when the shard holds none
	ranges []xetRange
	size   int64
}

// parseShard reads the files of a shard. The file section follows the
// header and ends with a bookend, as xet-core reads it; the footer and the
// lookup tables after it are not needed.
func parseShard(b []byte) ([]xetFile, error) {
	if len(b) < shardHeaderSize || !bytes.Equal(b[:32], shardTag) {
		return nil, errors.New("not a shard")
	}
	off, end := uint64(shardHeaderSize), uint64(len(b))
	var files []xetFile
	rec := func() ([]byte, error) {
		if off+shardRecord > end {
			return nil, errors.New("file section runs past the shard")
		}
		r := b[off : off+shardRecord]
		off += shardRecord
		return r, nil
	}
	for {
		hd, err := rec()
		if err != nil {
			return nil, err
		}
		if isBookend(hd) {
			return files, nil
		}
		flags, count := binary.LittleEndian.Uint32(hd[32:]), binary.LittleEndian.Uint32(hd[36:])
		if uint64(count)*shardRecord > end-off {
			return nil, errors.New("file entry count runs past the section")
		}
		f := xetFile{hash: xetHex(hd[:32])}
		for range count {
			e, _ := rec()
			start, end := binary.LittleEndian.Uint32(e[40:]), binary.LittleEndian.Uint32(e[44:])
			if end <= start {
				return nil, fmt.Errorf("file %s: empty chunk range", f.hash)
			}
			r := xetRange{xorb: xetHex(e[:32]), bytes: int64(binary.LittleEndian.Uint32(e[36:])), start: start, end: end}
			f.ranges = append(f.ranges, r)
			f.size += r.bytes
		}
		if flags&fileFlagVerification != 0 {
			for range count {
				if _, err := rec(); err != nil {
					return nil, err
				}
			}
		}
		if flags&fileFlagMetadataExt != 0 {
			e, err := rec()
			if err != nil {
				return nil, err
			}
			f.sha256 = xetHex(e[:32])
		}
		files = append(files, f)
	}
}

// xetShard serves POST _xet/v1/shards: every file of the shard is rebuilt
// from its chunks, checked against its sha256 and recorded as uploaded.
func (h *handler) xetShard(w http.ResponseWriter, r *http.Request) {
	repo, ctx, ok := h.xetAuth(w, r)
	if !ok {
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxShardBytes+1))
	if err != nil {
		h.writeError(w, r, fmt.Errorf("read shard: %w", err))
		return
	}
	if len(body) > maxShardBytes {
		h.writeError(w, r, fmt.Errorf("shard larger than %d bytes: %w", maxShardBytes, core.ErrInvalid))
		return
	}
	files, err := parseShard(body)
	if err != nil {
		h.log.WarnContext(ctx, "xet shard refused", "repository", repo.Name, "bytes", len(body), "error", err)
		h.writeError(w, r, fmt.Errorf("shard: %w: %w", err, core.ErrInvalid))
		return
	}
	bs, err := h.deps.Blobs.ForRepository(ctx, repo)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	if len(files) > maxShardFiles {
		h.writeError(w, r, fmt.Errorf("shard: more than %d files: %w", maxShardFiles, core.ErrInvalid))
		return
	}
	var total int64
	for _, f := range files {
		total += f.size
		for _, rg := range f.ranges {
			if rg.bytes > int64(rg.end-rg.start)*maxXetChunk {
				h.writeError(w, r, fmt.Errorf("file %s: %d bytes from %d chunks: %w", f.hash, rg.bytes, rg.end-rg.start, core.ErrInvalid))
				return
			}
		}
	}
	if total > maxShardRebuild {
		h.writeError(w, r, fmt.Errorf("shard: its files hold more than %d bytes: %w", int64(maxShardRebuild), core.ErrInvalid))
		return
	}
	p := core.PrincipalFrom(ctx)
	xorbs := map[string]*xorbRef{}
	for _, f := range files {
		if f.size > maxFileBytes {
			h.writeError(w, r, fmt.Errorf("file %s: larger than %d bytes: %w", f.hash, int64(maxFileBytes), core.ErrInvalid))
			return
		}
		if f.sha256 != "" {
			if n, done := h.uploaded(ctx, repo, f.sha256); done && n == f.size {
				continue
			}
		}
		if err := core.CheckQuota(ctx, h.deps.Components, repo, f.size); err != nil {
			h.writeError(w, r, err)
			return
		}
		d, n, err := h.rebuild(ctx, repo, bs, f, xorbs)
		if err != nil {
			h.writeError(w, r, err)
			return
		}
		if n != f.size || (f.sha256 != "" && d.Hex() != f.sha256) {
			h.writeError(w, r, fmt.Errorf("file %s: rebuilt %d bytes with sha256 %s, the shard says %d bytes, sha256 %s: %w",
				f.hash, n, d.Hex(), f.size, f.sha256, core.ErrInvalid))
			return
		}
		marker, _ := json.Marshal(map[string]any{"oid": d.Hex(), "size": n, "by": p.Name, "xet": f.hash})
		if err := h.storeJSON(ctx, repo, uploadPrefix+d.Hex()+".json", marker); err != nil {
			h.writeError(w, r, err)
			return
		}
	}
	// Every xorb the shard names is in use, also those of files uploaded
	// before (not rebuilt now): the client counts on them.
	for _, f := range files {
		for _, rg := range f.ranges {
			if _, seen := xorbs[rg.xorb]; !seen {
				if x, err := h.xorb(ctx, repo, rg.xorb, xorbs); err == nil {
					xorbs[rg.xorb] = x
				}
			}
		}
	}
	for _, x := range xorbs {
		h.touchXorb(ctx, repo, x.asset)
	}
	h.startCollect(ctx, repo, xorbs)
	writeJSON(w, http.StatusOK, map[string]any{"result": 1})
}

// touchXorb marks a xorb used now (its updated_at), at most daily: a
// client may leave it out of uploads for weeks yet.
func (h *handler) touchXorb(ctx context.Context, repo *core.Repository, a *core.Asset) {
	if a == nil || h.now().Sub(a.UpdatedAt) < xorbTouchAfter {
		return
	}
	if _, _, err := h.deps.Components.Publish(ctx, repo, core.PublishRequest{Assets: []*core.Asset{{
		Path: a.Path, Kind: core.AssetMetadata, BlobDigest: a.BlobDigest, Size: a.Size, ContentType: a.ContentType,
		Attributes: a.Attributes,
	}}, Replace: true}); err != nil {
		h.log.WarnContext(ctx, "xet: marking a xorb used", "repository", repo.Name, "path", a.Path, "error", err)
	}
}

// startCollect runs collectXorbs for repo in the background, at most once
// per xetCollectEvery on this node: it lists every xorb of the repository,
// which the upload that happened to come due should not wait for.
func (h *handler) startCollect(ctx context.Context, repo *core.Repository, xorbs map[string]*xorbRef) {
	now := h.now()
	if last, loaded := h.xetCollected.LoadOrStore(repo.ID, now); loaded {
		if now.Sub(last.(time.Time)) < xetCollectEvery || !h.xetCollected.CompareAndSwap(repo.ID, last, now) {
			return // not due, or another upload started it
		}
	}
	inUse := make(map[string]bool, len(xorbs))
	for hash := range xorbs {
		inUse[hash] = true
	}
	go h.collectXorbs(context.WithoutCancel(ctx), repo, inUse, now)
}

// collectXorbs deletes the xorbs of repo no upload used for xorbKeep: the
// files they were uploaded for were rebuilt long ago, and no client still
// counts on them. At most hourly per repository.
func (h *handler) collectXorbs(ctx context.Context, repo *core.Repository, inUse map[string]bool, now time.Time) {
	sys := core.WithPrincipal(ctx, xetCollector)
	q := core.AssetQuery{RepositoryID: repo.ID, PathPrefix: xorbPrefix, Limit: core.MaxPageSize}
	deleted := 0
	for {
		page, err := h.deps.Components.ListAssets(sys, q)
		if err != nil {
			h.log.WarnContext(ctx, "xet: listing xorbs", "repository", repo.Name, "error", err)
			return
		}
		for _, a := range page.Items {
			if now.Sub(a.UpdatedAt) <= xorbKeep || inUse[strings.TrimPrefix(a.Path, xorbPrefix)] {
				continue
			}
			if err := h.deps.Components.DeleteAsset(sys, repo, a.Path); err != nil && !errors.Is(err, core.ErrNotFound) {
				h.log.WarnContext(ctx, "xet: deleting an unused xorb", "repository", repo.Name, "path", a.Path, "error", err)
				continue
			}
			deleted++
		}
		if page.NextCursor == "" {
			break
		}
		q.Cursor = page.NextCursor
	}
	if deleted > 0 {
		h.log.InfoContext(ctx, "xet: unused xorbs deleted", "repository", repo.Name, "deleted", deleted)
	}
}

// xetCollector deletes unused xorbs: the repository's own housekeeping,
// not the uploader's delete.
var xetCollector = &core.Principal{Name: "system", Kind: core.PrincipalServiceAccount, Source: "system", Roles: []string{"Admin"}}

// xorbRef is a stored xorb: its blob and chunk offsets.
type xorbRef struct {
	blob    core.Digest
	size    int64
	offsets []uint32
	asset   *core.Asset
}

func (h *handler) xorb(ctx context.Context, repo *core.Repository, hash string, cache map[string]*xorbRef) (*xorbRef, error) {
	if x, ok := cache[hash]; ok {
		return x, nil
	}
	a, err := h.deps.Components.GetAsset(ctx, repo.ID, xorbPrefix+hash)
	if err != nil || a == nil {
		return nil, fmt.Errorf("xorb %s was not uploaded to %s: %w", hash, repo.Name, core.ErrInvalid)
	}
	s, _ := a.Attributes["chunks"].(string)
	packed, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(packed) == 0 || len(packed)%4 != 0 {
		return nil, fmt.Errorf("xorb %s: chunk index unreadable: %w", hash, core.ErrInvalid)
	}
	x := &xorbRef{blob: a.BlobDigest, size: a.Size, offsets: make([]uint32, len(packed)/4), asset: a}
	for i := range x.offsets {
		x.offsets[i] = binary.LittleEndian.Uint32(packed[4*i:])
	}
	cache[hash] = x
	return x, nil
}

// rebuild stores the content of f, decoded from its xorb ranges.
func (h *handler) rebuild(ctx context.Context, repo *core.Repository, bs core.BlobStore, f xetFile, cache map[string]*xorbRef) (core.Digest, int64, error) {
	refs := make([]*xorbRef, len(f.ranges))
	for i, rg := range f.ranges {
		x, err := h.xorb(ctx, repo, rg.xorb, cache)
		if err != nil {
			return "", 0, err
		}
		if int(rg.end) > len(x.offsets) {
			return "", 0, fmt.Errorf("file %s: chunks %d..%d of xorb %s, which has %d: %w", f.hash, rg.start, rg.end, rg.xorb, len(x.offsets), core.ErrInvalid)
		}
		refs[i] = x
	}
	pr, pw := io.Pipe()
	go func() {
		var err error
		for i, rg := range f.ranges {
			if err = decodeRange(ctx, bs, refs[i], rg, pw); err != nil {
				err = fmt.Errorf("file %s, xorb %s: %w", f.hash, rg.xorb, err)
				break
			}
		}
		_ = pw.CloseWithError(err)
	}()
	d, n, err := bs.Put(ctx, pr)
	_ = pr.CloseWithError(io.ErrClosedPipe)
	if err != nil {
		var invalid *xetDecodeError
		if errors.As(err, &invalid) {
			return "", 0, fmt.Errorf("%w: %w", err, core.ErrInvalid)
		}
		return "", 0, err
	}
	return d, n, nil
}

// xetDecodeError is a chunk that does not decode.
type xetDecodeError struct{ msg string }

func (e *xetDecodeError) Error() string { return e.msg }

// decodeRange writes the uncompressed chunks [rg.start, rg.end) of xorb x.
func decodeRange(ctx context.Context, bs core.BlobStore, x *xorbRef, rg xetRange, w io.Writer) error {
	rc, err := bs.Get(ctx, x.blob)
	if err != nil {
		return err
	}
	defer rc.Close()
	if _, err := rc.Seek(int64(x.offsets[rg.start]), io.SeekStart); err != nil {
		return err
	}
	var written int64
	var hd [8]byte
	for i := rg.start; i < rg.end; i++ {
		if _, err := io.ReadFull(rc, hd[:]); err != nil {
			return &xetDecodeError{fmt.Sprintf("chunk %d: %v", i, err)}
		}
		comp, scheme, raw := int64(hd[1])|int64(hd[2])<<8|int64(hd[3])<<16, hd[4], int(hd[5])|int(hd[6])<<8|int(hd[7])<<16
		data := make([]byte, comp)
		if _, err := io.ReadFull(rc, data); err != nil {
			return &xetDecodeError{fmt.Sprintf("chunk %d: %v", i, err)}
		}
		out, err := decodeChunk(scheme, data, raw)
		if err != nil {
			return &xetDecodeError{fmt.Sprintf("chunk %d: %v", i, err)}
		}
		if _, err := w.Write(out); err != nil {
			return err
		}
		written += int64(len(out))
	}
	if written != rg.bytes {
		return &xetDecodeError{fmt.Sprintf("chunks %d..%d hold %d bytes, the shard says %d", rg.start, rg.end, written, rg.bytes)}
	}
	return nil
}

// decodeChunk uncompresses one chunk of raw bytes.
func decodeChunk(scheme byte, data []byte, raw int) ([]byte, error) {
	if scheme == 0 {
		if len(data) != raw {
			return nil, errors.New("length mismatch")
		}
		return data, nil
	}
	out, err := io.ReadAll(io.LimitReader(lz4.NewReader(bytes.NewReader(data)), int64(raw)+1))
	if err != nil {
		return nil, fmt.Errorf("lz4: %w", err)
	}
	if len(out) != raw {
		return nil, fmt.Errorf("uncompressed to %d bytes, want %d", len(out), raw)
	}
	if scheme == 2 {
		out = bg4Regroup(out)
	}
	return out, nil
}

// bg4Regroup undoes byte grouping: the input holds the bytes 0, 1, 2 and 3
// of every 4-byte word in four runs.
func bg4Regroup(g []byte) []byte {
	n := len(g)
	split, rem := n/4, n%4
	sizes := [4]int{split, split, split, split}
	for i := range rem {
		sizes[i]++
	}
	out := make([]byte, n)
	start := 0
	for k := range 4 {
		for i := range sizes[k] {
			out[4*i+k] = g[start+i]
		}
		start += sizes[k]
	}
	return out
}
