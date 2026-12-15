// Package promote copies a component version from one repository to
// another hosted repository of the same format: artifact promotion
// (dev → staging → prod) without rebuilding or re-uploading.
//
// Blobs are content-addressed, so when both repositories use the same blob
// store a promotion copies no bytes: the target gets new component and
// asset rows that reference the same blobs. Between stores the bytes are
// streamed once and their digest checked. A format whose version spans
// more than the component's own assets (Docker manifests and layers) or
// keeps package-level metadata (npm dist-tags, maven-metadata.xml)
// implements core.Promoter.
//
// A quarantined version is never promoted. With MaxSeverity set, a version
// with open findings of that severity or worse is refused too: the
// promotion gate of a release pipeline.
package promote

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ismoilovdevml/hangar/internal/core"
)

var jsonMarshal = json.Marshal

// AuditPromote is the audit action of a promotion.
const AuditPromote = "component.promote"

// Severities in increasing order.
var severityRank = map[string]int{"unknown": 0, "low": 1, "medium": 2, "high": 3, "critical": 4}

// Findings counts a component's open findings by severity (the scanning
// store).
type Findings interface {
	OpenSeverities(ctx context.Context, componentID string) (map[string]int, error)
}

// Scans is a Findings that also knows whether a version was scanned, for
// Request.RequireScan.
type Scans interface {
	Scanned(ctx context.Context, componentID string) (bool, error)
}

// Options are the services the promoter uses.
type Options struct {
	Repos      core.RepositoryService
	Components core.ComponentService
	Blobs      core.BlobStores
	AuthZ      core.AuthZ
	Audit      core.AuditLog
	// Formats returns the format of a repository, for core.Promoter.
	Formats func(name string) (core.Format, bool)
	// Deps are handed to core.Promoter implementations.
	Deps core.Deps
	// Findings serves the severity gate; nil refuses requests that ask for it.
	Findings Findings
	// Licenses checks the target's license policy before anything is
	// copied (licensepolicy.Service); nil leaves it to the policy's job.
	Licenses Licenses
	// Pool holds four-eyes promotion requests (hosted.promotion_approval);
	// nil refuses promotions into such repositories.
	Pool *pgxpool.Pool
	// Events receives promotion.requested and promotion.decided.
	Events core.EventBus
	// Notifier, when set, also receives them (outgoing webhooks: Slack,
	// Teams, Telegram...).
	Notifier interface {
		Notify(ctx context.Context, e core.Event)
	}
	Logger *slog.Logger
}

// Licenses tells whether a repository's license policy refuses a version.
type Licenses interface {
	Refusal(ctx context.Context, dst, src *core.Repository, c *core.Component) (string, error)
}

// Service promotes component versions.
type Service struct {
	opts Options
	log  *slog.Logger
}

// New returns a promoter.
func New(o Options) *Service {
	log := o.Logger
	if log == nil {
		log = slog.Default()
	}
	return &Service{opts: o, log: log}
}

// Request is one promotion.
type Request struct {
	ComponentID string `json:"-"`
	// Repository is the target: a hosted repository of the same format.
	Repository string `json:"repository"`
	// Move deletes the version from its source after the copy.
	Move bool `json:"move"`
	// MaxSeverity refuses a version with open findings of this severity or
	// worse (low, medium, high, critical). Empty: no gate.
	MaxSeverity string `json:"max_severity,omitempty"`
	// RequireScan, with MaxSeverity, also refuses a version no scan has
	// looked at yet: no findings is not the same as clean. Off by default,
	// as a server without the image scanner never scans images.
	RequireScan bool `json:"require_scan,omitempty"`
	// Note explains a promotion that needs approval, for the approver.
	Note string `json:"note,omitempty"`

	// pin, on an approval, is the content digest the request recorded.
	pin string
}

