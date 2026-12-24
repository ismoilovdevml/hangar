package auth_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/auth"
	"github.com/ismoilovdevml/hangar/internal/auth/authtest"
	"github.com/ismoilovdevml/hangar/internal/core"
)

// TestSecurityRoles: the built-in Security Auditor reads everything a
// security review needs and changes nothing; the Security Officer adds
// triage but cannot publish, manage repositories, people or settings.
func TestSecurityRoles(t *testing.T) {
	e := authtest.New(t, auth.Config{})
	admin := e.Admin(t)
	mustCreateUser(t, e, admin, "auditor", "Security Auditor")
	mustCreateUser(t, e, admin, "officer", "Security Officer")
	ctx := context.Background()

	want := map[string][]string{
		"Security Auditor": {"repo:*:read", "system:audit:read", "system:cluster:read", "system:security:read",
			"system:settings:read", "system:tokens:read", "system:users:read"},
		"Security Officer": {"repo:*:read", "system:audit:read", "system:cluster:read", "system:security:admin",
			"system:settings:read", "system:tokens:read", "system:users:read"},
	}
	for name, privs := range want {
		r, err := e.Svc.GetRole(admin, name)
		if err != nil {
			t.Fatalf("get %s: %v", name, err)
		}
		got := make([]string, 0, len(r.Privileges))
		for _, p := range r.Privileges {
			got = append(got, p.String())
		}
		slices.Sort(got)
		if !r.Builtin || !slices.Equal(got, privs) {
			t.Errorf("%s = builtin %v, %v; want builtin, %v", name, r.Builtin, got, privs)
		}
		// Built-in: neither changed nor deleted.
		if _, err := e.Svc.UpdateRole(admin, name, auth.RoleInput{Name: name, Privileges: r.Privileges}); !errors.Is(err, auth.ErrBuiltinRole) {
			t.Errorf("update %s: %v", name, err)
		}
		if err := e.Svc.DeleteRole(admin, name); !errors.Is(err, auth.ErrBuiltinRole) {
			t.Errorf("delete %s: %v", name, err)
		}
	}

	az := e.Svc.Authorizer()
	repo := core.RepoResource("npm-hosted")
	sys := core.SystemResource
	cases := []struct {
		user   string
		action core.Action
		res    core.Resource
		ok     bool
	}{
		// Both read packages, findings, the audit log, people, settings and status.
		{"auditor", core.ActionRead, repo, true},
		{"auditor", core.ActionRead, sys(core.SystemSecurity), true},
		{"auditor", core.ActionRead, sys(core.SystemAudit), true},
		{"auditor", core.ActionRead, sys(core.SystemUsers), true},
		{"auditor", core.ActionRead, sys(core.SystemTokens), true},
		{"auditor", core.ActionRead, sys(core.SystemSettings), true},
		{"auditor", core.ActionRead, sys(core.SystemCluster), true},
		// The auditor changes nothing.
		{"auditor", core.ActionWrite, repo, false},
		{"auditor", core.ActionDelete, repo, false},
		{"auditor", core.ActionWrite, sys(core.SystemSecurity), false},
		{"auditor", core.ActionAdmin, sys(core.SystemSecurity), false},
		{"auditor", core.ActionWrite, sys(core.SystemUsers), false},
		{"auditor", core.ActionWrite, sys(core.SystemTokens), false},
		{"auditor", core.ActionAdmin, sys(core.SystemSettings), false},
		{"auditor", core.ActionAdmin, sys(core.SystemRepos), false},
		{"auditor", core.ActionAdmin, sys(core.SystemCluster), false},
		{"auditor", core.ActionRead, sys(core.SystemTasks), false},
		// The officer triages: waive, assign, scan, the advisory database.
		{"officer", core.ActionRead, repo, true},
		{"officer", core.ActionRead, sys(core.SystemAudit), true},
		{"officer", core.ActionRead, sys(core.SystemUsers), true},
		{"officer", core.ActionRead, sys(core.SystemSecurity), true},
		{"officer", core.ActionWrite, sys(core.SystemSecurity), true},
		{"officer", core.ActionAdmin, sys(core.SystemSecurity), true},
		// It publishes nothing (so approves no promotion), and manages no
		// repository, person, token or setting.
		{"officer", core.ActionWrite, repo, false},
		{"officer", core.ActionDelete, repo, false},
		{"officer", core.ActionAdmin, repo, false},
		{"officer", core.ActionAdmin, sys(core.SystemRepos), false},
		{"officer", core.ActionWrite, sys(core.SystemUsers), false},
		{"officer", core.ActionDelete, sys(core.SystemUsers), false},
		{"officer", core.ActionWrite, sys(core.SystemTokens), false},
		{"officer", core.ActionWrite, sys(core.SystemSettings), false},
		{"officer", core.ActionAdmin, sys(core.SystemCluster), false},
		{"officer", core.ActionWrite, sys(core.SystemTasks), false},
	}
	principals := map[string]*core.Principal{"auditor": principalOf(t, e, "auditor"), "officer": principalOf(t, e, "officer")}
	for _, c := range cases {
		err := az.Authorize(ctx, principals[c.user], c.action, c.res)
		if c.ok && err != nil {
			t.Errorf("%s %s %s: %v, want allowed", c.user, c.action, c.res, err)
		}
		if !c.ok && !errors.Is(err, core.ErrForbidden) {
			t.Errorf("%s %s %s: %v, want forbidden", c.user, c.action, c.res, err)
		}
	}

	// Through the services: both list people and roles, neither creates a user or a role.
	for _, name := range []string{"auditor", "officer"} {
		as := core.WithPrincipal(ctx, principals[name])
		if _, err := e.Svc.ListRoles(as); err != nil {
			t.Errorf("%s lists roles: %v", name, err)
		}
		if _, err := e.Svc.CreateUser(as, auth.UserInput{Username: name + "-made", Kind: auth.KindUser, Password: ptr(pw)}); !errors.Is(err, core.ErrForbidden) {
			t.Errorf("%s creates a user: %v, want forbidden", name, err)
		}
		if _, err := e.Svc.CreateRole(as, auth.RoleInput{Name: name + " role", Privileges: privs("repo:*:read")}); !errors.Is(err, core.ErrForbidden) {
			t.Errorf("%s creates a role: %v, want forbidden", name, err)
		}
	}
}

