package auth

import (
	"context"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// Project roles: what a member may do in the project's repositories.
const (
	// ProjectViewer reads.
	ProjectViewer = "viewer"
	// ProjectDeveloper reads, publishes and deletes.
	ProjectDeveloper = "developer"
	// ProjectAdmin also creates, changes and deletes the repositories (of
	// names the project's patterns match) and manages the members.
	ProjectAdmin = "admin"
)

// ProjectRoles in increasing order of rights.
var ProjectRoles = []string{ProjectViewer, ProjectDeveloper, ProjectAdmin}

// Audit actions of projects.
const (
	AuditProjectCreate       = "project.create"
	AuditProjectUpdate       = "project.update"
	AuditProjectDelete       = "project.delete"
	AuditProjectMemberSet    = "project.member.set"
	AuditProjectMemberRemove = "project.member.remove"
)

// ErrProjectRole is returned when a project's role is changed as a role.
var ErrProjectRole = fmt.Errorf("the roles of a project change with the project (Security → Projects): %w", core.ErrInvalid)

const (
	maxProjectPatterns = 20
	maxDescription     = 1000
)

var projectNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,39}$`)

// ProjectRoleName is the role a project gives its members of role.
func ProjectRoleName(project, role string) string { return "project-" + project + "-" + role }

// ProjectInput creates or replaces a project.
type ProjectInput struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// Repositories are names or glob patterns (payments-*): the
	// repositories of the project, existing or created later.
	Repositories []string `json:"repositories"`
	// QuotaBytes caps what the project's repositories store together; 0
	// means no cap.
	QuotaBytes int64 `json:"quota_bytes"`
}

// Project is a team's set of repositories, members and quota.
type Project struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Description  string   `json:"description"`
	Repositories []string `json:"repositories"`
	QuotaBytes   int64    `json:"quota_bytes"`
	// Matched are the repositories the patterns match now.
	Matched   []string `json:"matched_repositories"`
	UsedBytes int64    `json:"used_bytes"`
	Members   int      `json:"members"`
	// Role is the caller's role in the project; empty when the caller sees
	// it as a users administrator.
	Role      string    `json:"role,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ProjectMember is a user with a role in a project.
type ProjectMember struct {
	UserID      string `json:"user_id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name,omitempty"`
	Kind        string `json:"kind"`
	Role        string `json:"role"`
}

func (in *ProjectInput) validate() error {
	in.Description = strings.TrimSpace(in.Description)
	if !projectNameRE.MatchString(in.Name) {
		return fmt.Errorf("name: 2 to 40 lower-case letters, digits and dashes: %w", core.ErrInvalid)
	}
	if len(in.Description) > maxDescription {
		return fmt.Errorf("description: at most %d characters: %w", maxDescription, core.ErrInvalid)
	}
	if len(in.Repositories) == 0 || len(in.Repositories) > maxProjectPatterns {
		return fmt.Errorf("repositories: 1 to %d names or patterns: %w", maxProjectPatterns, core.ErrInvalid)
	}
	for i, p := range in.Repositories {
		p = strings.TrimSpace(p)
		if !repoPatternRE.MatchString(p) || p == "*" {
			return fmt.Errorf("repositories: %q: a repository name or a pattern such as payments-* (not * alone): %w", p, core.ErrInvalid)
		}
		if _, err := path.Match(p, ""); err != nil {
			return fmt.Errorf("repositories: %q: bad pattern: %w", p, core.ErrInvalid)
		}
		in.Repositories[i] = p
	}
	in.Repositories = slices.Compact(slices.Sorted(slices.Values(in.Repositories)))
	if in.QuotaBytes < 0 {
		return fmt.Errorf("quota_bytes: 0 (none) or more: %w", core.ErrInvalid)
	}
	return nil
}

