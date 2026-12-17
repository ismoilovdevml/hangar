// Package replication copies the versions published to hosted repositories
// to other Hangar servers: an edge site close to its users, or a disaster
// recovery copy. A target is a Hangar URL, a token of it allowed to write,
// and repository name patterns; every minute the "replication" task sends
// each matching hosted repository's versions the target has not received
// yet as an offline bundle to the target's import endpoint
// (POST /repositories/{name}/bundle:import), into the repository of the
// same name there. A version is sent once; failures back off. A target may
// cap the bandwidth its syncs use and name daily pause windows in which the
// scheduled sync does not run (a nightly backup on the same link).
package replication

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/secrets"
	"github.com/ismoilovdevml/hangar/internal/service/bundle"
	"github.com/ismoilovdevml/hangar/internal/tasks"
)

// TaskType is the task that replicates.
const TaskType = "replication"

// Audit actions.
const (
	AuditCreate = "replication.target.create"
	AuditDelete = "replication.target.delete"
	AuditUpdate = "replication.target.update"
)

// Target states.
const (
	StateInSync   = "in_sync"
	StateLagging  = "lagging"
	StateFailing  = "failing"
	StateDisabled = "disabled"
	// StatePaused is a target in one of its pause windows.
	StatePaused = "paused"
)

