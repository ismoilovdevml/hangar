package promote_test

import (
	"context"
	"errors"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/service/promote"
)

// Into a repository with promotion_approval a promotion is a request: once
// every check passed nothing is copied until someone other than the
// requester approves; approving carries it out, rejecting closes it.
func TestFourEyesPromotion(t *testing.T) {
	f := newFixture(t)
	events := coretest.NewEventBus()
	svc := promote.New(promote.Options{Repos: f.repos, Components: f.comps, Blobs: f.stores, AuthZ: f.authz, Audit: f.audit,
		Deps: core.Deps{Repos: f.repos, Components: f.comps, Blobs: f.stores}, Findings: f.findings, Pool: f.pool, Events: events})
	dev := f.repo(t, "raw-dev", "raw", core.RepoHosted, "default")
	prod := f.repo(t, "raw-prod", "raw", core.RepoHosted, "default")
	prod.Config.Hosted.PromotionApproval = true
	if _, err := f.repos.Update(context.Background(), prod); err != nil {
		t.Fatal(err)
	}
	f.authz.Grant("lead", "repo:*:read", "repo:*:write")
	lead := coretest.AsUser(context.Background(), "lead")
	c := f.publish(t, dev, "app", "1.0.0")

	res, err := svc.Promote(f.dev, promote.Request{ComponentID: c.ID, Repository: "raw-prod", Note: "release 1.0"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Pending || res.Request == nil || res.Request.Status != promote.StatusPending || res.Request.RequestedBy != "dev" ||
		res.Request.Note != "release 1.0" || res.Request.To != "raw-prod" || res.Request.From != "raw-dev" {
		t.Fatalf("request = %+v %+v", res, res.Request)
	}
	if _, err := f.comps.GetComponent(context.Background(), prod.ID, "", "app", "1.0.0"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("copied before approval: %v", err)
	}
	if ev := events.Published(core.EventPromotionRequested); len(ev) != 1 {
		t.Fatalf("events = %+v", ev)
	}
	// Asking again returns the open request.
	again, err := svc.Promote(f.dev, promote.Request{ComponentID: c.ID, Repository: "raw-prod"})
	if err != nil || again.Request.ID != res.Request.ID {
		t.Fatalf("second request: %+v %v", again, err)
	}

	// Four eyes: not the requester; and a reader may not decide.
	if _, err := svc.Approve(f.dev, res.Request.ID, ""); !errors.Is(err, promote.ErrSameApprover) {
		t.Fatalf("self approval: %v", err)
	}
	if _, err := svc.Approve(coretest.AsUser(context.Background(), "reader"), res.Request.ID, ""); !errors.Is(err, core.ErrForbidden) {
		t.Fatalf("reader approval: %v", err)
	}
	pending, err := svc.Requests(lead, promote.RequestQuery{})
	if err != nil || len(pending) != 1 || pending[0].ID != res.Request.ID {
		t.Fatalf("pending list: %+v %v", pending, err)
	}

	done, err := svc.Approve(lead, res.Request.ID, "looks good")
	if err != nil {
		t.Fatal(err)
	}
	if done.Pending || done.Component == nil || done.Request.Status != promote.StatusApproved || done.Request.DecidedBy != "lead" {
		t.Fatalf("approved = %+v %+v", done, done.Request)
	}
	if _, err := f.comps.GetComponent(context.Background(), prod.ID, "", "app", "1.0.0"); err != nil {
		t.Fatalf("not in prod after approval: %v", err)
	}
	if _, err := svc.Approve(lead, res.Request.ID, ""); !errors.Is(err, core.ErrAlreadyExists) {
		t.Fatalf("second approval: %v", err)
	}

	// Rejecting closes a request without copying.
	c2 := f.publish(t, dev, "app", "2.0.0")
	r2, err := svc.Promote(f.dev, promote.Request{ComponentID: c2.ID, Repository: "raw-prod"})
	if err != nil {
		t.Fatal(err)
	}
	rej, err := svc.Reject(lead, r2.Request.ID, "not yet")
	if err != nil || rej.Status != promote.StatusRejected || rej.Decision != "not yet" {
		t.Fatalf("reject: %+v %v", rej, err)
	}
	if _, err := f.comps.GetComponent(context.Background(), prod.ID, "", "app", "2.0.0"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("rejected version copied: %v", err)
	}
	if all, _ := svc.Requests(lead, promote.RequestQuery{Status: "all"}); len(all) != 2 {
		t.Fatalf("all requests: %d", len(all))
	}
}

// A request whose version picked up a critical finding before approval
// fails at approval, with the reason kept.
func TestApprovalRechecks(t *testing.T) {
	f := newFixture(t)
	svc := promote.New(promote.Options{Repos: f.repos, Components: f.comps, Blobs: f.stores, AuthZ: f.authz, Audit: f.audit,
		Deps: core.Deps{Repos: f.repos, Components: f.comps, Blobs: f.stores}, Findings: f.findings, Pool: f.pool})
	dev := f.repo(t, "raw-dev", "raw", core.RepoHosted, "default")
	prod := f.repo(t, "raw-prod", "raw", core.RepoHosted, "default")
	prod.Config.Hosted.PromotionApproval = true
	if _, err := f.repos.Update(context.Background(), prod); err != nil {
		t.Fatal(err)
	}
	f.authz.Grant("lead", "repo:*:read", "repo:*:write")
	c := f.publish(t, dev, "app", "1.0.0")
	res, err := svc.Promote(f.dev, promote.Request{ComponentID: c.ID, Repository: "raw-prod", MaxSeverity: "high"})
	if err != nil || !res.Pending {
		t.Fatalf("request: %+v %v", res, err)
	}
	f.findings["critical"] = 1
	if _, err := svc.Approve(coretest.AsUser(context.Background(), "lead"), res.Request.ID, ""); err == nil {
		t.Fatal("approved a version with a critical finding")
	}
	failed, _ := svc.Requests(coretest.AsUser(context.Background(), "lead"), promote.RequestQuery{Status: promote.StatusFailed})
	if len(failed) != 1 || failed[0].Error == "" {
		t.Fatalf("failed requests: %+v", failed)
	}
}