// TestSecurityRolesKeepCustomRole: a server that already had a custom role
// named like a new built-in keeps it unchanged (group mappings name roles).
func TestSecurityRolesKeepCustomRole(t *testing.T) {
	pool := authtest.Pool(t, false)
	ctx := context.Background()
	p := authtest.Provider(t, pool)
	if _, err := p.UpTo(ctx, 589); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO roles (name, description) VALUES ('Security Auditor', 'ours')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO privileges (role_id, privilege) SELECT id, 'repo:docs-*:read' FROM roles WHERE name = 'Security Auditor'`); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up: %v", err)
	}
	var builtin bool
	var privileges []string
	if err := pool.QueryRow(ctx, `SELECT r.builtin, array_agg(p.privilege ORDER BY p.privilege) FROM roles r JOIN privileges p ON p.role_id = r.id
		WHERE r.name = 'Security Auditor' GROUP BY r.builtin`).Scan(&builtin, &privileges); err != nil {
		t.Fatal(err)
	}
	if builtin || !slices.Equal(privileges, []string{"repo:docs-*:read"}) {
		t.Fatalf("custom role = builtin %v, %v; want it untouched", builtin, privileges)
	}
	var officer bool
	if err := pool.QueryRow(ctx, `SELECT builtin FROM roles WHERE name = 'Security Officer'`).Scan(&officer); err != nil || !officer {
		t.Fatalf("Security Officer = %v, %v", officer, err)
	}
	// Down removes the built-in role only.
	if _, err := p.DownTo(ctx, 589); err != nil {
		t.Fatalf("down: %v", err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM roles WHERE name IN ('Security Auditor', 'Security Officer')`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("after down: %d roles, %v; want the custom one", n, err)
	}
}
