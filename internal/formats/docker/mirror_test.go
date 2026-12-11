package docker_test

import (
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/go-containerregistry/pkg/registry"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats/docker"
)

// A proxy whose remote is rate limited or down is answered by its mirrors.
func TestProxyMirrors(t *testing.T) {
	tr := newTestReg(t)
	hub := &fakeHub{reg: registry.New(registry.Logger(log.New(io.Discard, "", 0)))}
	mirror := &fakeHub{reg: registry.New(registry.Logger(log.New(io.Discard, "", 0)))}
	for _, h := range []*fakeHub{hub, mirror} {
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)
		(&testReg{t: t, srv: srv}).pushImage("library/redis", "7", newImage("redis"))
	}
	img := newImage("redis")
	limited := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	tr.env.AddRepo(t, &core.Repository{Name: "hub", Format: "docker", Type: core.RepoProxy,
		Config: core.RepoConfig{Proxy: &core.ProxyConfig{RemoteURL: "https://registry-1.docker.io"},
			Format: map[string]any{"mirrors": []any{"https://mirror.gcr.io"}}}})
	tr.env.Upstreams.Set("hub", limited)
	tr.env.Upstreams.Set("hub~mirror1", mirror)
	tr.env.AuthZ.Grant("bob", "repo:hub:read")
	bob := basic("bob", "secret")

	resp, body := tr.do(http.MethodGet, "/v2/hub/redis/manifests/7", nil, bob)
	tr.expect(resp, body, http.StatusOK)
	if resp.Header.Get("Docker-Content-Digest") != string(img.digest) {
		t.Fatalf("manifest from the mirror: %v", resp.Header)
	}
	resp, body = tr.do(http.MethodGet, "/v2/hub/redis/blobs/"+string(core.SHA256Of(img.layer)), nil, bob)
	tr.expect(resp, body, http.StatusOK)
	if string(body) != string(img.layer) {
		t.Fatalf("blob from the mirror = %q", body)
	}

	// Down instead of limited: same; with no mirror answering, the failure stays.
	tr.env.Upstreams.Set("hub", hub)
	hub.down.Store(true)
	resp, body = tr.do(http.MethodGet, "/v2/hub/redis/manifests/"+string(img.digest), nil, bob)
	tr.expect(resp, body, http.StatusOK)
	mirror.down.Store(true)
	if resp, _ := tr.do(http.MethodGet, "/v2/hub/redis/manifests/missing", nil, bob); resp.StatusCode < 400 {
		t.Fatalf("remote and mirror down: %d", resp.StatusCode)
	}

	// A remote that answers is not replaced: 404 is an answer.
	hub.down.Store(false)
	mirror.down.Store(false)
	calls := tr.env.Upstreams.Calls("hub~mirror1")
	if resp, _ := tr.do(http.MethodGet, "/v2/hub/redis/manifests/nope", nil, bob); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown tag = %d", resp.StatusCode)
	}
	if tr.env.Upstreams.Calls("hub~mirror1") != calls {
		t.Error("the mirror was asked although the remote answered")
	}
}

func TestMirrorsValidate(t *testing.T) {
	f := docker.New()
	for name, tc := range map[string]struct {
		typ     core.RepoType
		mirrors []any
		ok      bool
	}{
		"proxy":       {core.RepoProxy, []any{"https://mirror.gcr.io", "http://hangar-b:8080"}, true},
		"hosted":      {core.RepoHosted, []any{"https://mirror.gcr.io"}, false},
		"credentials": {core.RepoProxy, []any{"https://u:p@mirror.example.com"}, false},
		"no scheme":   {core.RepoProxy, []any{"mirror.gcr.io"}, false},
		"too many":    {core.RepoProxy, []any{"https://a", "https://b", "https://c", "https://d", "https://e", "https://f"}, false},
	} {
		repo := &core.Repository{Name: "r", Format: "docker", Type: tc.typ, Config: core.RepoConfig{Format: map[string]any{"mirrors": tc.mirrors}}}
		if tc.typ == core.RepoProxy {
			repo.Config.Proxy = &core.ProxyConfig{RemoteURL: "https://registry-1.docker.io"}
		}
		if err := f.Validate(repo); (err == nil) != tc.ok {
			t.Errorf("%s: Validate = %v, want ok=%v", name, err, tc.ok)
		}
	}
}