// Result describes a promotion.
type Result struct {
	Component *core.Component `json:"component"`
	From      string          `json:"from"`
	To        string          `json:"to"`
	Assets    int             `json:"assets"`
	// BytesCopied is what crossed between blob stores: 0 within one store.
	BytesCopied int64 `json:"bytes_copied"`
	Moved       bool  `json:"moved"`
	// Pending: the target needs a second person's approval; nothing was
	// copied yet and Request is the request waiting for it.
	Pending bool            `json:"pending,omitempty"`
	Request *PendingRequest `json:"request,omitempty"`
}

// Promote copies the version req.ComponentID to req.Repository. The caller
// needs read on the source, write on the target, and delete on the source
// to move. Into a repository with hosted.promotion_approval it records a
// request instead, once every check passed, and returns it as Pending.
func (s *Service) Promote(ctx context.Context, req Request) (*Result, error) {
	return s.promote(ctx, req, false)
}

func (s *Service) promote(ctx context.Context, req Request, approved bool) (*Result, error) {
	c, err := s.opts.Components.GetComponentByID(ctx, req.ComponentID)
	if err != nil {
		return nil, err
	}
	src, err := s.opts.Repos.GetByID(ctx, c.RepositoryID)
	if err != nil {
		return nil, err
	}
	target := fmt.Sprintf("%s:%s", src.Name, coordinates(c))
	fail := func(err error) (*Result, error) {
		outcome := core.OutcomeError
		if errors.Is(err, core.ErrForbidden) || errors.Is(err, core.ErrUnauthenticated) || errors.Is(err, core.ErrQuarantined) {
			outcome = core.OutcomeDenied
		}
		s.record(ctx, target, outcome, map[string]any{"to": req.Repository, "error": core.Message(err)})
		return nil, err
	}
	p := core.PrincipalFrom(ctx)
	if err := s.opts.AuthZ.Authorize(ctx, p, core.ActionRead, core.RepoResource(src.Name)); err != nil {
		return fail(err)
	}
	// Write on the target first: its format and type are not told to a
	// caller who may not write there.
	if err := s.opts.AuthZ.Authorize(ctx, p, core.ActionWrite, core.RepoResource(req.Repository)); err != nil {
		return fail(err)
	}
	dst, err := s.opts.Repos.Get(ctx, req.Repository)
	if err != nil {
		return fail(err)
	}
	switch {
	case dst.ID == src.ID:
		return fail(fmt.Errorf("%s is already in %s: %w", coordinates(c), dst.Name, core.ErrInvalid))
	case dst.Format != src.Format:
		return fail(fmt.Errorf("%s is a %s repository, %s holds %s packages: %w", dst.Name, dst.Format, src.Name, src.Format, core.ErrInvalid))
	case dst.Type != core.RepoHosted:
		return fail(fmt.Errorf("promote into a hosted repository; %s is a %s repository: %w", dst.Name, dst.Type, core.ErrInvalid))
	case c.Quarantined:
		return fail(fmt.Errorf("%s is quarantined: %w", coordinates(c), core.ErrQuarantined))
	}
	if req.Move {
		if err := s.opts.AuthZ.Authorize(ctx, p, core.ActionDelete, core.RepoResource(src.Name)); err != nil {
			return fail(err)
		}
	}
	if req.RequireScan && req.MaxSeverity == "" {
		return fail(fmt.Errorf("require_scan applies with max_severity: %w", core.ErrInvalid))
	}
	if err := s.gate(ctx, c, req.MaxSeverity, req.RequireScan); err != nil {
		return fail(err)
	}
	if s.opts.Licenses != nil {
		reason, err := s.opts.Licenses.Refusal(ctx, dst, src, c)
		if err != nil {
			return fail(err)
		}
		if reason != "" {
			return fail(fmt.Errorf("the license policy of %s refuses %s: %s: %w", dst.Name, coordinates(c), reason, core.ErrQuarantined))
		}
	}

	own, err := s.assets(ctx, src, c.ID)
	if err != nil {
		return fail(err)
	}
	if !approved && dst.Config.Hosted != nil && dst.Config.Hosted.PromotionApproval {
		res, err := s.request(ctx, c, src, dst, req, contentDigest(own))
		if err != nil {
			return fail(err)
		}
		return res, nil
	}
	if approved && req.pin != "" && contentDigest(own) != req.pin {
		return fail(fmt.Errorf("%s changed in %s since the promotion was asked for; ask again: %w", coordinates(c), src.Name, core.ErrInvalid))
	}
	ctx = core.WithPromotion(ctx)
	var extra []*core.Asset
	promoter, _ := s.promoter(src.Format)
	if promoter != nil {
		if extra, err = promoter.PromotionAssets(ctx, s.opts.Deps, src, c); err != nil {
			return fail(err)
		}
	}
	copied, err := s.copyBlobs(ctx, src, dst, append(append([]*core.Asset{}, own...), extra...))
	if err != nil {
		return fail(err)
	}
	attrs := maps.Clone(c.Attributes)
	if attrs == nil {
		attrs = map[string]any{}
	}
	attrs["promoted_from"] = src.Name
	// One transaction: the version and what it needs (an image's layers and
	// manifests) land together or not at all.
	comp, _, err := s.opts.Components.Publish(ctx, dst, core.PublishRequest{
		Component: &core.Component{Namespace: c.Namespace, Name: c.Name, Version: c.Version, Attributes: attrs},
		Assets:    clone(own),
		Loose:     clone(extra),
	})
	if err != nil {
		return fail(err)
	}
	if promoter != nil {
		if err := promoter.Promoted(ctx, s.opts.Deps, dst, comp); err != nil {
			return fail(fmt.Errorf("copied to %s, but updating its metadata failed: %w", dst.Name, err))
		}
	}
	if req.Move {
		if err := s.opts.Components.DeleteComponent(ctx, src, c.ID); err != nil {
			return fail(fmt.Errorf("copied to %s, but removing it from %s failed: %w", dst.Name, src.Name, err))
		}
	}
	s.record(ctx, target, core.OutcomeSuccess, map[string]any{
		"to": dst.Name, "assets": len(own) + len(extra), "bytes_copied": copied, "move": req.Move, "max_severity": req.MaxSeverity, "require_scan": req.RequireScan,
	})
	return &Result{Component: comp, From: src.Name, To: dst.Name, Assets: len(own) + len(extra), BytesCopied: copied, Moved: req.Move}, nil
}

