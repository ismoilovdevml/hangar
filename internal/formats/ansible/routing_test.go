package ansible_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/formats/ansible"
	"github.com/ismoilovdevml/hangar/internal/routing"
)

func setRouting(t *testing.T, env *coretest.Env, name string, rules *core.RoutingRules) {
	t.Helper()
	r, err := env.Repos.Get(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	r.Config.Routing = rules
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	env.Repos.Put(r)
}

// newRoutingFixture: ansible-hosted has acme.tools 1.0.0, the proxy's
// remote has acme.tools 99.0.0 (a public copy of an internal name) and
// community.general, ansible-group has both members.
func newRoutingFixture(t *testing.T) (*fixture, *fakeGalaxy) {
	t.Helper()
	f, g, _ := newProxyFixture(t, time.Hour)
	f.env.AddRepo(t, &core.Repository{Name: "ansible-group", Format: ansible.Name, Type: core.RepoGroup,
		Config: core.RepoConfig{Group: &core.GroupConfig{Members: []string{"ansible-hosted", "ansible-proxy"}}}})
	f.mustPublish(t, "ansible-hosted", collSpec{ns: "acme", name: "tools", version: "1.0.0"})
	return f, g
}

func TestRoutingGroupDependencyConfusion(t *testing.T) {
	f, _ := newRoutingFixture(t)
	const list = "/repository/ansible-group/v3/collections/acme/tools/versions/"

	// Without rules the group merges the public 99.0.0: the attack works.
	if got := versionsOf(t, f.getJSON(t, list)); strings.Join(got, ",") != "99.0.0,1.0.0" {
		t.Fatalf("unprotected versions = %v", got)
	}

	// The pattern is the collection's namespace.name, case-insensitive.
	setRouting(t, f.env, "ansible-group", &core.RoutingRules{Members: []core.MemberRouting{
		{Member: "ansible-hosted", Exclusive: []string{"ACME.*"}}}})
	rec := f.get(t, list)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "99.0.0") || !strings.Contains(rec.Body.String(), `"1.0.0"`) {
		t.Fatalf("protected versions = %d %s", rec.Code, rec.Body)
	}
	if h := rec.Header().Get(routing.Header); !strings.Contains(h, `"ACME.*"`) || !strings.Contains(h, `"ansible-proxy"`) {
		t.Errorf("%s = %q", routing.Header, h)
	}
	for _, p := range []string{"download/acme-tools-99.0.0.tar.gz", "v3/collections/acme/tools/versions/99.0.0/"} {
		rec := f.get(t, "/repository/ansible-group/"+p)
		if rec.Code != http.StatusNotFound || rec.Header().Get(routing.Header) == "" {
			t.Errorf("public %s through the group = %d %s", p, rec.Code, rec.Body)
		}
	}
	if rec := f.get(t, "/repository/ansible-group/download/acme-tools-1.0.0.tar.gz"); rec.Code != http.StatusOK {
		t.Errorf("hosted download = %d", rec.Code)
	}
	// Other collections still come from the remote.
	if got := versionsOf(t, f.getJSON(t, "/repository/ansible-group/v3/collections/community/general/versions/")); len(got) != 4 {
		t.Errorf("public collection = %v", got)
	}

	// A rule excluding every member answers 404 naming the rule.
	setRouting(t, f.env, "ansible-group", &core.RoutingRules{Members: []core.MemberRouting{
		{Member: "ansible-hosted", Block: []string{"acme.*"}}, {Member: "ansible-proxy", Block: []string{"acme.*"}}}})
	rec = f.get(t, list)
	if rec.Code != http.StatusNotFound || !strings.Contains(v3Error(t, rec)["detail"], `blocked by routing rule "acme.*" on repository "ansible-group"`) {
		t.Errorf("all excluded = %d %s", rec.Code, rec.Body)
	}
}

func TestRoutingProxyBlockNeverReachesRemote(t *testing.T) {
	f, g := newRoutingFixture(t)
	setRouting(t, f.env, "ansible-proxy", &core.RoutingRules{Block: []string{"acme.*"}})
	for _, p := range []string{
		"v3/collections/acme/tools/versions/", "v3/collections/acme/tools/", "v3/collections/acme/tools/versions/99.0.0/",
		"download/acme-tools-99.0.0.tar.gz",
	} {
		rec := f.get(t, "/repository/ansible-proxy/"+p)
		if rec.Code != http.StatusNotFound || !strings.Contains(v3Error(t, rec)["detail"], `blocked by routing rule "acme.*" on repository "ansible-proxy"`) {
			t.Errorf("GET %s = %d %s", p, rec.Code, rec.Body)
		}
		if rec.Header().Get(routing.Header) == "" {
			t.Errorf("GET %s: no %s header", p, routing.Header)
		}
	}
	// Through the group: the hosted version only, and the remote never hears the name.
	if got := versionsOf(t, f.getJSON(t, "/repository/ansible-group/v3/collections/acme/tools/versions/")); strings.Join(got, ",") != "1.0.0" {
		t.Errorf("group versions = %v", got)
	}
	if g.asked("acme") {
		t.Error("the internal name reached the public remote")
	}
	// Other collections still pass.
	if rec := f.get(t, "/repository/ansible-proxy/download/community-general-2.0.0.tar.gz"); rec.Code != http.StatusOK {
		t.Fatalf("public download = %d %s", rec.Code, rec.Body)
	}
	// Content cached before the rule is not served after it.
	setRouting(t, f.env, "ansible-proxy", &core.RoutingRules{Block: []string{"community.*"}})
	for _, p := range []string{"v3/collections/community/general/versions/", "download/community-general-2.0.0.tar.gz"} {
		if rec := f.get(t, "/repository/ansible-proxy/"+p); rec.Code != http.StatusNotFound {
			t.Errorf("cached blocked %s = %d", p, rec.Code)
		}
	}
	// An allow list keeps everything else away from the remote.
	setRouting(t, f.env, "ansible-proxy", &core.RoutingRules{Allow: []string{"community.general"}})
	rec := f.get(t, "/repository/ansible-proxy/v3/collections/acme/tools/versions/")
	if rec.Code != http.StatusNotFound || !strings.Contains(v3Error(t, rec)["detail"], "matches no allow pattern") {
		t.Errorf("allow miss = %d %s", rec.Code, rec.Body)
	}
	if rec := f.get(t, "/repository/ansible-proxy/v3/collections/community/general/versions/"); rec.Code != http.StatusOK {
		t.Errorf("allowed = %d", rec.Code)
	}
}
