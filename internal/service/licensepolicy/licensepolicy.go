// Package licensepolicy enforces RepoConfig.LicensePolicy: a version whose
// declared licenses the repository does not accept is quarantined, and
// released when the policy changes to accept it.
//
// Checks run as jobs: one per published version (hosted uploads and proxy
// cache fills alike) and one per repository whose settings change. Only
// quarantines this package placed (attributes.quarantine_source =
// "license") are ever lifted here; quarantines set by hand or by the
// vulnerability scanner are left alone.
package licensepolicy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// QuarantineSource marks quarantines this package placed (and may lift).
const QuarantineSource = "license"

// Job types.
const (
	JobCheckComponent  = "license.check"
	JobCheckRepository = "license.repository"
)

// repoBatch bounds the versions one repository check reads per query.
const repoBatch = 200

// Licenses returns the licenses a version declares in its files.
type Licenses interface {
	Licenses(ctx context.Context, repo *core.Repository, c *core.Component) ([]string, error)
}

// Notifier hands events to outgoing webhooks.
type Notifier interface {
	Notify(ctx context.Context, e core.Event)
}

// Options configures the service.
type Options struct {
	Pool       *pgxpool.Pool
	Repos      core.RepositoryService
	Components core.ComponentService
	// Licenses reads licenses from package files; attributes.license is
	// always consulted too.
	Licenses Licenses
	Events   core.EventBus
	Notifier Notifier
	Audit    core.AuditLog
	Logger   *slog.Logger
}

// Service checks versions against their repository's license policy.
type Service struct {
	opts Options
	log  *slog.Logger
}

// New returns the service.
func New(o Options) *Service {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	return &Service{opts: o, log: o.Logger}
}

type payload struct {
	ComponentID  string `json:"component_id,omitempty"`
	RepositoryID string `json:"repository_id,omitempty"`
}

// HandleJobs registers the job workers on q.
func (s *Service) HandleJobs(q core.JobQueue) error {
	if err := q.Handle(JobCheckComponent, func(ctx context.Context, j core.Job) error {
		var p payload
		if json.Unmarshal(j.Payload, &p) != nil || !core.IsUUID(p.ComponentID) {
			return nil //nolint:nilerr // malformed: nothing to retry
		}
		_, err := s.CheckComponent(ctx, p.ComponentID)
		if errors.Is(err, core.ErrNotFound) {
			return nil // deleted meanwhile
		}
		return err
	}); err != nil {
		return err
	}
	return q.Handle(JobCheckRepository, func(ctx context.Context, j core.Job) error {
		var p payload
		if json.Unmarshal(j.Payload, &p) != nil || !core.IsUUID(p.RepositoryID) {
			return nil //nolint:nilerr // malformed: nothing to retry
		}
		_, err := s.CheckRepository(ctx, p.RepositoryID)
		if errors.Is(err, core.ErrNotFound) {
			return nil
		}
		return err
	})
}

// Subscribe enqueues a check for every version published to a repository
// with a policy, for every version released from another quarantine (the
// policy may still refuse it), and for every repository whose settings
// change. Every node receives the events; the job keys store each job once.
func (s *Service) Subscribe(ctx context.Context, bus core.EventBus, q core.JobQueue) (func(), error) {
	var subs []core.Subscription
	stop := func() {
		for _, sub := range subs {
			_ = sub.Unsubscribe()
		}
	}
	for _, typ := range []string{core.EventComponentPublished, core.EventComponentReleased} {
		sub, err := bus.Subscribe(ctx, typ, func(ctx context.Context, e core.Event) {
			var c struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(e.Data, &c) != nil || !core.IsUUID(c.ID) || !s.repoHasPolicy(ctx, e.Repository) {
				return
			}
			b, _ := json.Marshal(payload{ComponentID: c.ID})
			if _, err := q.Enqueue(ctx, core.Job{Type: JobCheckComponent, Key: c.ID, Payload: b}); err != nil {
				s.log.WarnContext(ctx, "license policy: enqueue check failed", "component", c.ID, "error", err)
			}
		})
		if err != nil {
			stop()
			return nil, err
		}
		subs = append(subs, sub)
	}
	sub, err := bus.Subscribe(ctx, core.EventRepositoryUpdated, func(ctx context.Context, e core.Event) {
		var r struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(e.Data, &r) != nil || !core.IsUUID(r.ID) {
			return
		}
		b, _ := json.Marshal(payload{RepositoryID: r.ID})
		// Debounced: a burst of settings edits is checked once, after the last.
		if _, err := q.Enqueue(ctx, core.Job{Type: JobCheckRepository, Key: r.ID, Debounce: 10 * time.Second, Payload: b}); err != nil {
			s.log.WarnContext(ctx, "license policy: enqueue repository check failed", "repository", e.Repository, "error", err)
		}
	})
	if err != nil {
		stop()
		return nil, err
	}
	subs = append(subs, sub)
	return stop, nil
}

