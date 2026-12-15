package rpm

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/formats/internal/repokit"
	"github.com/ismoilovdevml/hangar/internal/formats/rpm/rpmtest"
)

// A deployer who may write but not delete uploads after the old repodata
// files passed their grace period: the rebuild removes them as the server,
// so the upload does not fail with 403.
func TestRegenerateAsWriter(t *testing.T) {
	env := coretest.NewEnv(t)
	hosted := env.AddRepo(t, &core.Repository{Name: "rpm-hosted", Format: Name, Type: core.RepoHosted})
	env.AuthZ.Grant("deployer", "repo:rpm-hosted:read", "repo:rpm-hosted:write")
	env.AuthZ.Grant("system", "repo:*:admin")
	deployer := coretest.AsUser(t.Context(), "deployer")
	h := &handler{Base: repokit.NewBase(Name, env.Deps(), nil), headers: map[string]cachedHeader{}, groups: map[string]*groupData{}}
	publish := func(name string) {
		t.Helper()
		pkg := rpmtest.Package{Name: name, Version: "1"}
		d, n, err := env.Blob.Put(t.Context(), bytes.NewReader(pkg.MustBuild()))
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := env.Components.Publish(deployer, hosted, core.PublishRequest{
			Component: &core.Component{Name: name, Version: "1-1"},
			Assets:    []*core.Asset{{Path: pkg.Filename(), Kind: core.AssetContent, BlobDigest: d, Size: n}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	publish("first")
	if err := h.reindexAsServer(deployer, hosted, ""); err != nil {
		t.Fatal(err)
	}
	// Two hours on: the first repodata files are past their grace period.
	h.Now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	publish("second")
	if err := h.reindexAsServer(deployer, hosted, ""); err != nil {
		t.Fatalf("rebuild after a write-only upload: %v", err)
	}
	// And as the caller, without the server's principal, it would have been refused.
	publish("third")
	h.Now = func() time.Time { return time.Now().Add(4 * time.Hour) }
	if err := h.reindex(deployer, hosted, ""); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Fatalf("the caller's own rebuild = %v, want forbidden (the case reindexAsServer avoids)", err)
	}
}
