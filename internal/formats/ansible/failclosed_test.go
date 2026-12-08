package ansible_test

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/formats/ansible"
)

// lookupFails fails component lookups while fail is set, as an
// unreachable database does.
type lookupFails struct {
	*coretest.Components
	fail atomic.Bool
}

func (l *lookupFails) GetComponentByID(ctx context.Context, id string) (*core.Component, error) {
	if l.fail.Load() {
		return nil, errors.New("database unreachable")
	}
	return l.Components.GetComponentByID(ctx, id)
}

// TestDownloadFailsClosed: when the quarantine check cannot look the
// component up, the tarball is not served.
func TestDownloadFailsClosed(t *testing.T) {
	var lf *lookupFails
	f := newFixture(t, func(env *coretest.Env, d *core.Deps) {
		lf = &lookupFails{Components: env.Components}
		d.Components = lf
	})
	f.mustPublish(t, "ansible-hosted", collSpec{ns: "acme", name: "tools", version: "1.2.3"})
	const p = "/repository/ansible-hosted/download/acme-tools-1.2.3.tar.gz"
	if rec := f.get(t, p); rec.Code != http.StatusOK {
		t.Fatalf("download = %d %s", rec.Code, rec.Body)
	}
	lf.fail.Store(true)
	rec := f.get(t, p)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("download while the quarantine lookup fails = %d, want 500", rec.Code)
	}
	if e := v3Error(t, rec); e["detail"] != "internal error" {
		t.Errorf("500 body = %v", e)
	}
}

// TestGroupPublishToOfflineWriteMember: a write through a group does not
// reach a write member that is switched offline.
func TestGroupPublishToOfflineWriteMember(t *testing.T) {
	f := newFixture(t)
	f.env.AddRepo(t, &core.Repository{Name: "ansible-group", Format: ansible.Name, Type: core.RepoGroup,
		Config: core.RepoConfig{Group: &core.GroupConfig{Members: []string{"ansible-hosted"}, WriteMember: "ansible-hosted"}}})
	off := *f.hosted
	off.Online = false
	f.env.Repos.Put(&off)
	rec := f.publish(t, "ansible-group", "acme-offline-1.0.0.tar.gz", collSpec{ns: "acme", name: "offline", version: "1.0.0"}.build(t))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("publish through the group = %d %s, want 503", rec.Code, rec.Body)
	}
	if _, err := f.env.Components.GetComponent(t.Context(), f.hosted.ID, "acme", "offline", "1.0.0"); err == nil {
		t.Fatal("collection stored in the offline write member")
	}
}