// projectPrivileges are what a project role grants on its patterns.
func projectPrivileges(patterns []string, role string) []core.Privilege {
	var actions []core.Action
	switch role {
	case ProjectViewer:
		actions = []core.Action{core.ActionRead}
	case ProjectDeveloper:
		actions = []core.Action{core.ActionRead, core.ActionWrite, core.ActionDelete}
	default:
		actions = []core.Action{core.ActionAdmin}
	}
	var out []core.Privilege
	for _, p := range patterns {
		for _, a := range actions {
			out = append(out, core.RepoPrivilege(p, a))
		}
	}
	return out
}

// MatchesAny reports whether a repository name matches one of patterns.
func MatchesAny(patterns []string, name string) bool {
	for _, p := range patterns {
		if ok, _ := path.Match(p, name); ok {
			return true
		}
	}
	return false
}

// CreateProject creates a project and its roles (system:users:write; the
// caller must cover what the project's admin role grants).
func (s *Service) CreateProject(ctx context.Context, in ProjectInput) (*Project, error) {
	if err := s.require(ctx, AuditProjectCreate, core.ActionWrite, core.SystemResource(core.SystemUsers)); err != nil {
		return nil, err
	}
	if err := in.validate(); err != nil {
		return nil, err
	}
	if err := s.requireCovers(ctx, AuditProjectCreate, "project:"+in.Name, "project "+in.Name, projectPrivileges(in.Repositories, ProjectAdmin)); err != nil {
		return nil, err
	}
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		var id string
		if err := tx.QueryRow(ctx, `INSERT INTO projects (name, description, repositories, quota_bytes) VALUES ($1, $2, $3, $4) RETURNING id::text`,
			in.Name, in.Description, in.Repositories, in.QuotaBytes).Scan(&id); err != nil {
			return dbErr(err, fmt.Sprintf("create project %q", in.Name))
		}
		for _, role := range ProjectRoles {
			var roleID string
			if err := tx.QueryRow(ctx, `INSERT INTO roles (name, description, project_id) VALUES ($1, $2, $3) RETURNING id::text`,
				ProjectRoleName(in.Name, role), fmt.Sprintf("Project %s: %s", in.Name, role), id).Scan(&roleID); err != nil {
				return dbErr(err, fmt.Sprintf("create role %q", ProjectRoleName(in.Name, role)))
			}
			if err := setPrivileges(ctx, tx, roleID, projectPrivileges(in.Repositories, role)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.rolesChanged(ctx)
	s.record(ctx, core.AuditEvent{Action: AuditProjectCreate, Target: "project:" + in.Name,
		Details: map[string]any{"repositories": in.Repositories, "quota_bytes": in.QuotaBytes}})
	return s.project(ctx, in.Name, "")
}

// UpdateProject replaces a project's description, patterns and quota
// (system:users:write, covering both the old and the new admin role).
// The name does not change: its roles are named after it.
func (s *Service) UpdateProject(ctx context.Context, name string, in ProjectInput) (*Project, error) {
	if err := s.require(ctx, AuditProjectUpdate, core.ActionWrite, core.SystemResource(core.SystemUsers)); err != nil {
		return nil, err
	}
	in.Name = name
	if err := in.validate(); err != nil {
		return nil, err
	}
	if err := s.requireCovers(ctx, AuditProjectUpdate, "project:"+name, "project "+name, projectPrivileges(in.Repositories, ProjectAdmin)); err != nil {
		return nil, err
	}
	if err := s.requireCoversRoles(ctx, AuditProjectUpdate, "project:"+name, []string{ProjectRoleName(name, ProjectAdmin)}); err != nil {
		return nil, err
	}
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		var id string
		if err := tx.QueryRow(ctx, `UPDATE projects SET description = $2, repositories = $3, quota_bytes = $4, updated_at = now()
			WHERE name = $1 RETURNING id::text`, name, in.Description, in.Repositories, in.QuotaBytes).Scan(&id); err != nil {
			return dbErr(err, fmt.Sprintf("project %q", name))
		}
		for _, role := range ProjectRoles {
			var roleID string
			if err := tx.QueryRow(ctx, `SELECT id::text FROM roles WHERE project_id = $1 AND name = $2`, id, ProjectRoleName(name, role)).Scan(&roleID); err != nil {
				return dbErr(err, fmt.Sprintf("role %q", ProjectRoleName(name, role)))
			}
			if err := setPrivileges(ctx, tx, roleID, projectPrivileges(in.Repositories, role)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.rolesChanged(ctx)
	s.record(ctx, core.AuditEvent{Action: AuditProjectUpdate, Target: "project:" + name,
		Details: map[string]any{"repositories": in.Repositories, "quota_bytes": in.QuotaBytes}})
	return s.project(ctx, name, "")
}

// DeleteProject deletes a project, its roles and their bindings
// (system:users:delete). Its repositories stay.
func (s *Service) DeleteProject(ctx context.Context, name string) error {
	if err := s.require(ctx, AuditProjectDelete, core.ActionDelete, core.SystemResource(core.SystemUsers)); err != nil {
		return err
	}
	if err := s.requireCoversRoles(ctx, AuditProjectDelete, "project:"+name, []string{ProjectRoleName(name, ProjectAdmin)}); err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM projects WHERE name = $1`, name)
	if err != nil {
		return dbErr(err, "delete project")
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("project %q: %w", name, core.ErrNotFound)
	}
	s.rolesChanged(ctx)
	s.record(ctx, core.AuditEvent{Action: AuditProjectDelete, Target: "project:" + name})
	return nil
}

func setPrivileges(ctx context.Context, tx pgx.Tx, roleID string, ps []core.Privilege) error {
	if _, err := tx.Exec(ctx, `DELETE FROM privileges WHERE role_id = $1`, roleID); err != nil {
		return dbErr(err, "replace privileges")
	}
	privs := slices.Compact(slices.Sorted(slices.Values(privilegeStrings(ps))))
	_, err := tx.Exec(ctx, `INSERT INTO privileges (role_id, privilege) SELECT $1, unnest($2::text[])`, roleID, privs)
	return dbErr(err, "replace privileges")
}

// callerProjectRole is the caller's highest role in a project ("" for
// none). Scoped tokens hold none: a token acts within its scopes only.
func callerProjectRole(p *core.Principal, project string) string {
	if p == nil || p.Scopes != nil {
		return ""
	}
	role := ""
	for _, r := range ProjectRoles {
		if slices.Contains(p.Roles, ProjectRoleName(project, r)) {
			role = r
		}
	}
	return role
}

// usersAdmin reports whether the caller may act on every project.
func (s *Service) usersAdmin(ctx context.Context, action core.Action) bool {
	return s.authz.Authorize(ctx, core.PrincipalFrom(ctx), action, core.SystemResource(core.SystemUsers)) == nil
}

// ListProjects lists every project to a users reader, else the projects
// the caller is a member of.
func (s *Service) ListProjects(ctx context.Context) ([]*Project, error) {
	p := core.PrincipalFrom(ctx)
	if p.IsAnonymous() {
		return nil, fmt.Errorf("projects: %w", core.ErrUnauthenticated)
	}
	all := s.usersAdmin(ctx, core.ActionRead)
	rows, err := s.pool.Query(ctx, `SELECT name FROM projects ORDER BY name`)
	if err != nil {
		return nil, dbErr(err, "list projects")
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, dbErr(err, "list projects")
	}
	sizes, err := s.repositorySizes(ctx)
	if err != nil {
		return nil, err
	}
	out := []*Project{}
	for _, n := range names {
		role := callerProjectRole(p, n)
		if role == "" && !all {
			continue
		}
		pr, err := s.loadProject(ctx, n, role, sizes)
		if err != nil {
			return nil, err
		}
		out = append(out, pr)
	}
	return out, nil
}

// GetProject returns a project to its members and users readers.
func (s *Service) GetProject(ctx context.Context, name string) (*Project, error) {
	role := callerProjectRole(core.PrincipalFrom(ctx), name)
	if role == "" && !s.usersAdmin(ctx, core.ActionRead) {
		return nil, fmt.Errorf("project %q: %w", name, core.ErrNotFound)
	}
	return s.project(ctx, name, role)
}

func (s *Service) project(ctx context.Context, name, role string) (*Project, error) {
	sizes, err := s.repositorySizes(ctx)
	if err != nil {
		return nil, err
	}
	return s.loadProject(ctx, name, role, sizes)
}

type repoSize struct {
	name  string
	bytes int64
}

// repositorySizes are the stored sizes of every hosted and proxy
// repository, for project usage.
func (s *Service) repositorySizes(ctx context.Context) ([]repoSize, error) {
	rows, err := s.pool.Query(ctx, `SELECT r.name, COALESCE(st.size_bytes, 0) FROM repositories r
		LEFT JOIN repository_stats st ON st.repo_id = r.id ORDER BY r.name`)
	if err != nil {
		return nil, dbErr(err, "repository sizes")
	}
	defer rows.Close()
	var out []repoSize
	for rows.Next() {
		var r repoSize
		if err := rows.Scan(&r.name, &r.bytes); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) loadProject(ctx context.Context, name, role string, sizes []repoSize) (*Project, error) {
	pr := &Project{Name: name, Role: role, Matched: []string{}}
	err := s.pool.QueryRow(ctx, `SELECT p.id::text, p.description, p.repositories, p.quota_bytes, p.created_at, p.updated_at,
		(SELECT count(DISTINCT b.user_id) FROM role_bindings b JOIN roles r ON r.id = b.role_id WHERE r.project_id = p.id AND b.subject_kind = 'user')
		FROM projects p WHERE p.name = $1`, name).
		Scan(&pr.ID, &pr.Description, &pr.Repositories, &pr.QuotaBytes, &pr.CreatedAt, &pr.UpdatedAt, &pr.Members)
	if err != nil {
		return nil, dbErr(err, fmt.Sprintf("project %q", name))
	}
	for _, r := range sizes {
		if MatchesAny(pr.Repositories, r.name) {
			pr.Matched = append(pr.Matched, r.name)
			pr.UsedBytes += r.bytes
		}
	}
	return pr, nil
}

// requireProjectAdmin: a users writer, or an admin of the project.
func (s *Service) requireProjectAdmin(ctx context.Context, auditAction, name string) error {
	if callerProjectRole(core.PrincipalFrom(ctx), name) == ProjectAdmin {
		return nil
	}
	return s.require(ctx, auditAction, core.ActionWrite, core.SystemResource(core.SystemUsers))
}

// ProjectMembers lists a project's members with their role, to its members
// and users readers.
func (s *Service) ProjectMembers(ctx context.Context, name string) ([]ProjectMember, error) {
	if _, err := s.GetProject(ctx, name); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT u.id::text, u.username, u.display_name, u.kind, r.name
		FROM role_bindings b JOIN roles r ON r.id = b.role_id JOIN projects p ON p.id = r.project_id JOIN users u ON u.id = b.user_id
		WHERE p.name = $1 AND b.subject_kind = 'user' ORDER BY u.username`, name)
	if err != nil {
		return nil, dbErr(err, "project members")
	}
	defer rows.Close()
	byUser := map[string]*ProjectMember{}
	var order []string
	for rows.Next() {
		var m ProjectMember
		var role string
		if err := rows.Scan(&m.UserID, &m.Username, &m.DisplayName, &m.Kind, &role); err != nil {
			return nil, err
		}
		role = strings.TrimPrefix(role, "project-"+name+"-")
		if prev, ok := byUser[m.UserID]; ok {
			if slices.Index(ProjectRoles, role) > slices.Index(ProjectRoles, prev.Role) {
				prev.Role = role
			}
			continue
		}
		m.Role = role
		byUser[m.UserID] = &m
		order = append(order, m.UserID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]ProjectMember, 0, len(order))
	for _, id := range order {
		out = append(out, *byUser[id])
	}
	return out, nil
}

// SetProjectMember gives a user (by username) one role in a project, in
// place of any other it had there (a project admin or users writer).
func (s *Service) SetProjectMember(ctx context.Context, name, username, role string) (*ProjectMember, error) {
	if !slices.Contains(ProjectRoles, role) {
		return nil, fmt.Errorf("role: viewer, developer or admin: %w", core.ErrInvalid)
	}
	if err := s.requireProjectAdmin(ctx, AuditProjectMemberSet, name); err != nil {
		return nil, err
	}
	// A users writer who is not in the project hands out its roles only as
	// far as binding them directly would allow: no wider than the caller.
	// The roles the member holds there now are replaced, so they count as
	// well, as for RemoveProjectMember: no demoting a wider member.
	held, err := s.projectRolesOf(ctx, name, username)
	if err != nil {
		return nil, err
	}
	if err := s.requireCoversRoles(ctx, AuditProjectMemberSet, "project:"+name, append(held, ProjectRoleName(name, role))); err != nil {
		return nil, err
	}
	var m ProjectMember
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		var projectID string
		if err := tx.QueryRow(ctx, `SELECT id::text FROM projects WHERE name = $1 FOR UPDATE`, name).Scan(&projectID); err != nil {
			return dbErr(err, fmt.Sprintf("project %q", name))
		}
		u, err := s.userByName(ctx, tx, username)
		if err != nil {
			return err
		}
		m = ProjectMember{UserID: u.ID, Username: u.Username, DisplayName: u.DisplayName, Kind: u.Kind, Role: role}
		if _, err := tx.Exec(ctx, `DELETE FROM role_bindings b USING roles r WHERE r.id = b.role_id AND r.project_id = $1
			AND b.user_id = $2 AND b.subject_kind = 'user' AND r.name <> $3`, projectID, u.ID, ProjectRoleName(name, role)); err != nil {
			return dbErr(err, "set project member")
		}
		_, err = tx.Exec(ctx, `INSERT INTO role_bindings (role_id, subject_kind, user_id)
			SELECT r.id, 'user', $2 FROM roles r WHERE r.project_id = $1 AND r.name = $3
			ON CONFLICT (role_id, user_id) WHERE subject_kind = 'user' DO UPDATE SET mapped_from = NULL`,
			projectID, u.ID, ProjectRoleName(name, role))
		return dbErr(err, "set project member")
	})
	if err != nil {
		return nil, err
	}
	s.rolesChanged(ctx)
	s.record(ctx, core.AuditEvent{Action: AuditProjectMemberSet, Target: "project:" + name, Details: map[string]any{"user": username, "role": role}})
	return &m, nil
}

// RemoveProjectMember takes a user's roles in a project away (a project
// admin or users writer).
func (s *Service) RemoveProjectMember(ctx context.Context, name, username string) error {
	if err := s.requireProjectAdmin(ctx, AuditProjectMemberRemove, name); err != nil {
		return err
	}
	held, err := s.projectRolesOf(ctx, name, username)
	if err != nil {
		return err
	}
	if err := s.requireCoversRoles(ctx, AuditProjectMemberRemove, "project:"+name, held); err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM role_bindings b USING roles r, projects p, users u
		WHERE r.id = b.role_id AND p.id = r.project_id AND u.id = b.user_id AND b.subject_kind = 'user' AND p.name = $1 AND u.username = $2`, name, username)
	if err != nil {
		return dbErr(err, "remove project member")
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s is not a member of project %s: %w", username, name, core.ErrNotFound)
	}
	s.rolesChanged(ctx)
	s.record(ctx, core.AuditEvent{Action: AuditProjectMemberRemove, Target: "project:" + name, Details: map[string]any{"user": username}})
	return nil
}

// projectRolesOf returns the roles user username is bound to directly in
// project name.
func (s *Service) projectRolesOf(ctx context.Context, name, username string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT r.name FROM role_bindings b JOIN roles r ON r.id = b.role_id JOIN projects p ON p.id = r.project_id
		JOIN users u ON u.id = b.user_id WHERE b.subject_kind = 'user' AND p.name = $1 AND u.username = $2`, name, username)
	if err != nil {
		return nil, dbErr(err, "project member")
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, dbErr(err, "project member")
	}
	return held, nil
}