// repoHasPolicy reports whether the named repository has an active policy.
func (s *Service) repoHasPolicy(ctx context.Context, name string) bool {
	if name == "" {
		return false
	}
	r, err := s.opts.Repos.Get(ctx, name)
	if err != nil {
		return false
	}
	return r.Config.LicensePolicy.Active()
}

// Decision is the outcome of checking one version.
type Decision struct {
	ComponentID string   `json:"component_id"`
	Licenses    []string `json:"licenses"`
	// Reason is why the policy refuses the version; empty when accepted.
	Reason string `json:"reason,omitempty"`
	// Changed is "quarantined", "released" or "" (no change).
	Changed string `json:"changed,omitempty"`
}

// CheckComponent checks one version against its repository's policy and
// quarantines or releases it.
func (s *Service) CheckComponent(ctx context.Context, id string) (*Decision, error) {
	c, err := s.opts.Components.GetComponentByID(ctx, id)
	if err != nil {
		return nil, err
	}
	repo, err := s.opts.Repos.GetByID(ctx, c.RepositoryID)
	if err != nil {
		return nil, err
	}
	return s.check(ctx, repo, c)
}

// CheckRepository checks every version of a repository; it returns how
// many changed.
func (s *Service) CheckRepository(ctx context.Context, repoID string) (int, error) {
	repo, err := s.opts.Repos.GetByID(ctx, repoID)
	if err != nil {
		return 0, err
	}
	active := repo.Config.LicensePolicy.Active()
	changed, after := 0, "00000000-0000-0000-0000-000000000000"
	for {
		// With no policy only the versions it quarantined need a look.
		rows, err := s.opts.Pool.Query(ctx, `SELECT id::text FROM components
WHERE repo_id = $1 AND id > $2::uuid AND ($3 OR (quarantined AND attributes->>'quarantine_source' = $4))
ORDER BY id LIMIT $5`, repo.ID, after, active, QuarantineSource, repoBatch)
		if err != nil {
			return changed, fmt.Errorf("license policy: list versions: %w", err)
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return changed, fmt.Errorf("license policy: list versions: %w", err)
		}
		for _, id := range ids {
			if err := ctx.Err(); err != nil {
				return changed, err
			}
			c, err := s.opts.Components.GetComponentByID(ctx, id)
			if errors.Is(err, core.ErrNotFound) {
				continue
			}
			if err != nil {
				return changed, err
			}
			d, err := s.check(ctx, repo, c)
			if err != nil {
				return changed, err
			}
			if d.Changed != "" {
				changed++
			}
		}
		if len(ids) < repoBatch {
			return changed, nil
		}
		after = ids[len(ids)-1]
	}
}

func (s *Service) check(ctx context.Context, repo *core.Repository, c *core.Component) (*Decision, error) {
	d := &Decision{ComponentID: c.ID, Licenses: []string{}}
	policy := repo.Config.LicensePolicy
	if policy.Active() {
		lics, err := s.licenses(ctx, repo, c)
		if err != nil {
			return nil, err
		}
		d.Licenses = lics
		d.Reason = policy.Check(lics)
	}
	var (
		changed bool
		err     error
	)
	if d.Reason != "" {
		changed, err = s.quarantine(ctx, c.ID, d.Reason)
		if changed {
			d.Changed = "quarantined"
		}
	} else {
		reason := "License accepted"
		if !policy.Active() {
			reason = "License policy turned off"
		}
		changed, err = s.release(ctx, c.ID)
		if changed {
			d.Changed, d.Reason = "released", ""
			s.publish(ctx, repo, c, false, reason)
		}
	}
	if err != nil {
		return nil, err
	}
	if d.Changed == "quarantined" {
		s.publish(ctx, repo, c, true, d.Reason)
	}
	return d, nil
}

