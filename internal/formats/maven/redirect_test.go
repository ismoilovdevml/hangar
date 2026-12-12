package maven_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/formats"
	"github.com/ismoilovdevml/hangar/internal/formats/maven"
)

// redirecting is a blob store with redirect_downloads: blobs of 1 KiB and
// more are read from a signed bucket URL.
type redirecting struct{ core.BlobStore }

func (redirecting) RedirectURL(_ context.Context, d core.Digest, size int64, o core.RedirectOptions) (string, error) {
	if size < 1024 {
		return "", nil
	}
	return "https://bucket.example.test/" + d.Hex() + "?name=" + o.Filename, nil
}

// A jar of a store with redirect_downloads goes straight from the bucket
// (a Spark executor fleet fetching one assembly); the POM and the
// generated metadata, below the threshold, are served by Hangar.
func TestJarsRedirectToTheBucket(t *testing.T) {
	env := coretest.NewEnv(t)
	env.AddRepo(t, &core.Repository{Name: "releases", Format: maven.Name, Type: core.RepoHosted,
		Config: core.RepoConfig{Hosted: &core.HostedConfig{WritePolicy: core.WriteAllowOnce}, Format: map[string]any{"version_policy": maven.PolicyRelease}}})
	env.Auth.AddUser(user, pass)
	env.AuthZ.Grant(user, "repo:*:read", "repo:*:write")
	deps := env.Deps()
	deps.Blobs = coretest.SingleStore{Store: redirecting{env.Blob}}
	srv := httptest.NewServer(formats.NewHandler(deps, maven.New()))
	t.Cleanup(srv.Close)
	f := &fixture{t: t, env: env, srv: srv}

	jar := strings.Repeat("x", 4096)
	base := "releases/com/acme/etl_2.13/1.0.0/etl_2.13-1.0.0"
	f.want(f.do(http.MethodPut, base+".jar", user+":"+pass, jar), http.StatusCreated, "put jar")
	f.want(f.do(http.MethodPut, base+".pom", user+":"+pass, "<project/>"), http.StatusCreated, "put pom")

	r := f.do(http.MethodGet, base+".jar", user+":"+pass, "")
	if r.code != http.StatusTemporaryRedirect || !strings.HasPrefix(r.hdr.Get("Location"), "https://bucket.example.test/") ||
		!strings.HasSuffix(r.hdr.Get("Location"), "name=etl_2.13-1.0.0.jar") {
		t.Fatalf("jar: %d %v", r.code, r.hdr)
	}
	f.want(f.do(http.MethodGet, base+".pom", user+":"+pass, ""), http.StatusOK, "pom through Hangar")
	f.want(f.do(http.MethodGet, "releases/com/acme/etl_2.13/maven-metadata.xml", user+":"+pass, ""), http.StatusOK, "metadata")
	if h := f.do(http.MethodHead, base+".jar", user+":"+pass, ""); h.code != http.StatusOK {
		t.Fatalf("HEAD of the jar: %d (HEAD is answered by Hangar)", h.code)
	}
	// The redirected GET still counts as a download.
	if env.Components.Downloads() == 0 {
		t.Fatal("redirected download not recorded")
	}
}
