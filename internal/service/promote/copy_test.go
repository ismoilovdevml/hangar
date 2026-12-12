package promote_test

import (
	"context"
	"errors"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/service/promote"
)

// Copy empties a proxy's cache into a hosted repository: what the target
// already holds is skipped, gates refuse versions without stopping the run,
// and Limit leaves the rest to the next run.
func TestCopyProxyCache(t *testing.T) {
	f := newFixture(t)
	proxy := f.repo(t, "raw-nexus", "raw", core.RepoProxy, "default")
	hosted := f.repo(t, "raw-prod", "raw", core.RepoHosted, "default")
	f.repo(t, "pypi-prod", "pypi", core.RepoHosted, "default")
	for _, v := range []string{"1.0.0", "1.1.0", "2.0.0"} {
		f.publish(t, proxy, "app", v)
	}
	f.publish(t, proxy, "copyleft", "1.0.0")
	bad := f.publish(t, proxy, "evil", "0.1.0")
	if _, err := f.pool.Exec(context.Background(), `UPDATE components SET quarantined = true WHERE id = $1`, bad.ID); err != nil {
		t.Fatal(err)
	}
	f.publish(t, hosted, "app", "1.0.0")

	res, err := f.svc.Copy(f.dev, promote.CopyRequest{Source: "raw-nexus", Target: "raw-prod", Limit: 1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Copied != 1 || !res.More {
		t.Fatalf("first run = %+v", res)
	}
	var seen int
	res, err = f.svc.Copy(f.dev, promote.CopyRequest{Source: "raw-nexus", Target: "raw-prod"}, func(n int) { seen = n })
	if err != nil {
		t.Fatal(err)
	}
	// app 1.0.0 was there already, one more app was copied by the first run.
	if res.Checked != 5 || seen != 5 || res.Copied != 1 || res.Present != 2 || res.Refused != 2 || res.Failed != 0 || res.More || res.Bytes != 0 {
		t.Fatalf("second run = %+v", res)
	}
	if len(res.Errors) != 1 {
		t.Errorf("errors = %q, want the license refusal", res.Errors)
	}
	for _, v := range []string{"1.0.0", "1.1.0", "2.0.0"} {
		c, err := f.comps.GetComponent(context.Background(), hosted.ID, "", "app", v)
		if err != nil {
			t.Fatalf("app %s not in raw-prod: %v", v, err)
		}
		if v != "1.0.0" && c.Attributes["promoted_from"] != "raw-nexus" {
			t.Errorf("app %s attributes = %v", v, c.Attributes)
		}
	}
	for _, name := range []string{"copyleft", "evil"} {
		if _, err := f.comps.GetComponent(context.Background(), hosted.ID, "", name, map[string]string{"copyleft": "1.0.0", "evil": "0.1.0"}[name]); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("%s copied: %v", name, err)
		}
	}
	res, err = f.svc.Copy(f.dev, promote.CopyRequest{Source: "raw-nexus", Target: "raw-prod"}, nil)
	if err != nil || res.Copied != 0 || res.Present != 3 {
		t.Fatalf("third run = %+v, %v", res, err)
	}

	for name, req := range map[string]promote.CopyRequest{
		"same":         {Source: "raw-prod", Target: "raw-prod"},
		"other format": {Source: "raw-nexus", Target: "pypi-prod"},
		"proxy target": {Source: "raw-prod", Target: "raw-nexus"},
	} {
		if _, err := f.svc.Copy(f.dev, req, nil); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%s: %v, want invalid", name, err)
		}
	}
}
