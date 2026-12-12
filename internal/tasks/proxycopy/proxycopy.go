// Package proxycopy is the "proxy_copy" task: it copies the versions a
// repository (usually a proxy of the registry being retired) holds into a
// hosted repository, zero-copy where both share a blob store. Run on a
// schedule while clients pull through the proxy, it moves what is actually
// used out of the old registry without a downtime: a lazy migration.
package proxycopy

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/service/promote"
	"github.com/ismoilovdevml/hangar/internal/tasks"
)

// TaskType is the task type of a proxy copy.
const TaskType = "proxy_copy"

const maxLimit = 1_000_000

// Config of a copy task.
type Config struct {
	// Source is the repository copied from: a proxy or hosted repository.
	Source string `json:"source"`
	// Target is the hosted repository copied into, of the same format.
	Target string `json:"target"`
	// MaxSeverity refuses versions with open findings of this severity or
	// worse; RequireScan also refuses versions not scanned yet.
	MaxSeverity string `json:"max_severity,omitempty"`
	RequireScan bool   `json:"require_scan,omitempty"`
	// Limit bounds the copies of one run (0: all).
	Limit int `json:"limit,omitempty"`
}

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,62}$`)

// Parse decodes and checks a config.
func Parse(raw json.RawMessage) (Config, error) {
	var c Config
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &c); err != nil {
			return c, fmt.Errorf("task config: %w", core.ErrInvalid)
		}
	}
	if !nameRE.MatchString(c.Source) {
		return c, fmt.Errorf("source: name the repository to copy from: %w", core.ErrInvalid)
	}
	if !nameRE.MatchString(c.Target) {
		return c, fmt.Errorf("target: name the hosted repository to copy into: %w", core.ErrInvalid)
	}
	if c.Source == c.Target {
		return c, fmt.Errorf("source and target are the same repository: %w", core.ErrInvalid)
	}
	switch c.MaxSeverity {
	case "", "low", "medium", "high", "critical":
	default:
		return c, fmt.Errorf("max_severity: low, medium, high or critical: %w", core.ErrInvalid)
	}
	if c.RequireScan && c.MaxSeverity == "" {
		return c, fmt.Errorf("require_scan applies with max_severity: %w", core.ErrInvalid)
	}
	if c.Limit < 0 || c.Limit > maxLimit {
		return c, fmt.Errorf("limit: 0 to %d versions a run: %w", maxLimit, core.ErrInvalid)
	}
	return c, nil
}

// Copier is the promotion service's Copy.
type Copier interface {
	Copy(ctx context.Context, req promote.CopyRequest, progress func(checked int)) (*promote.CopyResult, error)
}

// Task runs copies.
type Task struct {
	copier Copier
	repos  core.RepositoryService
	authz  core.AuthZ
}

// New returns the task. authz may be nil (tests).
func New(copier Copier, repos core.RepositoryService, authz core.AuthZ) *Task {
	return &Task{copier: copier, repos: repos, authz: authz}
}

// Executor is the tasks.Executor of TaskType.
func (t *Task) Executor() tasks.Executor { return executor{t} }

type executor struct{ t *Task }

var _ tasks.ConfigHooks = executor{}

func (executor) Validate(raw json.RawMessage) error {
	_, err := Parse(raw)
	return err
}

func (e executor) PrepareConfig(ctx context.Context, _ string, raw, _ json.RawMessage) (json.RawMessage, error) {
	c, err := Parse(raw)
	if err != nil {
		return nil, err
	}
	if err := e.t.Authorize(ctx, c); err != nil {
		return nil, err
	}
	return json.Marshal(c)
}

func (e executor) AuthorizeRun(ctx context.Context, raw json.RawMessage) error {
	c, err := Parse(raw)
	if err != nil {
		return err
	}
	return e.t.Authorize(ctx, c)
}

func (executor) RedactConfig(raw json.RawMessage) json.RawMessage { return raw }

// Authorize checks that the caller may read the source and write the
// target, as a promotion of each version would need, and that both exist
// with matching formats.
func (t *Task) Authorize(ctx context.Context, c Config) error {
	if t.authz != nil {
		p := core.PrincipalFrom(ctx)
		if err := t.authz.Authorize(ctx, p, core.ActionRead, core.RepoResource(c.Source)); err != nil {
			return err
		}
		if err := t.authz.Authorize(ctx, p, core.ActionWrite, core.RepoResource(c.Target)); err != nil {
			return err
		}
	}
	src, err := t.repos.Get(ctx, c.Source)
	if err != nil {
		return fmt.Errorf("source %s: %w", c.Source, err)
	}
	dst, err := t.repos.Get(ctx, c.Target)
	if err != nil {
		return fmt.Errorf("target %s: %w", c.Target, err)
	}
	switch {
	case dst.Type != core.RepoHosted:
		return fmt.Errorf("target %s is a %s repository; copy into a hosted one: %w", dst.Name, dst.Type, core.ErrInvalid)
	case src.Type == core.RepoGroup:
		return fmt.Errorf("source %s is a group; copy from its members: %w", src.Name, core.ErrInvalid)
	case src.Format != dst.Format:
		return fmt.Errorf("%s holds %s packages, %s %s: %w", src.Name, src.Format, dst.Name, dst.Format, core.ErrInvalid)
	}
	return nil
}

func (e executor) Execute(ctx context.Context, x *tasks.Exec) error {
	c, err := Parse(x.Task.Config)
	if err != nil {
		return err
	}
	x.Progress(0, "Listing "+c.Source)
	res, err := e.t.copier.Copy(ctx, promote.CopyRequest{Source: c.Source, Target: c.Target, MaxSeverity: c.MaxSeverity, RequireScan: c.RequireScan, Limit: c.Limit},
		func(n int) {
			if n%100 == 0 {
				x.Progress(0, fmt.Sprintf("Checked %d versions", n))
			}
		})
	if res != nil {
		x.SetResult(res)
		x.Logf("Checked %d versions of %s: %d copied into %s (%d bytes across blob stores), %d already there, %d waiting for approval, %d refused, %d failed",
			res.Checked, c.Source, res.Copied, c.Target, res.Bytes, res.Present, res.Pending, res.Refused, res.Failed)
		for _, l := range res.Errors {
			x.Logf("%s", l)
		}
		if res.More {
			x.Logf("Stopped at the limit of %d; the next run carries on", c.Limit)
		}
	}
	if err == nil && res != nil && res.Failed > 0 && res.Copied == 0 && res.Present == 0 {
		return fmt.Errorf("no version could be copied; first error: %s", res.Errors[0])
	}
	return err
}