// gate refuses a version with open findings at or above max.
func (s *Service) gate(ctx context.Context, c *core.Component, max string, requireScan bool) error {
	if max == "" {
		return nil
	}
	limit, ok := severityRank[max]
	if !ok || max == "unknown" {
		return fmt.Errorf("max_severity %q: use low, medium, high or critical: %w", max, core.ErrInvalid)
	}
	if s.opts.Findings == nil {
		return fmt.Errorf("the severity gate needs vulnerability scanning, which this server does not run: %w", core.ErrInvalid)
	}
	if sc, ok := s.opts.Findings.(Scans); ok && requireScan {
		scanned, err := sc.Scanned(ctx, c.ID)
		if err != nil {
			return err
		}
		if !scanned {
			return fmt.Errorf("%s has not been scanned yet (require_scan): %w", coordinates(c), core.ErrForbidden)
		}
	}
	counts, err := s.opts.Findings.OpenSeverities(ctx, c.ID)
	if err != nil {
		return err
	}
	for sev, n := range counts {
		if n > 0 && severityRank[sev] >= limit {
			return fmt.Errorf("%s has %d open %s finding(s), at or above %s: %w", coordinates(c), n, sev, max, core.ErrForbidden)
		}
	}
	return nil
}

func (s *Service) promoter(format string) (core.Promoter, bool) {
	if s.opts.Formats == nil {
		return nil, false
	}
	f, ok := s.opts.Formats(format)
	if !ok {
		return nil, false
	}
	p, ok := f.(core.Promoter)
	return p, ok
}

