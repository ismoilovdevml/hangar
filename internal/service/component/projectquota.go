package component

import (
	"context"
	"fmt"
	"path"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/ismoilovdevml/hangar/internal/core"
)

type queryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// projectCap is the quota of a project (auth.Project) holding a
// repository: what its repositories store together.
type projectCap struct {
	name    string
	quota   int64
	repoIDs []string
	before  int64
}

// projectCaps are the projects with a quota whose patterns match repo,
// sorted by name, with their repositories.
func projectCaps(ctx context.Context, q queryer, repo string) ([]*projectCap, error) {
	rows, err := q.Query(ctx, `SELECT name, repositories, quota_bytes FROM projects WHERE quota_bytes > 0 ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("project quotas: %w", err)
	}
	type project struct {
		name     string
		patterns []string
		quota    int64
	}
	var matched []project
	for rows.Next() {
		var p project
		if err := rows.Scan(&p.name, &p.patterns, &p.quota); err != nil {
			rows.Close()
			return nil, err
		}
		if matchesAny(p.patterns, repo) {
			matched = append(matched, p)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(matched) == 0 {
		return nil, err
	}
	repos, err := q.Query(ctx, `SELECT id::text, name FROM repositories WHERE type <> 'group'`)
	if err != nil {
		return nil, fmt.Errorf("project quotas: %w", err)
	}
	var all [][2]string
	for repos.Next() {
		var id, name string
		if err := repos.Scan(&id, &name); err != nil {
			repos.Close()
			return nil, err
		}
		all = append(all, [2]string{id, name})
	}
	repos.Close()
	if err := repos.Err(); err != nil {
		return nil, err
	}
	out := make([]*projectCap, 0, len(matched))
	for _, p := range matched {
		c := &projectCap{name: p.name, quota: p.quota}
		for _, r := range all {
			if matchesAny(p.patterns, r[1]) {
				c.repoIDs = append(c.repoIDs, r[0])
			}
		}
		out = append(out, c)
	}
	return out, nil
}

func matchesAny(patterns []string, name string) bool {
	return slices.ContainsFunc(patterns, func(p string) bool {
		ok, _ := path.Match(p, name)
		return ok
	})
}

// projectUsage is what the repositories store together.
func projectUsage(ctx context.Context, q queryer, ids []string) (int64, error) {
	var n int64
	err := q.QueryRow(ctx, `SELECT COALESCE((SELECT sum(size_bytes) FROM repository_stats WHERE repo_id = ANY($1::uuid[])), 0)
	+ COALESCE((SELECT sum(size * n) FROM repository_stats_log WHERE repo_id = ANY($1::uuid[]) AND kind = 'a'), 0)`, ids).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("project usage: %w", err)
	}
	return n, nil
}

// lockedProjectCaps serialises the publishes into the projects holding
// repo that have a quota, and records their usage before the publish.
func lockedProjectCaps(ctx context.Context, tx pgx.Tx, repo string) ([]*projectCap, error) {
	caps, err := projectCaps(ctx, tx, repo)
	if err != nil {
		return nil, err
	}
	for _, c := range caps {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('hangar.project-quota.' || $1, 0))`, c.name); err != nil {
			return nil, fmt.Errorf("project quota lock: %w", err)
		}
		if c.before, err = projectUsage(ctx, tx, c.repoIDs); err != nil {
			return nil, err
		}
	}
	return caps, nil
}

// checkProjectCaps refuses a publish that takes a project over its quota.
func checkProjectCaps(ctx context.Context, tx pgx.Tx, repo string, caps []*projectCap) error {
	for _, c := range caps {
		after, err := projectUsage(ctx, tx, c.repoIDs)
		if err != nil {
			return err
		}
		if after > c.quota && after > c.before {
			return fmt.Errorf("repository %q: project %s has %s of %s used, this upload needs %s more: %w", repo, c.name,
				humanBytes(c.before), humanBytes(c.quota), humanBytes(after-c.before), core.ErrQuotaExceeded)
		}
	}
	return nil
}

// projectRoom is the bytes repo may still take under its projects'
// quotas, or -1 when none has one.
func projectRoom(ctx context.Context, q queryer, repo string) (int64, error) {
	caps, err := projectCaps(ctx, q, repo)
	if err != nil {
		return 0, err
	}
	room := int64(-1)
	for _, c := range caps {
		used, err := projectUsage(ctx, q, c.repoIDs)
		if err != nil {
			return 0, err
		}
		if r := max(c.quota-used, 0); room < 0 || r < room {
			room = r
		}
	}
	return room, nil
}
