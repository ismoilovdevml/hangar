package auth

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// SCIM 2.0 provisioning (RFC 7643/7644) from an identity provider such as
// Microsoft Entra ID or Okta. Users it creates belong to a sign-in source
// (SCIMConfig.Source: saml, oidc or ldap) with no external identity yet:
// their first sign-in through that source links them by username. Groups it
// maintains are stored in Hangar; their members get the roles the source's
// group mapping (and the database group mappings) grant for them, at once
// and again at every sign-in, together with the groups the sign-in carries.
// Deactivating or deleting a user disables it and ends its sessions.

// Audit actions of SCIM changes (user changes use the user.* actions).
const (
	AuditSCIMGroupCreate = "scim.group.create"
	AuditSCIMGroupUpdate = "scim.group.update"
	AuditSCIMGroupDelete = "scim.group.delete"
)

// SCIMConfig turns SCIM provisioning on and names the sign-in source the
// provisioned users belong to.
type SCIMConfig struct {
	Enabled bool   `yaml:"enabled" json:"enabled"`
	Source  string `yaml:"source" json:"source"`
}

// WithDefaults fills empty settings: users sign in with SAML.
func (c SCIMConfig) WithDefaults() SCIMConfig {
	if c.Source == "" {
		c.Source = SourceSAML
	}
	return c
}

// Problems lists what is wrong with the settings.
func (c SCIMConfig) Problems() []FieldError {
	switch c.Source {
	case SourceSAML, SourceOIDC, SourceLDAP:
		return nil
	}
	return []FieldError{{"source", fmt.Sprintf("%q: want saml, oidc or ldap", c.Source)}}
}

// SetSCIM replaces the SCIM settings in effect.
func (s *Service) SetSCIM(c SCIMConfig) error {
	c = c.WithDefaults()
	if ps := c.Problems(); len(ps) > 0 {
		return fmt.Errorf("auth.scim.%s %s: %w", ps[0].Field, ps[0].Message, core.ErrInvalid)
	}
	s.extMu.Lock()
	defer s.extMu.Unlock()
	cur := s.ext.Load()
	next := *cur
	next.scim = c
	s.ext.Store(&next)
	return nil
}

// SCIM returns the SCIM settings in effect.
func (s *Service) SCIM() SCIMConfig { return s.ext.Load().scim }

// SCIMUser is a user as SCIM shows it.
type SCIMUser struct {
	User
	ExternalID string
	Groups     []SCIMGroupRef
}

// SCIMGroupRef names a group of a user.
type SCIMGroupRef struct {
	ID, DisplayName string
}

