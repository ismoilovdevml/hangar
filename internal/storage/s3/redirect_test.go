package s3

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/core"
)

func TestRedirectURL(t *testing.T) {
	f := newFakeS3(testBucket)
	ctx := context.Background()

	// Off by default: every download goes through Hangar.
	off := newFakeStore(t, f, nil)
	d, n, err := off.Put(ctx, bytes.NewReader(bytes.Repeat([]byte("w"), 4096)))
	if err != nil {
		t.Fatal(err)
	}
	if u, err := off.RedirectURL(ctx, d, n, core.RedirectOptions{}); u != "" || err != nil {
		t.Fatalf("redirects off: %q %v", u, err)
	}

	s := newFakeStore(t, f, func(c *Config) {
		c.RedirectDownloads = true
		c.RedirectEndpoint = "https://s3.example.com"
		c.RedirectMinBytes = 1024
	})
	if u, err := s.RedirectURL(ctx, d, 1023, core.RedirectOptions{}); u != "" || err != nil {
		t.Fatalf("below the threshold: %q %v", u, err)
	}
	raw, err := s.RedirectURL(ctx, d, n, core.RedirectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	key, _ := s.BlobKey(d)
	if u.Scheme != "https" || u.Host != "s3.example.com" || u.Path != "/"+testBucket+"/"+key ||
		q.Get("X-Amz-Expires") != "900" || q.Get("X-Amz-Signature") == "" || !strings.HasPrefix(q.Get("X-Amz-Credential"), "test/") {
		t.Fatalf("redirect URL %s", raw)
	}
	if total(f) == 0 {
		t.Fatal("fake S3 saw no requests at all")
	}
	// The bucket answers octet-stream, as an attachment when named.
	if q.Get("response-content-type") != "application/octet-stream" || q.Get("response-content-disposition") != "" {
		t.Fatalf("unnamed redirect params = %v", q)
	}
	named, _ := s.RedirectURL(ctx, d, n, core.RedirectOptions{Filename: "page.html"})
	if nu, _ := url.Parse(named); nu.Query().Get("response-content-disposition") != `attachment; filename=page.html` {
		t.Fatalf("named redirect = %s", named)
	}
	before := total(f)
	if _, err := s.RedirectURL(ctx, d, n, core.RedirectOptions{}); err != nil || total(f) != before {
		t.Fatalf("presigning sent a request (%d -> %d): %v", before, total(f), err)
	}

	// The default threshold is 64 MiB; the endpoint defaults to Endpoint.
	def := newFakeStore(t, f, func(c *Config) { c.RedirectDownloads = true })
	if u, _ := def.RedirectURL(ctx, d, DefaultRedirectMinBytes-1, core.RedirectOptions{}); u != "" {
		t.Fatalf("default threshold: %q", u)
	}
	if u, _ := def.RedirectURL(ctx, d, DefaultRedirectMinBytes, core.RedirectOptions{}); !strings.HasPrefix(u, "http://127.0.0.1:") {
		t.Fatalf("default endpoint: %q", u)
	}

	// The redirect settings need redirect_downloads, and a valid endpoint.
	for name, mutate := range map[string]func(*Config){
		"endpoint without downloads":  func(c *Config) { c.RedirectEndpoint = "https://s3.example.com" },
		"threshold without downloads": func(c *Config) { c.RedirectMinBytes = 1 },
		"negative threshold":          func(c *Config) { c.RedirectDownloads, c.RedirectMinBytes = true, -1 },
		"endpoint with a path":        func(c *Config) { c.RedirectDownloads, c.RedirectEndpoint = true, "https://s3.example.com/x" },
		"an in-cluster endpoint":      func(c *Config) { c.RedirectDownloads, c.Endpoint = true, "http://minio:9000" },
	} {
		cfg := Config{Endpoint: "http://127.0.0.1:9000", Bucket: testBucket, AccessKeyID: "a", SecretAccessKey: "b"}
		mutate(&cfg)
		if _, err := New(ctx, cfg); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// total is how many requests f served.
func total(f *fakeS3) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.ops {
		n += c
	}
	return n
}

// wrapper stands for the stores in front of S3 (metrics, disk cache).
type wrapper struct{ core.BlobStore }

func (w wrapper) Unwrap() core.BlobStore { return w.BlobStore }

func TestRedirectThroughWrappers(t *testing.T) {
	s := newFakeStore(t, newFakeS3(testBucket), func(c *Config) { c.RedirectDownloads, c.RedirectMinBytes = true, 1 })
	d := core.Digest("sha256:" + strings.Repeat("ab", 32))
	u, err := core.RedirectURL(context.Background(), wrapper{wrapper{s}}, d, 10, core.RedirectOptions{})
	if err != nil || !strings.Contains(u, "X-Amz-Signature=") {
		t.Fatalf("through wrappers: %q %v", u, err)
	}
}

// holder stands for the per-node disk cache, holding every blob.
type holder struct{ core.BlobStore }

func (h holder) Unwrap() core.BlobStore { return h.BlobStore }
func (holder) Holds(core.Digest) bool   { return true }

func TestNoRedirectForLocalBlobs(t *testing.T) {
	s := newFakeStore(t, newFakeS3(testBucket), func(c *Config) { c.RedirectDownloads, c.RedirectMinBytes = true, 1 })
	d := core.Digest("sha256:" + strings.Repeat("ab", 32))
	if u, err := core.RedirectURL(context.Background(), holder{s}, d, 10, core.RedirectOptions{}); u != "" || err != nil {
		t.Fatalf("a blob on this node's disk was redirected: %q %v", u, err)
	}
}
