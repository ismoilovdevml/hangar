package redirect

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// store is a blob store whose redirect URL is url (or err).
type store struct {
	core.BlobStore
	url string
	err error
}

func (s store) RedirectURL(context.Context, core.Digest, int64, core.RedirectOptions) (string, error) {
	return s.url, s.err
}

func TestBlob(t *testing.T) {
	d := core.Digest("sha256:00")
	get := httptest.NewRequest(http.MethodGet, "/repository/hf/acme/m/resolve/main/model.safetensors", nil)

	rec := httptest.NewRecorder()
	if !Blob(rec, get, nil, store{url: "https://s3.example.com/b/k?X-Amz-Signature=1"}, d, 1<<30, "model.bin") {
		t.Fatal("no redirect")
	}
	if rec.Code != http.StatusTemporaryRedirect || rec.Header().Get("Location") != "https://s3.example.com/b/k?X-Amz-Signature=1" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("redirect = %d %v", rec.Code, rec.Header())
	}

	// HEAD, no URL, a failure to sign, a store without redirects: served
	// through Hangar, nothing written.
	head := httptest.NewRequest(http.MethodHead, "/x", nil)
	cond := httptest.NewRequest(http.MethodGet, "/x", nil)
	cond.Header.Set("If-None-Match", `"abc"`)
	for name, tc := range map[string]struct {
		r  *http.Request
		bs core.BlobStore
	}{
		"head":          {head, store{url: "https://s3.example.com/b/k"}},
		"conditional":   {cond, store{url: "https://s3.example.com/b/k"}},
		"below":         {get, store{}},
		"sign failed":   {get, store{err: errors.New("no credentials")}},
		"no redirector": {get, struct{ core.BlobStore }{}},
	} {
		rec := httptest.NewRecorder()
		if Blob(rec, tc.r, nil, tc.bs, d, 1<<30, "") || rec.Code != http.StatusOK || len(rec.Header()) != 0 {
			t.Errorf("%s: redirected or wrote (%d %v)", name, rec.Code, rec.Header())
		}
	}
}