const (
	// batch bounds the versions of one bundle.
	batch = 200
	// maxPatterns bounds a target's repository patterns.
	maxPatterns = 50
	// maxBackoff bounds the wait after failures.
	maxBackoff = time.Hour
	// runBudget bounds one run per target, so a large backlog does not hold
	// the task: the next run carries on.
	runBudget = 10 * time.Minute
)

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,62}$`)
var patternRE = regexp.MustCompile(`^[a-z0-9*?\[\]^!-]{1,64}$`)

// TargetInput creates a target.
type TargetInput struct {
	Name         string   `json:"name"`
	URL          string   `json:"url"`
	Kind         string   `json:"kind"`
	Repositories []string `json:"repositories"`
	Enabled      *bool    `json:"enabled"`
	// Token is a token of the target with write on its repositories.
	Token string `json:"token"`
	// MaxBytesPerSecond caps the bandwidth of the target's syncs; 0 for
	// none. Absent on update: unchanged.
	MaxBytesPerSecond *int64 `json:"max_bytes_per_second"`
	// PauseWindows are daily times without scheduled syncs. Absent on
	// update: unchanged.
	PauseWindows *[]Window `json:"pause_windows"`
	// Timezone of the pause windows (IANA name), UTC by default. Absent on
	// update: unchanged.
	Timezone *string `json:"timezone"`
}

// Target is a replication target and how far it is.
type Target struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	URL          string     `json:"url"`
	Kind         string     `json:"kind"`
	Repositories []string   `json:"repositories"`
	Enabled      bool       `json:"enabled"`
	State        string     `json:"state"`
	LagSeconds   *int64     `json:"lag_seconds"`
	ObjectsToday int        `json:"objects_today"`
	Pending      int        `json:"pending"`
	LastError    *string    `json:"last_error"`
	LastSuccess  *time.Time `json:"last_success_at"`
	RetryAt      *time.Time `json:"retry_at"`
	CreatedAt    time.Time  `json:"created_at"`
	// MaxBytesPerSecond caps the bandwidth of a sync; 0 for none.
	MaxBytesPerSecond int64    `json:"max_bytes_per_second"`
	PauseWindows      []Window `json:"pause_windows"`
	Timezone          string   `json:"timezone"`
	// PausedUntil is the end of the pause window the target is in.
	PausedUntil *time.Time `json:"paused_until"`
	token       string
	failures    int
	loc         *time.Location
}

// URLGuard vets an outbound URL (proxy.Guard).
type URLGuard interface {
	ValidateRemote(ctx context.Context, remoteURL string, proxied bool) error
}

// Bundles plans and writes bundles (bundle.Service).
type Bundles interface {
	Plan(ctx context.Context, repository string, sel bundle.Selection) (*bundle.Manifest, *core.Repository, error)
	Export(ctx context.Context, w io.Writer, m *bundle.Manifest, repo *core.Repository) (*bundle.ExportResult, error)
}

// Options are the collaborators of the service; all but Logger and Now
// are required.
type Options struct {
	Pool    *pgxpool.Pool
	Repos   core.RepositoryService
	Bundles Bundles
	Keyring *secrets.Keyring
	AuthZ   core.AuthZ
	Audit   core.AuditLog
	Guard   URLGuard
	Clients core.HTTPClientFactory
	Logger  *slog.Logger
	Now     func() time.Time
}

// Service manages targets and replicates.
type Service struct {
	opts Options
	log  *slog.Logger
}

// New returns the service.
func New(o Options) *Service {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Service{opts: o, log: o.Logger}
}

func (s *Service) require(ctx context.Context, action core.Action) error {
	return s.opts.AuthZ.Authorize(ctx, core.PrincipalFrom(ctx), action, core.SystemResource(core.SystemCluster))
}

// validate checks in and returns the URL without a trailing slash.
func (s *Service) validate(ctx context.Context, in *TargetInput) error {
	in.URL = strings.TrimRight(strings.TrimSpace(in.URL), "/")
	if !nameRE.MatchString(in.Name) {
		return fmt.Errorf("name: 2 to 63 lower-case letters, digits and dashes: %w", core.ErrInvalid)
	}
	u, err := url.Parse(in.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("url: the target Hangar's address, such as https://hangar-edge.example.com, without credentials: %w", core.ErrInvalid)
	}
	if err := s.opts.Guard.ValidateRemote(ctx, in.URL, false); err != nil {
		return fmt.Errorf("url: %w", err)
	}
	switch in.Kind {
	case "":
		in.Kind = "edge"
	case "edge", "dr":
	default:
		return fmt.Errorf("kind: edge or dr: %w", core.ErrInvalid)
	}
	if len(in.Repositories) == 0 || len(in.Repositories) > maxPatterns {
		return fmt.Errorf("repositories: 1 to %d names or patterns: %w", maxPatterns, core.ErrInvalid)
	}
	for _, p := range in.Repositories {
		if !patternRE.MatchString(p) {
			return fmt.Errorf("repositories: %q: a repository name or pattern: %w", p, core.ErrInvalid)
		}
		if _, err := path.Match(p, ""); err != nil {
			return fmt.Errorf("repositories: %q: bad pattern: %w", p, core.ErrInvalid)
		}
	}
	if strings.TrimSpace(in.Token) == "" {
		return fmt.Errorf("token: a token of the target that may write its repositories: %w", core.ErrInvalid)
	}
	if in.MaxBytesPerSecond == nil {
		in.MaxBytesPerSecond = new(int64(0))
	}
	if in.PauseWindows == nil {
		in.PauseWindows = &[]Window{}
	}
	if in.Timezone == nil || *in.Timezone == "" {
		in.Timezone = new("UTC")
	}
	_, err = validateLimits(*in.MaxBytesPerSecond, *in.PauseWindows, *in.Timezone)
	return err
}

// Create adds a target (system:cluster:admin).
func (s *Service) Create(ctx context.Context, in TargetInput) (*Target, error) {
	if err := s.require(ctx, core.ActionAdmin); err != nil {
		return nil, err
	}
	if err := s.validate(ctx, &in); err != nil {
		return nil, err
	}
	if s.opts.Keyring == nil {
		return nil, fmt.Errorf("replication tokens are sealed with security.secret_key; set it: %w", core.ErrInvalid)
	}
	enabled := in.Enabled == nil || *in.Enabled
	var id string
	err := pgx.BeginFunc(ctx, s.opts.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT gen_random_uuid()::text`).Scan(&id); err != nil {
			return err
		}
		sealed, err := s.opts.Keyring.SealString(secrets.ReplicationContext(id), in.Token)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO replication_targets (id, name, url, kind, repositories, enabled, token,
			max_bytes_per_second, pause_windows, timezone)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`, id, in.Name, in.URL, in.Kind, in.Repositories, enabled, sealed,
			*in.MaxBytesPerSecond, *in.PauseWindows, *in.Timezone)
		return err
	})
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		return nil, fmt.Errorf("replication target %q: %w", in.Name, core.ErrAlreadyExists)
	}
	if err != nil {
		return nil, err
	}
	s.record(ctx, AuditCreate, in.Name, map[string]any{"url": in.URL, "kind": in.Kind, "repositories": in.Repositories,
		"max_bytes_per_second": *in.MaxBytesPerSecond, "pause_windows": *in.PauseWindows, "timezone": *in.Timezone})
	return s.get(ctx, in.Name)
}

// Delete removes a target and what it recorded (system:cluster:admin).
// The target keeps what it received.
func (s *Service) Delete(ctx context.Context, name string) error {
	if err := s.require(ctx, core.ActionAdmin); err != nil {
		return err
	}
	tag, err := s.opts.Pool.Exec(ctx, `DELETE FROM replication_targets WHERE name = $1`, name)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("replication target %q: %w", name, core.ErrNotFound)
	}
	s.record(ctx, AuditDelete, name, nil)
	return nil
}

// ErrBusy refuses a sync of a target that is being synced.
var ErrBusy = fmt.Errorf("a sync is running: %w", core.ErrAlreadyExists)

// Get returns a target with its state (system:cluster:read).
func (s *Service) Get(ctx context.Context, name string) (*Target, error) {
	if err := s.require(ctx, core.ActionRead); err != nil {
		return nil, err
	}
	return s.get(ctx, name)
}

// Update changes a target (system:cluster:admin): its address, kind,
// repositories, whether it is enabled, and its token when one is given.
// What it was sent stays recorded; a changed address starts afresh.
func (s *Service) Update(ctx context.Context, name string, in TargetInput) (*Target, error) {
	if err := s.require(ctx, core.ActionAdmin); err != nil {
		return nil, err
	}
	cur, err := s.get(ctx, name)
	if err != nil {
		return nil, err
	}
	in.Name = cur.Name
	// Settings a client does not send stay as they are.
	if in.MaxBytesPerSecond == nil {
		in.MaxBytesPerSecond = &cur.MaxBytesPerSecond
	}
	if in.PauseWindows == nil {
		in.PauseWindows = &cur.PauseWindows
	}
	if in.Timezone == nil {
		in.Timezone = &cur.Timezone
	}
	keepToken := strings.TrimSpace(in.Token) == ""
	if keepToken {
		in.Token = "unchanged" // validate asks for one
	}
	if err := s.validate(ctx, &in); err != nil {
		return nil, err
	}
	enabled := cur.Enabled
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	err = pgx.BeginFunc(ctx, s.opts.Pool, func(tx pgx.Tx) error {
		token := cur.token
		if !keepToken {
			if s.opts.Keyring == nil {
				return fmt.Errorf("replication tokens are sealed with security.secret_key; set it: %w", core.ErrInvalid)
			}
			if token, err = s.opts.Keyring.SealString(secrets.ReplicationContext(cur.ID), in.Token); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE replication_targets SET url = $2, kind = $3, repositories = $4, enabled = $5, token = $6,
			max_bytes_per_second = $7, pause_windows = $8, timezone = $9,
			failures = 0, last_error = NULL, retry_at = NULL, updated_at = now() WHERE id = $1`,
			cur.ID, in.URL, in.Kind, in.Repositories, enabled, token, *in.MaxBytesPerSecond, *in.PauseWindows, *in.Timezone); err != nil {
			return err
		}
		if in.URL != cur.URL {
			// Another server: it holds nothing of what the old one received.
			_, err := tx.Exec(ctx, `DELETE FROM replication_log WHERE target_id = $1`, cur.ID)
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.record(ctx, AuditUpdate, name, map[string]any{"url": in.URL, "kind": in.Kind, "repositories": in.Repositories,
		"enabled": enabled, "token_changed": !keepToken, "max_bytes_per_second": *in.MaxBytesPerSecond,
		"pause_windows": *in.PauseWindows, "timezone": *in.Timezone})
	return s.get(ctx, name)
}