// SCIMGroup is a provisioned group.
type SCIMGroup struct {
	ID          string
	DisplayName string
	ExternalID  string
	Members     []SCIMMember
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// SCIMMember is a member of a group.
type SCIMMember struct {
	ID, Username string
}

// SCIMUserInput is what a SCIM create or replace gives.
type SCIMUserInput struct {
	Username    string
	DisplayName string
	Email       string
	ExternalID  string
	Active      bool
}

// requireSCIM checks that SCIM is on and the caller administers users.
func (s *Service) requireSCIM(ctx context.Context, audit string) (SCIMConfig, error) {
	c := s.SCIM()
	if !c.Enabled {
		return c, fmt.Errorf("SCIM provisioning is off: %w", core.ErrNotFound)
	}
	return c, s.require(ctx, audit, core.ActionAdmin, core.SystemResource(core.SystemUsers))
}

// SCIMUsers lists users of the provisioned source, filtered by userName or
// externalId (empty: all), from offset, at most limit.
func (s *Service) SCIMUsers(ctx context.Context, userName, externalID string, offset, limit int) ([]SCIMUser, int, error) {
	c, err := s.requireSCIM(ctx, AuditUserUpdate)
	if err != nil {
		return nil, 0, err
	}
	where := `u.kind = 'user' AND u.source = $1 AND ($2 = '' OR lower(u.username) = lower($2)) AND ($3 = '' OR u.scim_external_id = $3)`
	var total int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM users u WHERE `+where, c.Source, userName, externalID).Scan(&total); err != nil {
		return nil, 0, dbErr(err, "count users")
	}
	rows, err := s.pool.Query(ctx, `SELECT u.id::text FROM users u WHERE `+where+` ORDER BY u.created_at, u.id OFFSET $4 LIMIT $5`,
		c.Source, userName, externalID, offset, limit)
	if err != nil {
		return nil, 0, dbErr(err, "list users")
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, 0, dbErr(err, "list users")
	}
	out := make([]SCIMUser, 0, len(ids))
	for _, id := range ids {
		u, err := s.scimUser(ctx, s.pool, id)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *u)
	}
	return out, total, nil
}

// SCIMGetUser returns a provisioned-source user.
func (s *Service) SCIMGetUser(ctx context.Context, id string) (*SCIMUser, error) {
	c, err := s.requireSCIM(ctx, AuditUserUpdate)
	if err != nil {
		return nil, err
	}
	u, err := s.scimUser(ctx, s.pool, id)
	if err != nil {
		return nil, err
	}
	if u.Source != c.Source || u.Kind != KindUser {
		return nil, fmt.Errorf("user %q: %w", id, core.ErrNotFound)
	}
	return u, nil
}

func (s *Service) scimUser(ctx context.Context, q querier, id string) (*SCIMUser, error) {
	u, err := s.userByID(ctx, q, id)
	if err != nil {
		return nil, err
	}
	out := &SCIMUser{User: *u}
	if err := q.QueryRow(ctx, `SELECT coalesce(scim_external_id, '') FROM users WHERE id = $1`, id).Scan(&out.ExternalID); err != nil {
		return nil, dbErr(err, "user")
	}
	rows, err := q.Query(ctx, `SELECT g.id::text, g.display_name FROM scim_groups g JOIN scim_group_members m ON m.group_id = g.id
		WHERE m.user_id = $1 ORDER BY g.display_name`, id)
	if err != nil {
		return nil, dbErr(err, "user groups")
	}
	defer rows.Close()
	for rows.Next() {
		var g SCIMGroupRef
		if err := rows.Scan(&g.ID, &g.DisplayName); err != nil {
			return nil, err
		}
		out.Groups = append(out.Groups, g)
	}
	return out, rows.Err()
}

// SCIMCreateUser provisions a user of the configured source.
func (s *Service) SCIMCreateUser(ctx context.Context, in SCIMUserInput) (*SCIMUser, error) {
	c, err := s.requireSCIM(ctx, AuditUserCreate)
	if err != nil {
		return nil, err
	}
	if err := ValidateUsername(in.Username); err != nil {
		return nil, err
	}
	email := strings.TrimSpace(in.Email)
	if email != "" && !validEmail(email) {
		return nil, fmt.Errorf("email %q is not an address: %w", email, core.ErrInvalid)
	}
	var uid string
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			INSERT INTO users (username, kind, email, display_name, source, scim_external_id, disabled)
			VALUES ($1, 'user', $2, $3, $4, $5, $6) RETURNING id::text`,
			in.Username, nullIfEmpty(&email), profileName(in.DisplayName), c.Source, nullIfEmpty(&in.ExternalID), !in.Active).Scan(&uid)
		return dbErr(err, fmt.Sprintf("create user %q", in.Username))
	})
	if err != nil {
		return nil, err
	}
	s.record(ctx, core.AuditEvent{Action: AuditUserCreate, Target: "user:" + in.Username,
		Details: map[string]any{"id": uid, "kind": KindUser, "source": c.Source, "provisioned": "scim"}})
	s.credentialsChanged()
	return s.scimUser(ctx, s.pool, uid)
}

// SCIMPatchUser applies the given fields (nil: unchanged) to a provisioned
// user. Deactivating it disables the account and ends its sessions.
func (s *Service) SCIMPatchUser(ctx context.Context, id string, username, displayName, email, externalID *string, active *bool) (*SCIMUser, error) {
	if _, err := s.SCIMGetUser(ctx, id); err != nil {
		return nil, err
	}
	if username != nil || displayName != nil || email != nil {
		in := UserInput{Kind: KindUser}
		old, err := s.userByID(ctx, s.pool, id)
		if err != nil {
			return nil, err
		}
		in.Username = old.Username
		if username != nil {
			in.Username = *username
		}
		if displayName != nil {
			name := profileName(*displayName)
			in.DisplayName = &name
		}
		if email != nil {
			e := strings.TrimSpace(*email)
			in.Email = &e
		}
		if _, err := s.UpdateUser(ctx, id, in); err != nil {
			return nil, err
		}
	}
	if externalID != nil {
		if _, err := s.pool.Exec(ctx, `UPDATE users SET scim_external_id = $2, updated_at = now() WHERE id = $1`, id, nullIfEmpty(externalID)); err != nil {
			return nil, dbErr(err, "update user")
		}
	}
	if active != nil {
		if _, err := s.SetUserDisabled(ctx, id, !*active); err != nil {
			return nil, err
		}
		if !*active {
			// The directory deactivated a leaver: their tokens end for good,
			// not until the account is turned on again (as when an
			// administrator disables someone for a while).
			if _, err := s.pool.Exec(ctx, `UPDATE tokens SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`, id); err != nil {
				return nil, dbErr(err, "revoke the tokens of a deactivated user")
			}
			s.credentialsChanged()
		}
	}
	return s.scimUser(ctx, s.pool, id)
}

