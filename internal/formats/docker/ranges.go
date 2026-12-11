package docker

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/proxy"
)

// Ranged downloads of blobs a proxy repository has not cached yet.
//
// Clients that fetch a blob in parallel parts (Ollama splits model weights
// into up to 16 byte ranges) must get exactly the bytes they ask for: a
// cache miss answered with the whole blob would land at the wrong offsets.
// A range request on a miss is therefore sent on to the remote as a range,
// and the whole blob is fetched into the cache once, in the background,
// for the requests after it.

// blobFills tracks background cache fills, one per repository and digest.
type blobFills struct {
	mu         sync.Mutex
	running    map[string]bool
	background int // fills started for range requests, running now
}

// maxBackgroundFills bounds the downloads range requests start on a node:
// past it a range is served from the remote without filling the cache.
const maxBackgroundFills = 16

// startBackground is start for a fill no client waits on, within
// maxBackgroundFills.
func (f *blobFills) startBackground(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.running[key] || f.background >= maxBackgroundFills {
		return false
	}
	if f.running == nil {
		f.running = map[string]bool{}
	}
	f.running[key] = true
	f.background++
	return true
}

func (f *blobFills) doneBackground(key string) {
	f.mu.Lock()
	delete(f.running, key)
	f.background--
	f.mu.Unlock()
}

// start reports whether the caller should run the fill for key; false if
// one is already running.
func (f *blobFills) start(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.running[key] {
		return false
	}
	if f.running == nil {
		f.running = map[string]bool{}
	}
	f.running[key] = true
	return true
}

func (f *blobFills) done(key string) {
	f.mu.Lock()
	delete(f.running, key)
	f.mu.Unlock()
}

// fillKey names the download of blob d into repo.
func fillKey(repo *core.Repository, d core.Digest) string { return repo.ID + "\x00" + string(d) }

// byteRange is one "bytes=first-last" range; last -1 means to the end.
type byteRange struct{ first, last int64 }

// parseSingleRange parses a Range header with one byte range. Suffix
// ranges ("bytes=-500") and lists are not handled (ok false): the caller
// then serves the whole blob as before.
func parseSingleRange(h string) (byteRange, bool) {
	spec, ok := strings.CutPrefix(strings.TrimSpace(h), "bytes=")
	if !ok || strings.Contains(spec, ",") {
		return byteRange{}, false
	}
	a, b, ok := strings.Cut(spec, "-")
	if !ok || a == "" {
		return byteRange{}, false
	}
	first, err := strconv.ParseInt(a, 10, 64)
	if err != nil || first < 0 {
		return byteRange{}, false
	}
	last := int64(-1)
	if b != "" {
		if last, err = strconv.ParseInt(b, 10, 64); err != nil || last < first {
			return byteRange{}, false
		}
	}
	return byteRange{first, last}, true
}

// proxyBlobRange answers a GET with a Range header for a blob repo has not
// cached: the range comes from the remote, and a background download fills
// the cache with the whole blob. served false with a nil error means the
// range could not be handled this way; the caller serves the whole blob.
func (h *handler) proxyBlobRange(w http.ResponseWriter, r *http.Request, repo *core.Repository, image string, d core.Digest, remoteName, path string) (served bool, err error) {
	rg, ok := parseSingleRange(r.Header.Get("Range"))
	if !ok {
		return false, nil
	}
	ctx := r.Context()
	up, err := h.deps.Upstreams.ForRepository(ctx, repo)
	if err != nil {
		return false, err
	}
	want := "bytes=" + strconv.FormatInt(rg.first, 10) + "-"
	if rg.last >= 0 {
		want += strconv.FormatInt(rg.last, 10)
	}
	resp, err := up.Fetch(ctx, core.UpstreamRequest{Path: path, Package: remoteName, Header: http.Header{"Range": {want}}})
	if err != nil {
		return false, err
	}
	defer closeBody(resp)
	copyRateLimit(w.Header(), resp.Header)
	hd := w.Header()
	hd.Set("Content-Type", "application/octet-stream")
	hd.Set("Docker-Content-Digest", string(d))
	hd.Set("Accept-Ranges", "bytes")
	proxy.NoteCacheMiss(ctx, nil)
	if resp.StatusCode == http.StatusPartialContent || resp.StatusCode == http.StatusOK {
		// The remote has the blob: download it whole into the cache once.
		h.fillInBackground(ctx, repo, image, d, remoteName, path)
	}
	switch resp.StatusCode {
	case http.StatusPartialContent:
		hd.Set("Content-Range", resp.Header.Get("Content-Range"))
		if resp.ContentLength >= 0 {
			hd.Set("Content-Length", sizeString(resp.ContentLength))
		}
		w.WriteHeader(http.StatusPartialContent)
		_, _ = io.Copy(w, resp.Body)
		return true, nil
	case http.StatusOK:
		// The remote ignored the range: cut it out of the whole blob.
		total := resp.ContentLength
		if total < 0 || rg.first >= total {
			return false, nil
		}
		last := rg.last
		if last < 0 || last >= total {
			last = total - 1
		}
		if _, err := io.CopyN(io.Discard, resp.Body, rg.first); err != nil {
			return false, fmt.Errorf("skip to byte %d of blob %s: %w: %w", rg.first, d, err, core.ErrUpstream)
		}
		hd.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", rg.first, last, total))
		hd.Set("Content-Length", sizeString(last-rg.first+1))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = io.CopyN(w, resp.Body, last-rg.first+1)
		return true, nil
	default:
		return false, h.remoteMiss(repo, remoteName, "blob "+string(d), resp)
	}
}

// fillInBackground downloads the whole blob into repo's cache unless a
// download of it is already running on this node (a range request's own,
// or a client's whole-blob request).
func (h *handler) fillInBackground(ctx context.Context, repo *core.Repository, image string, d core.Digest, remoteName, path string) {
	key := fillKey(repo, d)
	if !h.fills.startBackground(key) {
		return
	}
	go func() {
		defer h.fills.doneBackground(key)
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), proxyBlobTimeout)
		defer cancel()
		if err := h.fillBlob(fctx, repo, image, d, remoteName, path, io.Discard); err != nil {
			h.log.WarnContext(fctx, "docker: background blob download failed", "repository", repo.Name, "digest", d, "err", err)
		}
	}()
}

// fillBlob downloads blob d from the remote into repo's cache, copying the
// bytes to w as they arrive (best effort: a failing w does not stop the
// download).
func (h *handler) fillBlob(ctx context.Context, repo *core.Repository, image string, d core.Digest, remoteName, path string, w io.Writer) error {
	bs, err := h.deps.Blobs.ForRepository(ctx, repo)
	if err != nil {
		return err
	}
	resp, err := h.fetch(ctx, repo, http.MethodGet, path, "", remoteName)
	if err != nil {
		return err
	}
	defer closeBody(resp)
	if resp.StatusCode != http.StatusOK {
		return h.remoteMiss(repo, remoteName, "blob "+string(d), resp)
	}
	_, err = h.storeRemoteBlob(ctx, repo, image, d, bs, resp, w)
	return err
}

// ollamaClient reports a request from the Ollama client. Before it fetches
// a blob in ranges, Ollama asks for the blob once and requires a Location
// in the answer (registry.ollama.ai redirects to its storage); a registry
// that serves the bytes itself names the same URL.
func ollamaClient(r *http.Request) bool {
	return strings.HasPrefix(r.UserAgent(), "ollama/")
}