// List returns the targets with their state (system:cluster:read).
func (s *Service) List(ctx context.Context) ([]*Target, error) {
	if err := s.require(ctx, core.ActionRead); err != nil {
		return nil, err
	}
	return s.targets(ctx, "")
}

func (s *Service) get(ctx context.Context, name string) (*Target, error) {
	ts, err := s.targets(ctx, name)
	if err != nil {
		return nil, err
	}
	if len(ts) == 0 {
		return nil, fmt.Errorf("replication target %q: %w", name, core.ErrNotFound)
	}
	return ts[0], nil
}

func (s *Service) targets(ctx context.Context, name string) ([]*Target, error) {
	now := s.opts.Now()
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	rows, err := s.opts.Pool.Query(ctx, `SELECT t.id::text, t.name, t.url, t.kind, t.repositories, t.enabled, t.token, t.failures,
		t.last_error, t.last_success_at, t.retry_at, t.created_at, t.max_bytes_per_second, t.pause_windows, t.timezone,
		(SELECT count(*) FROM replication_log l WHERE l.target_id = t.id AND l.replicated_at >= $2)
		FROM replication_targets t WHERE $1 = '' OR t.name = $1 ORDER BY t.name`, name, day)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (*Target, error) {
		t := &Target{}
		err := r.Scan(&t.ID, &t.Name, &t.URL, &t.Kind, &t.Repositories, &t.Enabled, &t.token, &t.failures,
			&t.LastError, &t.LastSuccess, &t.RetryAt, &t.CreatedAt, &t.MaxBytesPerSecond, &t.PauseWindows, &t.Timezone, &t.ObjectsToday)
		if err != nil {
			return t, err
		}
		if t.loc, err = time.LoadLocation(t.Timezone); err != nil {
			t.loc = time.UTC // a zone the system no longer knows
		}
		return t, nil
	})
	if err != nil {
		return nil, err
	}
	for _, t := range out {
		if err := s.fillState(ctx, t, now); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// fillState sets what is pending and the state of t.
func (s *Service) fillState(ctx context.Context, t *Target, now time.Time) error {
	ids, err := s.repoIDs(ctx, t.Repositories)
	if err != nil {
		return err
	}
	var oldest *time.Time
	if err := s.opts.Pool.QueryRow(ctx, `SELECT count(*), min(coalesce(c.content_changed_at, c.created_at)) FROM components c
		WHERE c.repo_id = ANY($1::uuid[]) AND NOT c.quarantined AND `+lacks("$2", "$3"), ids, t.ID, t.URL).Scan(&t.Pending, &oldest); err != nil {
		return err
	}
	if oldest != nil {
		lag := int64(now.Sub(*oldest).Seconds())
		t.LagSeconds = &lag
	} else {
		zero := int64(0)
		t.LagSeconds = &zero
	}
	if until := pausedUntil(t.PauseWindows, t.loc, now); !until.IsZero() {
		t.PausedUntil = &until
	}
	switch {
	case !t.Enabled:
		t.State = StateDisabled
	case t.LastError != nil:
		t.State = StateFailing
	case t.PausedUntil != nil:
		t.State = StatePaused
	case t.Pending > 0:
		t.State = StateLagging
	default:
		t.State = StateInSync
	}
	return nil
}

// repoIDs are the hosted repositories whose names match patterns.
func (s *Service) repoIDs(ctx context.Context, patterns []string) ([]string, error) {
	rows, err := s.opts.Pool.Query(ctx, `SELECT id::text, name FROM repositories WHERE type = 'hosted' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			rows.Close()
			return nil, err
		}
		if matches(patterns, name) {
			ids = append(ids, id)
		}
	}
	rows.Close()
	return ids, rows.Err()
}

func matches(patterns []string, name string) bool {
	return slices.ContainsFunc(patterns, func(p string) bool {
		ok, _ := path.Match(p, name)
		return ok
	})
}

func (s *Service) record(ctx context.Context, action, target string, details map[string]any) {
	if s.opts.Audit == nil {
		return
	}
	if err := s.opts.Audit.Record(ctx, core.AuditEvent{Action: action, Target: "replication:" + target, Outcome: core.OutcomeSuccess, Details: details}); err != nil {
		s.log.WarnContext(ctx, "replication: audit failed", "error", err)
	}
}

// Executor is the tasks.Executor of TaskType: one pass over every enabled
// target not waiting out a failure or in a pause window.
func (s *Service) Executor() tasks.Executor {
	return tasks.Func(func(ctx context.Context, x *tasks.Exec) error {
		sent, failed, err := s.scheduled(ctx, x.Logf)
		if err != nil {
			return err
		}
		x.Progress(1, fmt.Sprintf("%d versions sent, %d targets failing", sent, failed))
		return nil
	})
}

// scheduled is one scheduled pass; logf gets a line per target.
func (s *Service) scheduled(ctx context.Context, logf func(string, ...any)) (sent, failed int, err error) {
	ts, err := s.targets(ctx, "")
	if err != nil {
		return 0, 0, err
	}
	now := s.opts.Now()
	for _, t := range ts {
		if !t.Enabled || t.Pending == 0 || (t.RetryAt != nil && t.RetryAt.After(now)) {
			continue
		}
		if t.PausedUntil != nil {
			logf("%s: paused until %s", t.Name, t.PausedUntil.In(t.loc).Format("15:04 MST"))
			continue
		}
		// The run stops at the next pause window (after the bundle on its
		// way).
		n, err := s.replicate(ctx, t, nextPause(t.PauseWindows, t.loc, now))
		sent += n
		if err != nil {
			failed++
			logf("%s: %d versions sent, then: %v", t.Name, n, err)
			continue
		}
		logf("%s: %d versions sent", t.Name, n)
	}
	return sent, failed, nil
}

// Replicate sends what target name lacks now (system:cluster:admin): the
// "Sync now" of a target. An administrator's sync runs inside pause
// windows too; the bandwidth limit holds.
func (s *Service) Replicate(ctx context.Context, name string) (int, error) {
	if err := s.require(ctx, core.ActionAdmin); err != nil {
		return 0, err
	}
	t, err := s.get(ctx, name)
	if err != nil {
		return 0, err
	}
	return s.replicate(core.WithPrincipal(ctx, tasks.SystemPrincipal()), t, time.Time{})
}

// replicate sends t's pending versions, repository by repository, in
// bundles of batch versions, and records the outcome on t. No bundle is
// started after stop (when not zero).
func (s *Service) replicate(ctx context.Context, t *Target, stop time.Time) (n int, err error) {
	// One sync of a target at a time, cluster-wide: "Sync now" and the
	// scheduled run would otherwise push the same versions twice.
	tag, err := s.opts.Pool.Exec(ctx, `UPDATE replication_targets SET running_until = now() + make_interval(secs => $2)
		WHERE id = $1 AND (running_until IS NULL OR running_until < now())`, t.ID, (runBudget + 5*time.Minute).Seconds())
	if err != nil {
		return 0, err
	}
	if tag.RowsAffected() == 0 {
		return 0, fmt.Errorf("replication target %q is being synced already: %w", t.Name, ErrBusy)
	}
	defer func() {
		if _, rerr := s.opts.Pool.Exec(context.WithoutCancel(ctx), `UPDATE replication_targets SET running_until = NULL WHERE id = $1`, t.ID); rerr != nil && err == nil {
			err = rerr
		}
	}()
	token, err := s.opts.Keyring.Reveal(secrets.ReplicationContext(t.ID), t.token)
	if err != nil {
		return 0, s.fail(ctx, t, fmt.Errorf("the token cannot be unsealed: %w", err))
	}
	client, err := s.client(t.URL)
	if err != nil {
		return 0, s.fail(ctx, t, err)
	}
	deadline := s.opts.Now().Add(runBudget)
	if !stop.IsZero() && stop.Before(deadline) {
		deadline = stop
	}
	var pace *pacer
	if t.MaxBytesPerSecond > 0 {
		pace = newPacer(t.MaxBytesPerSecond, time.Now)
	}
	rows, err := s.opts.Pool.Query(ctx, `SELECT id::text, name FROM repositories WHERE type = 'hosted' ORDER BY name`)
	if err != nil {
		return 0, err
	}
	type repo struct{ id, name string }
	var repos []repo
	for rows.Next() {
		var r repo
		if err := rows.Scan(&r.id, &r.name); err != nil {
			rows.Close()
			return 0, err
		}
		if matches(t.Repositories, r.name) {
			repos = append(repos, r)
		}
	}
	rows.Close()
	sent := 0
	for _, r := range repos {
		for s.opts.Now().Before(deadline) {
			ids, err := s.pending(ctx, t, r.id)
			if err != nil {
				return sent, err
			}
			if len(ids) == 0 {
				break
			}
			// The time before the bundle is read: a version changed while it
			// is on its way is sent again.
			var planned time.Time
			if err := s.opts.Pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&planned); err != nil {
				return sent, err
			}
			if err := s.push(ctx, client, t, token, r.name, ids, pace); err != nil {
				return sent, s.fail(ctx, t, fmt.Errorf("%s: %w", r.name, err))
			}
			if _, err := s.opts.Pool.Exec(ctx, `INSERT INTO replication_log (target_id, component_id, replicated_at)
				SELECT $1, unnest($2::uuid[]), $3 ON CONFLICT (target_id, component_id) DO UPDATE SET replicated_at = EXCLUDED.replicated_at`,
				t.ID, ids, planned); err != nil {
				return sent, err
			}
			sent += len(ids)
		}
	}
	_, err = s.opts.Pool.Exec(ctx, `UPDATE replication_targets SET failures = 0, last_error = NULL, retry_at = NULL, last_success_at = now()
		WHERE id = $1`, t.ID)
	return sent, err
}

// lacks is the SQL condition that the target ($target) lacks version c:
// never sent, or changed since it was sent (a moved tag, a file added to a
// SNAPSHOT); and not received from that target itself, so two servers
// replicating to each other do not send a version back and forth.
func lacks(target, targetURL string) string {
	return `NOT EXISTS (SELECT 1 FROM replication_log l WHERE l.target_id = ` + target + ` AND l.component_id = c.id
			AND (c.content_changed_at IS NULL OR l.replicated_at >= c.content_changed_at))
		AND split_part(coalesce(c.attributes->>'imported_from', ''), ' ', 1) <> ` + targetURL
}

// pending are up to batch versions of repository repoID the target lacks,
// oldest first.
func (s *Service) pending(ctx context.Context, t *Target, repoID string) ([]string, error) {
	rows, err := s.opts.Pool.Query(ctx, `SELECT c.id::text FROM components c
		WHERE c.repo_id = $2 AND NOT c.quarantined AND `+lacks("$1", "$4")+`
		ORDER BY c.created_at, c.id LIMIT $3`, t.ID, repoID, batch, t.URL)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// push streams a bundle of ids to the target's import endpoint.
func (s *Service) push(ctx context.Context, client *http.Client, t *Target, token, repo string, ids []string, pace *pacer) error {
	m, src, err := s.opts.Bundles.Plan(ctx, repo, bundle.Selection{ComponentIDs: ids})
	if err != nil {
		return err
	}
	pr, pw := io.Pipe()
	go func() {
		_, err := s.opts.Bundles.Export(ctx, pw, m, src)
		_ = pw.CloseWithError(err)
	}()
	var payload io.Reader = pr
	if pace != nil {
		payload = pace.reader(ctx, pr)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.URL+"/api/v1/repositories/"+url.PathEscape(repo)+"/bundle:import", payload)
	if err != nil {
		_ = pr.CloseWithError(err)
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := client.Do(req)
	_ = pr.Close()
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // without the URL
		}
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(body))
		if resp.StatusCode == http.StatusNotFound {
			msg = "the target has no repository " + repo + " (create it there, hosted, of the same format): " + msg
		}
		return fmt.Errorf("the target answered %d: %s", resp.StatusCode, msg)
	}
	return nil
}

// client is the outbound client for the target, without redirects.
func (s *Service) client(raw string) (*http.Client, error) {
	base, err := s.opts.Clients.ForUpstream(raw, core.UpstreamHTTP{}, nil)
	if err != nil {
		return nil, err
	}
	c := *base
	c.Timeout = 0 // bundles stream for as long as they take; the context bounds them
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c, nil
}

// fail records err on t with a growing backoff and returns it.
func (s *Service) fail(ctx context.Context, t *Target, err error) error {
	wait := min(time.Duration(1<<min(t.failures, 6))*time.Minute, maxBackoff)
	msg := err.Error()
	if len(msg) > 1000 {
		msg = msg[:1000]
	}
	if _, uerr := s.opts.Pool.Exec(ctx, `UPDATE replication_targets SET failures = failures + 1, last_error = $2, retry_at = $3 WHERE id = $1`,
		t.ID, msg, s.opts.Now().Add(wait)); uerr != nil {
		s.log.ErrorContext(ctx, "replication: recording a failure", "target", t.Name, "error", uerr)
	}
	s.log.WarnContext(ctx, "replication failed", "target", t.Name, "error", err, "retry_in", wait)
	return err
}