// Enforce checks version c of repo now, quarantining it when the policy
// refuses it, as the job does. Paths that make a version downloadable at
// once (an offline bundle's import) call it so no window opens before the
// job runs.
func (s *Service) Enforce(ctx context.Context, repo *core.Repository, c *core.Component) (*Decision, error) {
	return s.check(ctx, repo, c)
}

// Refusal reports why dst's license policy refuses version c, whose files
// are in src: "" when it accepts it (or dst has no policy). Promotion asks
// it before copying, so a refused version never becomes downloadable from
// dst, not even until its check runs.
func (s *Service) Refusal(ctx context.Context, dst, src *core.Repository, c *core.Component) (string, error) {
	policy := dst.Config.LicensePolicy
	if !policy.Active() {
		return "", nil
	}
	lics, err := s.licenses(ctx, src, c)
	if err != nil {
		return "", err
	}
	return policy.Check(lics), nil
}

// licenses gathers the version's declared licenses: what its files say,
// else attributes.license (a string or a list). The files decide when they
// name a license: attributes can come from elsewhere (an offline bundle's
// manifest) and, as alternatives, would otherwise let a version through.
func (s *Service) licenses(ctx context.Context, repo *core.Repository, c *core.Component) ([]string, error) {
	var out []string
	add := func(v string) {
		if v = strings.TrimSpace(v); v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	if s.opts.Licenses != nil {
		lics, err := s.opts.Licenses.Licenses(ctx, repo, c)
		if err != nil {
			return nil, fmt.Errorf("license policy: read licenses of %s: %w", c.ID, err)
		}
		for _, l := range lics {
			add(l)
		}
		if len(out) > 0 {
			return out, nil
		}
	}
	switch v := c.Attributes["license"].(type) {
	case string:
		add(v)
	case []any:
		for _, x := range v {
			if s, ok := x.(string); ok {
				add(s)
			}
		}
	case []string:
		for _, x := range v {
			add(x)
		}
	}
	return out, nil
}

func (s *Service) quarantine(ctx context.Context, id, reason string) (bool, error) {
	tag, err := s.opts.Pool.Exec(ctx, `UPDATE components SET quarantined = true,
	attributes = attributes || jsonb_build_object('quarantine_reason', $2::text, 'quarantine_source', $3::text)
WHERE id = $1 AND NOT quarantined`, id, reason, QuarantineSource)
	if err != nil {
		return false, fmt.Errorf("license policy: quarantine: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Service) release(ctx context.Context, id string) (bool, error) {
	tag, err := s.opts.Pool.Exec(ctx, `UPDATE components SET quarantined = false,
	attributes = attributes - 'quarantine_reason' - 'quarantine_source'
WHERE id = $1 AND quarantined AND attributes->>'quarantine_source' = $2`, id, QuarantineSource)
	if err != nil {
		return false, fmt.Errorf("license policy: release: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// publish audits a change and raises its event for the bus and webhooks.
func (s *Service) publish(ctx context.Context, repo *core.Repository, c *core.Component, quarantined bool, reason string) {
	typ, action := core.EventComponentReleased, "component.release"
	if quarantined {
		typ, action = core.EventComponentQuarantined, "component.quarantine"
	}
	target := "component:" + repo.Name + "/" + core.Coordinates{Namespace: c.Namespace, Name: c.Name, Version: c.Version}.String()
	if s.opts.Audit != nil {
		if err := s.opts.Audit.Record(ctx, core.AuditEvent{Actor: "system", Action: action, Target: target,
			Details: map[string]any{"reason": reason, "source": QuarantineSource}}); err != nil {
			s.log.WarnContext(ctx, "license policy: audit record failed", "target", target, "error", err)
		}
	}
	data, _ := json.Marshal(map[string]any{"id": c.ID, "namespace": c.Namespace, "name": c.Name, "version": c.Version,
		"repository": repo.Name, "quarantined": quarantined, "reason": reason})
	e := core.Event{Type: typ, At: time.Now().UTC(), Actor: "system", Repository: repo.Name, Subject: target, Data: data}
	if s.opts.Events != nil {
		if err := s.opts.Events.Publish(ctx, e); err != nil {
			s.log.WarnContext(ctx, "license policy: publish event failed", "component", c.ID, "error", err)
		}
	}
	if s.opts.Notifier != nil {
		s.opts.Notifier.Notify(ctx, e)
	}
	s.log.InfoContext(ctx, "license policy applied", "component", target, "quarantined", quarantined, "reason", reason)
}
