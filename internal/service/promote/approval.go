package promote

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// Audit actions of four-eyes promotions.
const (
	AuditRequest = "component.promote_request"
	AuditApprove = "component.promote_approve"
	AuditReject  = "component.promote_reject"
)

// Statuses of a promotion request.
const (
	StatusPending  = "pending"
	StatusApproved = "approved"
	StatusRejected = "rejected"
	StatusFailed   = "failed"
)

// maxNote bounds a request's and a decision's note.
const maxNote = 1000

// ErrSameApprover refuses an approval by the person who asked for the
// promotion: four eyes need two people.
var ErrSameApprover = fmt.Errorf("a promotion is approved by someone other than who asked for it: %w", core.ErrForbidden)

// ErrNotAPerson refuses an approval by a service account: the second pair
// of eyes is a person's, not a token's.
var ErrNotAPerson = fmt.Errorf("a promotion is approved by a person, not a service account: %w", core.ErrForbidden)

// PendingRequest is a promotion waiting for, or done with, a second
// person's decision (schema PromotionRequest).
type PendingRequest struct {
	ID          string     `json:"id"`
	ComponentID string     `json:"component_id"`
	Namespace   string     `json:"namespace,omitempty"`
	Name        string     `json:"name"`
	Version     string     `json:"version"`
	Format      string     `json:"format"`
	From        string     `json:"from"`
	To          string     `json:"to"`
	Move        bool       `json:"move"`
	MaxSeverity string     `json:"max_severity,omitempty"`
	RequireScan bool       `json:"require_scan,omitempty"`
	Status      string     `json:"status"`
	Note        string     `json:"note,omitempty"`
	RequestedBy string     `json:"requested_by"`
	RequestedAt time.Time  `json:"requested_at"`
	DecidedBy   string     `json:"decided_by,omitempty"`
	DecidedAt   *time.Time `json:"decided_at,omitempty"`
	Decision    string     `json:"decision_note,omitempty"`
	Error       string     `json:"error,omitempty"`
	// ContentDigest fingerprints the version's files when it was asked for:
	// an approval of a version changed since fails.
	ContentDigest string `json:"content_digest,omitempty"`
	// PromotedAt is when an approved promotion finished copying (null until
	// then: the status turns approved when the copy starts).
	PromotedAt *time.Time `json:"promoted_at"`

	requestedByID string
}

const requestCols = `p.id::text, p.component_id::text, c.namespace, c.name, c.version, t.format, s.name, t.name, p.move,
	p.max_severity, p.require_scan, p.status, p.note, p.requested_by, p.requested_at, coalesce(p.decided_by, ''),
	p.decided_at, p.decision_note, p.error, p.content_digest, coalesce(p.requested_by_id::text, ''), p.promoted_at`

const requestFrom = ` FROM promotion_requests p
	JOIN components c ON c.id = p.component_id
	JOIN repositories s ON s.id = c.repo_id
	JOIN repositories t ON t.id = p.target_repo_id`

func scanRequest(row pgx.Row) (*PendingRequest, error) {
	var r PendingRequest
	err := row.Scan(&r.ID, &r.ComponentID, &r.Namespace, &r.Name, &r.Version, &r.Format, &r.From, &r.To, &r.Move,
		&r.MaxSeverity, &r.RequireScan, &r.Status, &r.Note, &r.RequestedBy, &r.RequestedAt, &r.DecidedBy,
		&r.DecidedAt, &r.Decision, &r.Error, &r.ContentDigest, &r.requestedByID, &r.PromotedAt)
	return &r, err
}

// request records a promotion into a repository with promotion_approval,
// after every check a promotion makes passed, and returns it. An open
// request for the same version and target is returned as it is.
func (s *Service) request(ctx context.Context, c *core.Component, src, dst *core.Repository, req Request, digest string) (*Result, error) {
	if s.opts.Pool == nil {
		return nil, fmt.Errorf("promotion approval is not available on this server: %w", core.ErrNotImplemented)
	}
	note := strings.TrimSpace(req.Note)
	if len(note) > maxNote {
		return nil, fmt.Errorf("note: at most %d characters: %w", maxNote, core.ErrInvalid)
	}
	p := core.PrincipalFrom(ctx)
	var byID *string
	if core.IsUUID(p.ID) {
		byID = &p.ID
	}
	var id string
	err := s.opts.Pool.QueryRow(ctx, `
INSERT INTO promotion_requests (component_id, target_repo_id, move, max_severity, require_scan, note, requested_by, requested_by_id, content_digest)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
ON CONFLICT (component_id, target_repo_id) WHERE status = 'pending' DO NOTHING
RETURNING id::text`, c.ID, dst.ID, req.Move, req.MaxSeverity, req.RequireScan, note, p.Name, byID, digest).Scan(&id)
	created := err == nil
	if errors.Is(err, pgx.ErrNoRows) {
		err = s.opts.Pool.QueryRow(ctx, `SELECT id::text FROM promotion_requests
WHERE component_id = $1 AND target_repo_id = $2 AND status = 'pending'`, c.ID, dst.ID).Scan(&id)
	}
	if err != nil {
		return nil, fmt.Errorf("record promotion request: %w", err)
	}
	pr, err := s.getRequest(ctx, id)
	if err != nil {
		return nil, err
	}
	if created {
		s.recordAs(ctx, AuditRequest, "component:"+src.Name+":"+coordinates(c), core.OutcomeSuccess,
			map[string]any{"to": dst.Name, "request_id": id, "move": req.Move})
		s.publish(ctx, core.EventPromotionRequested, dst.Name, pr)
	}
	return &Result{Component: c, From: src.Name, To: dst.Name, Pending: true, Request: pr}, nil
}

