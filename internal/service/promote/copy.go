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
			_, err := s.opts.Components.GetComponent(ctx, dst.ID, c.Namespace, c.Name, c.Version)
			if err == nil {
				res.Present++
				continue
			}
			if !errors.Is(err, core.ErrNotFound) {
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

func (r *CopyResult) note(line string) {
	if len(r.Errors) < maxCopyErrors {
		r.Errors = append(r.Errors, line)
	}
}