// assets lists a component's assets.
func (s *Service) assets(ctx context.Context, repo *core.Repository, componentID string) ([]*core.Asset, error) {
	var out []*core.Asset
	cursor := ""
	for {
		page, err := s.opts.Components.ListAssets(ctx, core.AssetQuery{RepositoryID: repo.ID, ComponentID: componentID, Limit: core.MaxPageSize, Cursor: cursor})
		if err != nil {
			return nil, err
		}
		out = append(out, page.Items...)
		if page.NextCursor == "" {
			return out, nil
		}
		cursor = page.NextCursor
	}
}

// copyBlobs makes every blob of assets present in dst's store, streaming
// the ones it lacks from src's store. It returns the bytes copied.
func (s *Service) copyBlobs(ctx context.Context, src, dst *core.Repository, assets []*core.Asset) (int64, error) {
	srcBS, err := s.opts.Blobs.ForRepository(ctx, src)
	if err != nil {
		return 0, err
	}
	dstBS, err := s.opts.Blobs.ForRepository(ctx, dst)
	if err != nil {
		return 0, err
	}
	var need int64
	for _, a := range assets {
		need += a.Size
	}
	if err := core.CheckQuota(ctx, s.opts.Components, dst, need); err != nil {
		return 0, err
	}
	var copied int64
	seen := map[core.Digest]bool{}
	for _, a := range assets {
		d := a.BlobDigest
		if seen[d] {
			continue
		}
		seen[d] = true
		if _, err := dstBS.Stat(ctx, d); err == nil {
			continue // already there: the same store, or an earlier copy
		} else if !errors.Is(err, core.ErrNotFound) {
			return copied, err
		}
		rc, err := srcBS.Get(ctx, d)
		if err != nil {
			return copied, fmt.Errorf("blob %s of %s in %s: %w", d, a.Path, src.Name, err)
		}
		got, n, err := dstBS.Put(ctx, rc)
		_ = rc.Close()
		if err != nil {
			return copied, fmt.Errorf("copy blob %s to %s: %w", d, dst.Name, err)
		}
		if got != d {
			return copied, fmt.Errorf("blob %s of %s read back as %s: %w", d, a.Path, got, core.ErrDigestMismatch)
		}
		copied += n
	}
	return copied, nil
}

// clone copies the stored facts of assets into new assets for a publish.
func clone(in []*core.Asset) []*core.Asset {
	out := make([]*core.Asset, 0, len(in))
	for _, a := range in {
		out = append(out, &core.Asset{
			Path: a.Path, Kind: a.Kind, BlobDigest: a.BlobDigest, ContentType: a.ContentType, Size: a.Size,
			Checksums: maps.Clone(a.Checksums), Attributes: maps.Clone(a.Attributes),
		})
	}
	return out
}

func coordinates(c *core.Component) string {
	n := c.Name
	if c.Namespace != "" {
		n = c.Namespace + "/" + c.Name
	}
	if c.Version != "" {
		n += "@" + c.Version
	}
	return n
}

func (s *Service) record(ctx context.Context, target, outcome string, details map[string]any) {
	if s.opts.Audit == nil {
		return
	}
	if err := s.opts.Audit.Record(ctx, core.AuditEvent{Action: AuditPromote, Target: "component:" + target, Outcome: outcome, Details: details}); err != nil {
		s.log.ErrorContext(ctx, "promote: audit record failed", "error", err)
	}
}

// contentDigest fingerprints a version's files: their paths and blobs.
func contentDigest(assets []*core.Asset) string {
	lines := make([]string, 0, len(assets))
	for _, a := range assets {
		lines = append(lines, a.Path+"\x00"+string(a.BlobDigest))
	}
	slices.Sort(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return "sha256:" + hex.EncodeToString(sum[:])
}