func (s *Service) getRequest(ctx context.Context, id string) (*PendingRequest, error) {
	if !core.IsUUID(id) {
		return nil, fmt.Errorf("promotion request %q: %w", id, core.ErrNotFound)
	}
	r, err := scanRequest(s.opts.Pool.QueryRow(ctx, `SELECT `+requestCols+requestFrom+` WHERE p.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("promotion request %q: %w", id, core.ErrNotFound)
	}
	return r, err
}

// RequestQuery filters Requests.
type RequestQuery struct {
	// Status: pending (default), approved, rejected, failed or all.
	Status string
	Limit  int
}

// Requests lists promotion requests into repositories the caller may read,
// newest first.
func (s *Service) Requests(ctx context.Context, q RequestQuery) ([]*PendingRequest, error) {
	if s.opts.Pool == nil {
		return nil, fmt.Errorf("promotion approval is not available on this server: %w", core.ErrNotImplemented)
	}
	switch q.Status {
	case "":
		q.Status = StatusPending
	case StatusPending, StatusApproved, StatusRejected, StatusFailed, "all":
	default:
		return nil, fmt.Errorf("status %q: want pending, approved, rejected, failed or all: %w", q.Status, core.ErrInvalid)
	}
	switch {
	case q.Limit <= 0:
		q.Limit = 100
	case q.Limit > 500:
		q.Limit = 500 // the most a page holds; more was silently cut to 100
	}
	rows, err := s.opts.Pool.Query(ctx, `SELECT `+requestCols+requestFrom+`
WHERE ($1 = 'all' OR p.status = $1) ORDER BY p.requested_at DESC LIMIT 2000`, q.Status)
	if err != nil {
		return nil, fmt.Errorf("promotion requests: %w", err)
	}
	all, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (*PendingRequest, error) { return scanRequest(r) })
	if err != nil {
		return nil, fmt.Errorf("promotion requests: %w", err)
	}
	p := core.PrincipalFrom(ctx)
	out := []*PendingRequest{}
	for _, r := range all {
		if len(out) == q.Limit {
			break
		}
		if s.opts.AuthZ.Authorize(ctx, p, core.ActionRead, core.RepoResource(r.To)) == nil {
			out = append(out, r)
		}
	}
	return out, nil
}

// Approve carries out a pending promotion as the caller, who must not be
// who asked for it and needs what a promotion needs (read on the source,
// write on the target, delete on the source to move). Every check runs
// again: a version that picked up a critical finding since it was asked
// for fails, and the request is marked failed with the reason.
func (s *Service) Approve(ctx context.Context, id, note string) (*Result, error) {
	pr, err := s.decidable(ctx, id, note)
	if err != nil {
		return nil, err
	}
	p := core.PrincipalFrom(ctx)
	if p.Name == pr.RequestedBy || (pr.requestedByID != "" && p.ID == pr.requestedByID) {
		s.recordAs(ctx, AuditApprove, "promotion:"+id, core.OutcomeDenied, map[string]any{"error": "same person"})
		return nil, ErrSameApprover
	}
	if p.Kind != core.PrincipalUser {
		s.recordAs(ctx, AuditApprove, "promotion:"+id, core.OutcomeDenied, map[string]any{"error": "not a person"})
		return nil, ErrNotAPerson
	}
	// Claim the request first, so two approvers cannot both carry it out.
	tag, err := s.opts.Pool.Exec(ctx, `UPDATE promotion_requests SET status = 'approved', decided_by = $2, decided_at = now(),
	decision_note = $3 WHERE id = $1 AND status = 'pending'`, id, core.PrincipalFrom(ctx).Name, strings.TrimSpace(note))
	if err != nil {
		return nil, fmt.Errorf("approve promotion: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil, fmt.Errorf("promotion request %s is no longer pending: %w", id, core.ErrAlreadyExists)
	}
	res, err := s.promote(ctx, Request{ComponentID: pr.ComponentID, Repository: pr.To, Move: pr.Move,
		MaxSeverity: pr.MaxSeverity, RequireScan: pr.RequireScan, pin: pr.ContentDigest}, true)
	if err != nil {
		_, _ = s.opts.Pool.Exec(context.WithoutCancel(ctx), `UPDATE promotion_requests SET status = 'failed', error = $2 WHERE id = $1`,
			id, core.Message(err))
		s.recordAs(ctx, AuditApprove, "promotion:"+id, core.OutcomeError, map[string]any{"error": core.Message(err)})
		return nil, err
	}
	if _, err := s.opts.Pool.Exec(context.WithoutCancel(ctx), `UPDATE promotion_requests SET promoted_at = now() WHERE id = $1`, id); err != nil {
		return nil, fmt.Errorf("approve promotion: record the copy: %w", err)
	}
	s.recordAs(ctx, AuditApprove, "promotion:"+id, core.OutcomeSuccess, map[string]any{"to": pr.To, "requested_by": pr.RequestedBy})
	if res.Request, err = s.getRequest(ctx, id); err != nil {
		return nil, err
	}
	s.publish(ctx, core.EventPromotionDecided, pr.To, res.Request)
	return res, nil
}

// Reject closes a pending request without promoting. The caller needs
// write on the target; who asked for it may withdraw it.
func (s *Service) Reject(ctx context.Context, id, note string) (*PendingRequest, error) {
	if _, err := s.decidable(ctx, id, note); err != nil {
		return nil, err
	}
	tag, err := s.opts.Pool.Exec(ctx, `UPDATE promotion_requests SET status = 'rejected', decided_by = $2, decided_at = now(),
	decision_note = $3 WHERE id = $1 AND status = 'pending'`, id, core.PrincipalFrom(ctx).Name, strings.TrimSpace(note))
	if err != nil {
		return nil, fmt.Errorf("reject promotion: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil, fmt.Errorf("promotion request %s is no longer pending: %w", id, core.ErrAlreadyExists)
	}
	pr, err := s.getRequest(ctx, id)
	if err != nil {
		return nil, err
	}
	s.recordAs(ctx, AuditReject, "promotion:"+id, core.OutcomeSuccess, map[string]any{"to": pr.To, "requested_by": pr.RequestedBy})
	s.publish(ctx, core.EventPromotionDecided, pr.To, pr)
	return pr, nil
}

// decidable loads a pending request the caller may decide on: write on its
// target.
func (s *Service) decidable(ctx context.Context, id, note string) (*PendingRequest, error) {
	if s.opts.Pool == nil {
		return nil, fmt.Errorf("promotion approval is not available on this server: %w", core.ErrNotImplemented)
	}
	if len(strings.TrimSpace(note)) > maxNote {
		return nil, fmt.Errorf("note: at most %d characters: %w", maxNote, core.ErrInvalid)
	}
	pr, err := s.getRequest(ctx, id)
	if err != nil {
		return nil, err
	}
	p := core.PrincipalFrom(ctx)
	if err := s.opts.AuthZ.Authorize(ctx, p, core.ActionRead, core.RepoResource(pr.To)); err != nil {
		return nil, fmt.Errorf("promotion request %q: %w", id, core.ErrNotFound)
	}
	if err := s.opts.AuthZ.Authorize(ctx, p, core.ActionWrite, core.RepoResource(pr.To)); err != nil {
		return nil, err
	}
	if pr.Status != StatusPending {
		return nil, fmt.Errorf("promotion request %s is %s: %w", id, pr.Status, core.ErrAlreadyExists)
	}
	return pr, nil
}

func (s *Service) recordAs(ctx context.Context, action, target, outcome string, details map[string]any) {
	if s.opts.Audit == nil {
		return
	}
	if err := s.opts.Audit.Record(ctx, core.AuditEvent{Action: action, Target: target, Outcome: outcome, Details: details}); err != nil {
		s.log.ErrorContext(ctx, "promote: audit record failed", "error", err)
	}
}

// publish announces a request or a decision: Subject is the version
// (namespace/name@version), Data the request.
func (s *Service) publish(ctx context.Context, typ, repo string, pr *PendingRequest) {
	data, _ := jsonMarshal(pr)
	subject := pr.Name + "@" + pr.Version
	if pr.Namespace != "" {
		subject = pr.Namespace + "/" + subject
	}
	e := core.Event{Type: typ, At: time.Now().UTC(), Actor: core.PrincipalFrom(ctx).Name, Repository: repo, Subject: subject, Data: data}
	if s.opts.Events != nil {
		if err := s.opts.Events.Publish(ctx, e); err != nil {
			s.log.WarnContext(ctx, "promote: publish event", "type", typ, "error", err)
		}
	}
	if s.opts.Notifier != nil {
		s.opts.Notifier.Notify(ctx, e)
	}
}