// SCIMDeleteUser deletes a provisioned user.
func (s *Service) SCIMDeleteUser(ctx context.Context, id string) error {
	if _, err := s.SCIMGetUser(ctx, id); err != nil {
		return err
	}
	return s.DeleteUser(ctx, id)
}

// ---------------------------------------------------------------- groups

// SCIMGroups lists groups, filtered by displayName (empty: all).
func (s *Service) SCIMGroups(ctx context.Context, displayName string, offset, limit int, members bool) ([]SCIMGroup, int, error) {
	if _, err := s.requireSCIM(ctx, AuditSCIMGroupUpdate); err != nil {
		return nil, 0, err
	}
	var total int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM scim_groups WHERE $1 = '' OR lower(display_name) = lower($1)`, displayName).Scan(&total); err != nil {
		return nil, 0, dbErr(err, "count groups")
	}
	rows, err := s.pool.Query(ctx, `SELECT id::text FROM scim_groups WHERE $1 = '' OR lower(display_name) = lower($1)
		ORDER BY created_at, id OFFSET $2 LIMIT $3`, displayName, offset, limit)
	if err != nil {
		return nil, 0, dbErr(err, "list groups")
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, 0, dbErr(err, "list groups")
	}
	out := make([]SCIMGroup, 0, len(ids))
	for _, id := range ids {
		g, err := s.scimGroup(ctx, s.pool, id, members)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *g)
	}
	return out, total, nil
}

// SCIMGetGroup returns a group with its members.
func (s *Service) SCIMGetGroup(ctx context.Context, id string) (*SCIMGroup, error) {
	if _, err := s.requireSCIM(ctx, AuditSCIMGroupUpdate); err != nil {
		return nil, err
	}
	return s.scimGroup(ctx, s.pool, id, true)
}

func (s *Service) scimGroup(ctx context.Context, q querier, id string, members bool) (*SCIMGroup, error) {
	if !core.IsUUID(id) {
		return nil, fmt.Errorf("group %q: %w", id, core.ErrNotFound)
	}
	g := &SCIMGroup{ID: id}
	err := q.QueryRow(ctx, `SELECT display_name, coalesce(external_id, ''), created_at, updated_at FROM scim_groups WHERE id = $1`, id).
		Scan(&g.DisplayName, &g.ExternalID, &g.CreatedAt, &g.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("group %q: %w", id, core.ErrNotFound)
	}
	if err != nil || !members {
		return g, dbErr(err, "group")
	}
	rows, err := q.Query(ctx, `SELECT u.id::text, u.username FROM scim_group_members m JOIN users u ON u.id = m.user_id
		WHERE m.group_id = $1 ORDER BY u.username`, id)
	if err != nil {
		return nil, dbErr(err, "group members")
	}
	defer rows.Close()
	for rows.Next() {
		var m SCIMMember
		if err := rows.Scan(&m.ID, &m.Username); err != nil {
			return nil, err
		}
		g.Members = append(g.Members, m)
	}
	return g, rows.Err()
}

// SCIMGroupChange is a change of a group: fields to set (nil: unchanged),
// the whole member list to set, or members to add and remove.
type SCIMGroupChange struct {
	DisplayName *string
	ExternalID  *string
	SetMembers  *[]string
	Add, Remove []string
}

// SCIMCreateGroup creates a group with members.
func (s *Service) SCIMCreateGroup(ctx context.Context, displayName, externalID string, members []string) (*SCIMGroup, error) {
	c, err := s.requireSCIM(ctx, AuditSCIMGroupCreate)
	if err != nil {
		return nil, err
	}
	displayName = strings.TrimSpace(displayName)
	if displayName == "" || len(displayName) > 256 {
		return nil, fmt.Errorf("displayName: 1 to 256 characters: %w", core.ErrInvalid)
	}
	var id string
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO scim_groups (display_name, external_id) VALUES ($1, $2) RETURNING id::text`,
			displayName, nullIfEmpty(&externalID)).Scan(&id); err != nil {
			return dbErr(err, fmt.Sprintf("create group %q", displayName))
		}
		return s.changeMembers(ctx, tx, c.Source, id, &members, nil, nil)
	})
	if err != nil {
		return nil, err
	}
	s.groupRolesChanged(ctx)
	s.record(ctx, core.AuditEvent{Action: AuditSCIMGroupCreate, Target: "scim-group:" + displayName, Details: map[string]any{"id": id, "members": len(members)}})
	return s.scimGroup(ctx, s.pool, id, true)
}

