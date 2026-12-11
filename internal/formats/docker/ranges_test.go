package docker_test

import (
	"bytes"
	"crypto/rand"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/registry"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// rangeHub serves blobs of an in-memory registry with byte ranges when
// ranges is set, and ignores Range otherwise.
type rangeHub struct {
	reg    http.Handler
	ranges bool
}

func (h *rangeHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !h.ranges || r.Header.Get("Range") == "" {
		r.Header.Del("Range")
		h.reg.ServeHTTP(w, r)
		return
	}
	rec := httptest.NewRecorder()
	r2 := r.Clone(r.Context())
	r2.Header.Del("Range")
	h.reg.ServeHTTP(rec, r2)
	if rec.Code != http.StatusOK {
		w.WriteHeader(rec.Code)
		return
	}
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(rec.Body.Bytes()))
}

// A range request for a blob the proxy has not cached gets exactly that
// range (from the remote), and the whole blob is cached in the background.
// Ollama, which asks for a Location before it downloads in ranges, gets the
// blob's own URL.
func TestProxyBlobRangeOnMiss(t *testing.T) {
	for _, ranges := range []bool{true, false} {
		tr := newTestReg(t)
		hub := &rangeHub{reg: registry.New(registry.Logger(log.New(io.Discard, "", 0))), ranges: ranges}
		upSrv := httptest.NewServer(hub)
		t.Cleanup(upSrv.Close)
		up := &testReg{t: t, srv: upSrv}
		img := newImage("model")
		weights := make([]byte, 300<<10)
		_, _ = rand.Read(weights)
		d := up.pushBlob("library/model", weights)
		up.pushImage("library/model", "latest", img)

		tr.env.AddRepo(t, &core.Repository{Name: "ollama", Format: "docker", Type: core.RepoProxy,
			Config: core.RepoConfig{AnonymousRead: true, Proxy: &core.ProxyConfig{RemoteURL: "https://registry.ollama.ai", MetadataTTL: core.Duration(time.Hour)}}})
		tr.env.Upstreams.Set("ollama", hub)
		path := "/v2/ollama/library/model/blobs/" + string(d)
		ua := header("User-Agent", "ollama/0.40.21 (amd64 linux) Go/go1.27.5")

		resp, body := tr.do(http.MethodGet, path, nil, ua, header("Range", "bytes=100000-199999"))
		tr.expect(resp, body, http.StatusPartialContent)
		if !bytes.Equal(body, weights[100000:200000]) {
			t.Fatalf("ranges=%v: range of an uncached blob: %d bytes, want the 100000 asked for", ranges, len(body))
		}
		if got := resp.Header.Get("Content-Range"); got != "bytes 100000-199999/307200" {
			t.Fatalf("ranges=%v: Content-Range %q", ranges, got)
		}
		if got := resp.Header.Get("Location"); got != path {
			t.Fatalf("ranges=%v: Location for ollama = %q, want %q", ranges, got, path)
		}

		// The background download fills the cache; then ranges come from it.
		repo := mustRepo(t, tr, "ollama")
		deadline := time.Now().Add(10 * time.Second)
		for {
			if _, err := tr.env.Components.GetAsset(t.Context(), repo.ID, "library/model/blobs/"+string(d)); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("ranges=%v: blob not cached after a range request", ranges)
			}
			time.Sleep(20 * time.Millisecond)
		}
		calls := tr.env.Upstreams.Calls("ollama")
		resp, body = tr.do(http.MethodGet, path, nil, ua, header("Range", "bytes=307000-"))
		tr.expect(resp, body, http.StatusPartialContent)
		if !bytes.Equal(body, weights[307000:]) {
			t.Fatalf("ranges=%v: cached range = %d bytes", ranges, len(body))
		}
		if tr.env.Upstreams.Calls("ollama") != calls {
			t.Fatalf("ranges=%v: cached range went to the remote", ranges)
		}

		// Other clients get no Location.
		resp, body = tr.do(http.MethodGet, path, nil)
		tr.expect(resp, body, http.StatusOK)
		if !bytes.Equal(body, weights) || resp.Header.Get("Location") != "" {
			t.Fatalf("ranges=%v: plain GET: %d bytes, Location %q", ranges, len(body), resp.Header.Get("Location"))
		}
	}
}

// gatedHub holds whole-blob downloads halfway until release is closed, and
// counts them.
type gatedHub struct {
	rangeHub
	release chan struct{}
	whole   atomic.Int32
}

func (h *gatedHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || r.Header.Get("Range") != "" || !strings.Contains(r.URL.Path, "/blobs/") {
		h.rangeHub.ServeHTTP(w, r)
		return
	}
	h.whole.Add(1)
	rec := httptest.NewRecorder()
	h.reg.ServeHTTP(rec, r)
	b := rec.Body.Bytes()
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.WriteHeader(rec.Code)
	_, _ = w.Write(b[:len(b)/2])
	w.(http.Flusher).Flush()
	<-h.release
	_, _ = w.Write(b[len(b)/2:])
}

// While a client downloads the whole blob (Ollama's first request does),
// range requests do not start a second download of it.
func TestProxyBlobRangeJoinsRunningDownload(t *testing.T) {
	tr := newTestReg(t)
	hub := &gatedHub{rangeHub: rangeHub{reg: registry.New(registry.Logger(log.New(io.Discard, "", 0))), ranges: true}, release: make(chan struct{})}
	upSrv := httptest.NewServer(hub)
	t.Cleanup(upSrv.Close)
	up := &testReg{t: t, srv: upSrv}
	weights := make([]byte, 200<<10)
	_, _ = rand.Read(weights)
	d := up.pushBlob("library/model", weights)
	tr.env.AddRepo(t, &core.Repository{Name: "ollama", Format: "docker", Type: core.RepoProxy,
		Config: core.RepoConfig{AnonymousRead: true, Proxy: &core.ProxyConfig{RemoteURL: "https://registry.ollama.ai", MetadataTTL: core.Duration(time.Hour)}}})
	tr.env.Upstreams.Set("ollama", hub)
	path := "/v2/ollama/library/model/blobs/" + string(d)

	done := make(chan []byte)
	go func() {
		resp, body := tr.do(http.MethodGet, path, nil)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("whole blob = %d", resp.StatusCode)
		}
		done <- body
	}()
	for hub.whole.Load() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	resp, body := tr.do(http.MethodGet, path, nil, header("Range", "bytes=0-99"))
	tr.expect(resp, body, http.StatusPartialContent)
	if !bytes.Equal(body, weights[:100]) {
		t.Fatalf("range = %d bytes", len(body))
	}
	close(hub.release)
	if whole := <-done; !bytes.Equal(whole, weights) {
		t.Fatalf("whole blob = %d bytes", len(whole))
	}
	time.Sleep(100 * time.Millisecond) // a background download would have started by now
	if n := hub.whole.Load(); n != 1 {
		t.Fatalf("whole-blob downloads from the remote = %d, want 1", n)
	}
}
