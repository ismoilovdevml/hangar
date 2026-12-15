package promote

import (
	"context"
	"errors"
	"fmt"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// CopyRequest copies every version a repository holds that a hosted
// repository does not have yet: the "proxy_copy" task, which empties the
// cache of a proxy of an old registry into a hosted repository while
// clients keep pulling (a lazy migration).
type CopyRequest struct {
	// Source is the repository copied from, usually a proxy.
	Source string
	// Target is a hosted repository of the same format.
	Target string
	// MaxSeverity and RequireScan gate each version as in Request.
	MaxSeverity string
	RequireScan bool
	// Limit stops after this many copies (0: no limit), so one run of a
	// large cache stays short; the next run carries on.
	Limit int
}

// CopyResult sums up a copy.
type CopyResult struct {
	Checked int   `json:"checked"`
	Copied  int   `json:"copied"`
	Present int   `json:"present"`
	Pending int   `json:"pending,omitempty"`
	Refused int   `json:"refused,omitempty"`
	Failed  int   `json:"failed,omitempty"`
	Bytes   int64 `json:"bytes_copied"`
	// Errors are the first failures, one line each.
	Errors []string `json:"errors,omitempty"`
	// More: Limit was reached before the end.
	More bool `json:"more,omitempty"`
}

const maxCopyErrors = 20

// Copy promotes each version of req.Source missing from req.Target. A
// version refused by a gate (findings, the target's license policy,
// quarantine) is counted and skipped; one needing approval becomes a
// request. progress, when set, is told how many versions were checked.
func (s *Service) Copy(ctx context.Context, req CopyRequest, progress func(checked int)) (*CopyResult, error) {
	src, err := s.opts.Repos.Get(ctx, req.Source)
	if err != nil {
		return nil, fmt.Errorf("repository %s: %w", req.Source, err)
	}
	dst, err := s.opts.Repos.Get(ctx, req.Target)
	if err != nil {
		return nil, fmt.Errorf("repository %s: %w", req.Target, err)
	}
	switch {
	case src.ID == dst.ID:
		return nil, fmt.Errorf("source and target are both %s: %w", src.Name, core.ErrInvalid)
	case src.Format != dst.Format:
		return nil, fmt.Errorf("%s holds %s packages, %s %s: %w", src.Name, src.Format, dst.Name, dst.Format, core.ErrInvalid)
	case dst.Type != core.RepoHosted:
		return nil, fmt.Errorf("copy into a hosted repository; %s is a %s repository: %w", dst.Name, dst.Type, core.ErrInvalid)
	case src.Type == core.RepoGroup:
		return nil, fmt.Errorf("%s is a group; copy from its members: %w", src.Name, core.ErrInvalid)
	}
	res := &CopyResult{}
	cursor := ""
	for {
		page, err := s.opts.Components.ListComponents(ctx, core.ComponentQuery{RepositoryID: src.ID, Limit: core.MaxPageSize, Cursor: cursor})
		if err != nil {
			return res, err
		}
		// Which versions of the page the target holds, in one query: a copy
		// that runs every night over a large proxy otherwise asks once per
		// version it already copied.
		present, err := s.presentIn(ctx, dst.ID, page.Items)
		if err != nil {
			return res, err
		}
		for _, c := range page.Items {
			if err := ctx.Err(); err != nil {
				return res, err
			}
			res.Checked++
			if progress != nil {
				progress(res.Checked)
			}
			if c.Quarantined {
				res.Refused++
				continue
			}
			if present != nil {
				if present[coordKey(c)] {
					res.Present++
					continue
				}
			} else if _, err := s.opts.Components.GetComponent(ctx, dst.ID, c.Namespace, c.Name, c.Version); err == nil {
				res.Present++
				continue
			} else if !errors.Is(err, core.ErrNotFound) {
				return res, err
			}
			if req.Limit > 0 && res.Copied+res.Pending >= req.Limit {
				res.More = true
				return res, nil
			}
			r, err := s.Promote(ctx, Request{ComponentID: c.ID, Repository: dst.Name, MaxSeverity: req.MaxSeverity, RequireScan: req.RequireScan,
				Note: "copied from " + src.Name})
			switch {
			case err == nil && r.Pending:
				res.Pending++
			case err == nil:
				res.Copied++
				res.Bytes += r.BytesCopied
			case errors.Is(err, core.ErrQuarantined):
				res.Refused++
				res.note(fmt.Sprintf("%s: %s", coordinates(c), core.Message(err)))
			case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
				return res, err
			default:
				res.Failed++
				res.note(fmt.Sprintf("%s: %s", coordinates(c), core.Message(err)))
			}
		}
		if page.NextCursor == "" {
			return res, nil
		}
		cursor = page.NextCursor
	}
}

func coordKey(c *core.Component) string { return c.Namespace + "\x00" + c.Name + "\x00" + c.Version }

// presentIn reports which of comps repository repoID holds, by
// coordinates; nil without a database (the caller asks one by one).
func (s *Service) presentIn(ctx context.Context, repoID string, comps []*core.Component) (map[string]bool, error) {
	if s.opts.Pool == nil {
		return nil, nil
	}
	ns, names, vers := make([]string, len(comps)), make([]string, len(comps)), make([]string, len(comps))
	for i, c := range comps {
		ns[i], names[i], vers[i] = c.Namespace, c.Name, c.Version
	}
	rows, err := s.opts.Pool.Query(ctx, `SELECT c.namespace, c.name, c.version FROM components c
		JOIN unnest($2::text[], $3::text[], $4::text[]) AS w(namespace, name, version)
		  ON c.namespace = w.namespace AND c.name = w.name AND c.version = w.version
		WHERE c.repo_id = $1`, repoID, ns, names, vers)
	if err != nil {
		return nil, fmt.Errorf("versions held by the target: %w", err)
	}
	defer rows.Close()
	out := make(map[string]bool, len(comps))
	for rows.Next() {
		var c core.Component
		if err := rows.Scan(&c.Namespace, &c.Name, &c.Version); err != nil {
			return nil, err
		}
		out[coordKey(&c)] = true
	}
	return out, rows.Err()
}

func (r *CopyResult) note(line string) {
	if len(r.Errors) < maxCopyErrors {
		r.Errors = append(r.Errors, line)
	}
}