// SCIMUpdateGroup applies a change to a group.
func (s *Service) SCIMUpdateGroup(ctx context.Context, id string, ch SCIMGroupChange) (*SCIMGroup, error) {
	c, err := s.requireSCIM(ctx, AuditSCIMGroupUpdate)
	if err != nil {
		return nil, err
	}
	var name string
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		g, err := s.scimGroup(ctx, tx, id, false)
		if err != nil {
			return err
		}
		name = g.DisplayName
		renamed := ch.DisplayName != nil && strings.TrimSpace(*ch.DisplayName) != g.DisplayName
		if ch.DisplayName != nil {
			n := strings.TrimSpace(*ch.DisplayName)
			if n == "" || len(n) > 256 {
				return fmt.Errorf("displayName: 1 to 256 characters: %w", core.ErrInvalid)
			}
			name = n
		}
		if _, err := tx.Exec(ctx, `UPDATE scim_groups SET display_name = $2, external_id = CASE WHEN $3 THEN $4 ELSE external_id END,
			updated_at = now() WHERE id = $1`, id, name, ch.ExternalID != nil, nullIfEmpty(ch.ExternalID)); err != nil {
			return dbErr(err, "update group")
		}
		if err := s.changeMembers(ctx, tx, c.Source, id, ch.SetMembers, ch.Add, ch.Remove); err != nil {
			return err
		}
		if renamed {
			// The mapping matches group names: every member's roles may change.
			return s.resyncGroupMembers(ctx, tx, id)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.groupRolesChanged(ctx)
	s.record(ctx, core.AuditEvent{Action: AuditSCIMGroupUpdate, Target: "scim-group:" + name,
		Details: map[string]any{"id": id, "added": len(ch.Add), "removed": len(ch.Remove), "replaced": ch.SetMembers != nil}})
	return s.scimGroup(ctx, s.pool, id, true)
}

// SCIMDeleteGroup deletes a group; its members lose the roles it granted.
func (s *Service) SCIMDeleteGroup(ctx context.Context, id string) error {
	if _, err := s.requireSCIM(ctx, AuditSCIMGroupDelete); err != nil {
		return err
	}
	var name string
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		g, err := s.scimGroup(ctx, tx, id, true)
		if err != nil {
			return err
		}
		name = g.DisplayName
		if _, err := tx.Exec(ctx, `DELETE FROM scim_groups WHERE id = $1`, id); err != nil {
			return dbErr(err, "delete group")
		}
		for _, m := range g.Members {
			if err := s.resyncSCIMRoles(ctx, tx, m.ID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.groupRolesChanged(ctx)
	s.record(ctx, core.AuditEvent{Action: AuditSCIMGroupDelete, Target: "scim-group:" + name, Details: map[string]any{"id": id}})
	return nil
}

// groupRolesChanged follows a committed change of SCIM groups, whose
// members' roles it may have changed: cached credentials and rights are
// dropped here and, through rolesChanged, on the other nodes.
func (s *Service) groupRolesChanged(ctx context.Context) {
	s.credentialsChanged()
	s.rolesChanged(ctx)
}

// changeMembers sets or edits the members of group id and re-syncs the
// roles of every user whose membership changed. Members are users of the
// provisioned source: SCIM does not reach accounts of other sources.
func (s *Service) changeMembers(ctx context.Context, tx pgx.Tx, source, id string, set *[]string, add, remove []string) error {
	var changed []string
	if set != nil {
		rows, err := tx.Query(ctx, `DELETE FROM scim_group_members WHERE group_id = $1 AND NOT (user_id::text = ANY($2)) RETURNING user_id::text`, id, *set)
		if err != nil {
			return dbErr(err, "set members")
		}
		gone, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return dbErr(err, "set members")
		}
		changed = append(changed, gone...)
		add = append(add, (*set)...)
	}
	for _, uid := range add {
		if !core.IsUUID(uid) {
			return fmt.Errorf("member %q is not a user id: %w", uid, core.ErrInvalid)
		}
		var ok, added bool
		if err := tx.QueryRow(ctx, `
			WITH u AS (SELECT id FROM users WHERE id = $2 AND kind = 'user' AND source = $3),
			     ins AS (INSERT INTO scim_group_members (group_id, user_id) SELECT $1, id FROM u ON CONFLICT DO NOTHING RETURNING 1)
			SELECT EXISTS (SELECT 1 FROM u), EXISTS (SELECT 1 FROM ins)`, id, uid, source).Scan(&ok, &added); err != nil {
			return dbErr(err, "add member")
		}
		if !ok {
			return fmt.Errorf("member %s is not a %s user: %w", uid, source, core.ErrInvalid)
		}
		if added {
			changed = append(changed, uid)
		}
	}
	for _, uid := range remove {
		if !core.IsUUID(uid) {
			continue
		}
		tag, err := tx.Exec(ctx, `DELETE FROM scim_group_members WHERE group_id = $1 AND user_id = $2`, id, uid)
		if err != nil {
			return dbErr(err, "remove member")
		}
		if tag.RowsAffected() > 0 {
			changed = append(changed, uid)
		}
	}
	slices.Sort(changed)
	for _, uid := range slices.Compact(changed) {
		if err := s.resyncSCIMRoles(ctx, tx, uid); err != nil {
			return err
		}
	}
	if len(changed) > 0 {
		s.credentialsChanged()
	}
	return nil
}

func (s *Service) resyncGroupMembers(ctx context.Context, tx pgx.Tx, id string) error {
	rows, err := tx.Query(ctx, `SELECT user_id::text FROM scim_group_members WHERE group_id = $1`, id)
	if err != nil {
		return dbErr(err, "group members")
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return dbErr(err, "group members")
	}
	for _, uid := range ids {
		if err := s.resyncSCIMRoles(ctx, tx, uid); err != nil {
			return err
		}
	}
	s.credentialsChanged()
	return nil
}

// scimGroupsOf lists the names of the SCIM groups of user uid.
func scimGroupsOf(ctx context.Context, q querier, uid string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT g.display_name FROM scim_groups g JOIN scim_group_members m ON m.group_id = g.id WHERE m.user_id = $1`, uid)
	if err != nil {
		return nil, dbErr(err, "user groups")
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// resyncSCIMRoles grants user uid the roles its SCIM groups map to under
// its source's mapping. A source whose sign-in is off grants nothing yet;
// the roles follow at the first sign-in.
func (s *Service) resyncSCIMRoles(ctx context.Context, tx pgx.Tx, uid string) error {
	var source string
	if err := tx.QueryRow(ctx, `SELECT source FROM users WHERE id = $1`, uid).Scan(&source); err != nil {
		return dbErr(err, "user")
	}
	m, err := s.mappingFor(source)
	if err != nil {
		return nil //nolint:nilerr // the source's sign-in is off: no roles until it is on
	}
	groups, err := scimGroupsOf(ctx, tx, uid)
	if err != nil {
		return err
	}
	want := m.Roles(groups)
	if len(groups) > 0 {
		dbRoles, err := s.RolesForGroups(ctx, source, GroupVariants(groups))
		if err != nil {
			return err
		}
		want = append(want, dbRoles...)
	}
	want = slices.Compact(slices.Sorted(slices.Values(want)))
	if err := s.requireCoversRoleChange(ctx, tx, uid, source, want); err != nil {
		return err
	}
	_, _, err = s.syncMappedRoles(ctx, tx, uid, source, want)
	return err
}

// requireCoversRoleChange: a group change through SCIM grants or takes away
// only roles the caller could bind or unbind directly, and never takes
// Admin from the last administrator.
func (s *Service) requireCoversRoleChange(ctx context.Context, tx pgx.Tx, uid, source string, want []string) error {
	rows, err := tx.Query(ctx, `
		SELECT r.name, b.mapped_from IS NOT DISTINCT FROM $2 FROM role_bindings b JOIN roles r ON r.id = b.role_id
		WHERE b.user_id = $1 AND b.subject_kind = 'user'`, uid, source)
	if err != nil {
		return dbErr(err, "load role bindings")
	}
	current := map[string]bool{}
	for rows.Next() {
		var name string
		var mapped bool
		if err := rows.Scan(&name, &mapped); err != nil {
			rows.Close()
			return err
		}
		current[name] = current[name] || mapped
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var changed []string
	dropsAdmin := false
	for _, r := range want {
		if _, ok := current[r]; !ok {
			changed = append(changed, r)
		}
	}
	for r, mapped := range current {
		if mapped && !slices.Contains(want, r) {
			changed = append(changed, r)
			dropsAdmin = dropsAdmin || r == AdminRole
		}
	}
	if len(changed) == 0 {
		return nil
	}
	slices.Sort(changed)
	if err := s.requireCoversRoles(ctx, AuditSCIMGroupUpdate, "user:"+uid, changed); err != nil {
		return err
	}
	if dropsAdmin {
		return ensureOtherAdmin(ctx, tx, uid)
	}
	return nil
}
