package auth_test

import (
	"context"
	"errors"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/auth"
	"github.com/ismoilovdevml/hangar/internal/auth/authtest"
	"github.com/ismoilovdevml/hangar/internal/core"
)

// A project gives its members access to its repositories by role; its admin
// manages the members and the repositories of its patterns, nothing else.
func TestProjects(t *testing.T) {
	e := authtest.New(t, auth.Config{})
	admin := e.Admin(t)
	for _, n := range []string{"lead", "dev", "viewer", "outsider"} {
		mustCreateUser(t, e, admin, n)
	}
	authz := e.Svc.Authorizer()
	can := func(ctx context.Context, a core.Action, res core.Resource) bool {
		return authz.Authorize(ctx, core.PrincipalFrom(ctx), a, res) == nil
	}

	if _, err := e.Svc.CreateProject(admin, auth.ProjectInput{Name: "payments", Repositories: []string{"*"}}); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("project of every repository: %v", err)
	}
	p, err := e.Svc.CreateProject(admin, auth.ProjectInput{Name: "payments", Description: "Payments team",
		Repositories: []string{"payments-*", "ledger"}, QuotaBytes: 10 << 30})
	if err != nil {
		t.Fatal(err)
	}
	if p.Members != 0 || p.QuotaBytes != 10<<30 || len(p.Repositories) != 2 {
		t.Fatalf("project = %+v", p)
	}
	if _, err := e.Svc.CreateProject(admin, auth.ProjectInput{Name: "payments", Repositories: []string{"x"}}); !errors.Is(err, core.ErrAlreadyExists) {
		t.Fatalf("duplicate: %v", err)
	}
	// Its roles are not changed as roles.
	if _, err := e.Svc.UpdateRole(admin, "project-payments-viewer", auth.RoleInput{Name: "project-payments-viewer"}); !errors.Is(err, auth.ErrProjectRole) {
		t.Fatalf("update a project role: %v", err)
	}
	if err := e.Svc.DeleteRole(admin, "project-payments-admin"); !errors.Is(err, auth.ErrProjectRole) {
		t.Fatalf("delete a project role: %v", err)
	}

	if _, err := e.Svc.SetProjectMember(admin, "payments", "lead", auth.ProjectAdmin); err != nil {
		t.Fatal(err)
	}
	lead := e.As(t, "lead", pw)
	// The project admin manages members...
	if _, err := e.Svc.SetProjectMember(lead, "payments", "dev", auth.ProjectDeveloper); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Svc.SetProjectMember(lead, "payments", "viewer", auth.ProjectDeveloper); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Svc.SetProjectMember(lead, "payments", "viewer", auth.ProjectViewer); err != nil { // replaces developer
		t.Fatal(err)
	}
	// ...and the project's repositories, but not other projects or the project itself.
	if !can(lead, core.ActionAdmin, core.RepoResource("payments-api")) || can(lead, core.ActionRead, core.RepoResource("hr-docs")) {
		t.Error("lead's repository rights")
	}
	if _, err := e.Svc.UpdateProject(lead, "payments", auth.ProjectInput{Repositories: []string{"*"}}); !errors.Is(err, core.ErrForbidden) {
		t.Errorf("lead widens the project: %v", err)
	}
	if _, err := e.Svc.CreateProject(lead, auth.ProjectInput{Name: "hr", Repositories: []string{"hr-*"}}); !errors.Is(err, core.ErrForbidden) {
		t.Errorf("lead creates a project: %v", err)
	}

	dev, viewer, outsider := e.As(t, "dev", pw), e.As(t, "viewer", pw), e.As(t, "outsider", pw)
	if !can(dev, core.ActionWrite, core.RepoResource("payments-api")) || !can(dev, core.ActionDelete, core.RepoResource("ledger")) ||
		can(dev, core.ActionAdmin, core.RepoResource("payments-api")) {
		t.Error("developer's rights")
	}
	if !can(viewer, core.ActionRead, core.RepoResource("ledger")) || can(viewer, core.ActionWrite, core.RepoResource("ledger")) {
		t.Error("viewer's rights")
	}
	if can(outsider, core.ActionRead, core.RepoResource("payments-api")) {
		t.Error("outsider reads the project")
	}
	if _, err := e.Svc.SetProjectMember(dev, "payments", "outsider", auth.ProjectViewer); !errors.Is(err, core.ErrForbidden) {
		t.Errorf("developer adds a member: %v", err)
	}
	// A users writer outside the project cannot make itself or anyone a
	// member: that would hand out repository rights it does not hold.
	if _, err := e.Svc.CreateRole(admin, auth.RoleInput{Name: "User writers",
		Privileges: []core.Privilege{core.MustParsePrivilege("system:users:write"), core.MustParsePrivilege("repo:*:read")}}); err != nil {
		t.Fatal(err)
	}
	mustCreateUser(t, e, admin, "hr-admin", "User writers")
	hr := e.As(t, "hr-admin", pw)
	for _, who := range []string{"hr-admin", "outsider"} {
		if _, err := e.Svc.SetProjectMember(hr, "payments", who, auth.ProjectAdmin); !errors.Is(err, core.ErrForbidden) {
			t.Errorf("users writer makes %s a project admin: %v", who, err)
		}
	}
	if err := e.Svc.RemoveProjectMember(hr, "payments", "lead"); !errors.Is(err, core.ErrForbidden) {
		t.Errorf("users writer removes the project admin: %v", err)
	}
	// Reading every repository covers the viewer role, not the admin role
	// it would take away.
	if _, err := e.Svc.SetProjectMember(hr, "payments", "lead", auth.ProjectViewer); !errors.Is(err, core.ErrForbidden) {
		t.Errorf("users writer demotes the project admin: %v", err)
	}
	if _, err := e.Svc.GetProject(outsider, "payments"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("outsider sees the project: %v", err)
	}
	if list, err := e.Svc.ListProjects(outsider); err != nil || len(list) != 0 {
		t.Errorf("outsider's projects = %v, %v", list, err)
	}
	list, err := e.Svc.ListProjects(viewer)
	if err != nil || len(list) != 1 || list[0].Role != auth.ProjectViewer || list[0].Members != 3 {
		t.Fatalf("viewer's projects = %+v, %v", list, err)
	}
	members, err := e.Svc.ProjectMembers(viewer, "payments")
	if err != nil || len(members) != 3 {
		t.Fatalf("members = %+v, %v", members, err)
	}
	roles := map[string]string{}
	for _, m := range members {
		roles[m.Username] = m.Role
	}
	if roles["lead"] != "admin" || roles["dev"] != "developer" || roles["viewer"] != "viewer" {
		t.Errorf("roles = %v", roles)
	}

	// Narrowing the patterns narrows the rights at once.
	if _, err := e.Svc.UpdateProject(admin, "payments", auth.ProjectInput{Repositories: []string{"ledger"}}); err != nil {
		t.Fatal(err)
	}
	dev = e.As(t, "dev", pw)
	if can(dev, core.ActionRead, core.RepoResource("payments-api")) || !can(dev, core.ActionWrite, core.RepoResource("ledger")) {
		t.Error("rights after narrowing")
	}
	if err := e.Svc.RemoveProjectMember(lead, "payments", "dev"); err != nil {
		t.Fatal(err)
	}
	if dev = e.As(t, "dev", pw); can(dev, core.ActionRead, core.RepoResource("ledger")) {
		t.Error("removed member still reads")
	}
	if err := e.Svc.DeleteProject(admin, "payments"); err != nil {
		t.Fatal(err)
	}
	if lead = e.As(t, "lead", pw); can(lead, core.ActionRead, core.RepoResource("ledger")) {
		t.Error("rights outlive the project")
	}
	var set, denied int
	for _, ev := range e.Audit.Events(auth.AuditProjectMemberSet) {
		if ev.Outcome == core.OutcomeSuccess {
			set++
		} else {
			denied++
		}
	}
	if set != 4 || denied != 4 {
		t.Errorf("audit: %d set, %d denied", set, denied)
	}
}
