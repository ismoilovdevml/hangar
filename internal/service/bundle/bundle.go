// Package bundle moves package versions between Hangar servers that cannot
// reach each other: an export writes versions of one repository, with
// everything they need, to a gzip-compressed tar file; an import publishes
// them into a hosted repository of the same format on another server. The
// air-gapped site gets exactly the bytes the connected one fetched or
// built, and every blob is checked against its sha256 on the way in.
//
// Layout of a bundle:
//
//	hangar-bundle.json        the manifest (first entry): format, versions, their files
//	blobs/sha256/<hex>        one entry per blob, named by its digest
//
// A version's files are its own assets plus what its format adds
// (core.Promoter: Docker manifests, layers, signatures). Quarantined
// versions are not exported.
package bundle

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"strings"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/service/licensepolicy"
)

// ManifestName is the first entry of a bundle.
const ManifestName = "hangar-bundle.json"

// Version is the bundle layout version.
const Version = 1

// MaxComponents bounds one bundle.
const MaxComponents = 10000

// The files a bundle may carry, and the size of each (a model weight file
// is the largest content a repository holds).
const (
	maxBlobs     = 16 * MaxComponents
	maxBlobBytes = 1 << 40
)

// maxManifest bounds the manifest an import reads.
const maxManifest = 64 << 20

// Audit actions.
const (
	AuditExport = "bundle.export"
	AuditImport = "bundle.import"
)

// Manifest describes a bundle.
type Manifest struct {
	Version    int         `json:"version"`
	Format     string      `json:"format"`
	Repository string      `json:"repository"`
	Source     string      `json:"source,omitempty"`
	CreatedAt  time.Time   `json:"created_at"`
	Components []Component `json:"components"`
	Blobs      []Blob      `json:"blobs"`
}

// Component is one version with its files.
type Component struct {
	Namespace  string         `json:"namespace,omitempty"`
	Name       string         `json:"name"`
	Version    string         `json:"version,omitempty"`
	Attributes map[string]any `json:"attributes,omitempty"`
	Assets     []Asset        `json:"assets"`
	// Extra are files the format needs besides the version's own (Docker
	// manifests and layers), published without a component.
	Extra []Asset `json:"extra,omitempty"`
}

// Asset is one stored file.
type Asset struct {
	Path        string            `json:"path"`
	Kind        core.AssetKind    `json:"kind"`
	BlobDigest  core.Digest       `json:"blob_digest"`
	ContentType string            `json:"content_type,omitempty"`
	Size        int64             `json:"size"`
	Checksums   map[string]string `json:"checksums,omitempty"`
	Attributes  map[string]any    `json:"attributes,omitempty"`
}

// Blob is one blob of the bundle.
type Blob struct {
	Digest core.Digest `json:"digest"`
	Size   int64       `json:"size"`
}

// Options are the services bundles use.
type Options struct {
	Repos      core.RepositoryService
	Components core.ComponentService
	Blobs      core.BlobStores
	AuthZ      core.AuthZ
	Audit      core.AuditLog
	Formats    func(name string) (core.Format, bool)
	Deps       core.Deps
	// Instance names the exporting server in manifests.
	Instance string
	// Licenses checks each imported version against the target's license
	// policy before Import returns (nil: the policy's job does, later).
	Licenses LicenseEnforcer
	Logger   *slog.Logger
}

// LicenseEnforcer quarantines a version its repository's license policy
// refuses (licensepolicy.Service).
type LicenseEnforcer interface {
	Enforce(ctx context.Context, repo *core.Repository, c *core.Component) (*licensepolicy.Decision, error)
}

// Service exports and imports bundles.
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

// Selection picks the versions of a repository to export: ComponentIDs, or
// every version when it is empty.
type Selection struct {
	ComponentIDs []string `json:"components,omitempty"`
}

// ExportResult summarises an export.
type ExportResult struct {
	Components int   `json:"components"`
	Blobs      int   `json:"blobs"`
	Bytes      int64 `json:"bytes"`
}

// Plan reads what an export of repository writes, checking that the caller
// may read it. Export writes the plan.
func (s *Service) Plan(ctx context.Context, repository string, sel Selection) (*Manifest, *core.Repository, error) {
	repo, err := s.opts.Repos.Get(ctx, repository)
	if err != nil {
		return nil, nil, err
	}
	if err := s.opts.AuthZ.Authorize(ctx, core.PrincipalFrom(ctx), core.ActionRead, core.RepoResource(repo.Name)); err != nil {
		return nil, nil, err
	}
	if repo.Type == core.RepoGroup {
		return nil, nil, fmt.Errorf("export from a hosted or proxy repository; %s is a group: %w", repo.Name, core.ErrInvalid)
	}
	comps, err := s.selected(ctx, repo, sel)
	if err != nil {
		return nil, nil, err
	}
	m := &Manifest{Version: Version, Format: repo.Format, Repository: repo.Name, Source: s.opts.Instance, CreatedAt: time.Now().UTC()}
	promoter := s.promoter(repo.Format)
	blobs := map[core.Digest]int64{}
	var order []core.Digest
	note := func(as []*core.Asset) []Asset {
		out := make([]Asset, 0, len(as))
		for _, a := range as {
			out = append(out, Asset{Path: a.Path, Kind: a.Kind, BlobDigest: a.BlobDigest, ContentType: a.ContentType, Size: a.Size,
				Checksums: maps.Clone(a.Checksums), Attributes: maps.Clone(a.Attributes)})
			if _, ok := blobs[a.BlobDigest]; !ok {
				blobs[a.BlobDigest] = a.Size
				order = append(order, a.BlobDigest)
			}
		}
		return out
	}
	for _, c := range comps {
		if c.Quarantined {
			continue
		}
		own, err := s.assets(ctx, repo, c.ID)
		if err != nil {
			return nil, nil, err
		}
		var extra []*core.Asset
		if promoter != nil {
			if extra, err = promoter.PromotionAssets(ctx, s.opts.Deps, repo, c); err != nil {
				return nil, nil, fmt.Errorf("%s: %w", coordinates(c.Namespace, c.Name, c.Version), err)
			}
		}
		m.Components = append(m.Components, Component{Namespace: c.Namespace, Name: c.Name, Version: c.Version,
			Attributes: maps.Clone(c.Attributes), Assets: note(own), Extra: note(extra)})
	}
	for _, d := range order {
		m.Blobs = append(m.Blobs, Blob{Digest: d, Size: blobs[d]})
	}
	return m, repo, nil
}

// Export writes the bundle of plan m (from Plan) to w.
func (s *Service) Export(ctx context.Context, w io.Writer, m *Manifest, repo *core.Repository) (*ExportResult, error) {
	bs, err := s.opts.Blobs.ForRepository(ctx, repo)
	if err != nil {
		return nil, err
	}
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	head, _ := json.MarshalIndent(m, "", "  ")
	if err := writeEntry(tw, ManifestName, int64(len(head)), strings.NewReader(string(head))); err != nil {
		return nil, err
	}
	res := &ExportResult{Components: len(m.Components), Blobs: len(m.Blobs)}
	for _, b := range m.Blobs {
		info, err := bs.Stat(ctx, b.Digest)
		if err != nil {
			return res, fmt.Errorf("blob %s: %w", b.Digest, err)
		}
		rc, err := bs.Get(ctx, b.Digest)
		if err != nil {
			return res, fmt.Errorf("blob %s: %w", b.Digest, err)
		}
		err = writeEntry(tw, blobName(b.Digest), info.Size, rc)
		_ = rc.Close()
		if err != nil {
			return res, err
		}
		res.Bytes += info.Size
	}
	if err := tw.Close(); err != nil {
		return res, err
	}
	if err := gz.Close(); err != nil {
		return res, err
	}
	s.record(ctx, AuditExport, "repo:"+repo.Name, map[string]any{"components": res.Components, "blobs": res.Blobs, "bytes": res.Bytes})
	return res, nil
}

// ImportResult summarises an import.
type ImportResult struct {
	Repository string `json:"repository"`
	Components int    `json:"components"`
	Blobs      int    `json:"blobs"`
	Bytes      int64  `json:"bytes"`
	// Quarantined counts imported versions the license policy refused.
	Quarantined int `json:"quarantined,omitempty"`
}

// Import publishes the versions of the bundle read from r into the hosted
// repository named target, which must have the bundle's format. The caller
// needs write on it.
func (s *Service) Import(ctx context.Context, r io.Reader, target string) (*ImportResult, error) {
	repo, err := s.opts.Repos.Get(ctx, target)
	if err != nil {
		return nil, err
	}
	if err := s.opts.AuthZ.Authorize(ctx, core.PrincipalFrom(ctx), core.ActionWrite, core.RepoResource(repo.Name)); err != nil {
		return nil, err
	}
	if repo.Type != core.RepoHosted {
		return nil, fmt.Errorf("import into a hosted repository; %s is a %s repository: %w", repo.Name, repo.Type, core.ErrInvalid)
	}
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("not a bundle (gzip): %w: %w", err, core.ErrInvalid)
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	hdr, err := tr.Next()
	if err != nil || hdr.Name != ManifestName {
		return nil, fmt.Errorf("not a bundle: the first entry must be %s: %w", ManifestName, core.ErrInvalid)
	}
	// Reading past a padded manifest would inflate all of it: refuse first.
	if hdr.Size > maxManifest {
		return nil, fmt.Errorf("bundle manifest of %d bytes, more than %d: %w", hdr.Size, maxManifest, core.ErrInvalid)
	}
	var m Manifest
	if err := json.NewDecoder(io.LimitReader(tr, maxManifest)).Decode(&m); err != nil {
		return nil, fmt.Errorf("bundle manifest: %w: %w", err, core.ErrInvalid)
	}
	switch {
	case m.Version != Version:
		return nil, fmt.Errorf("bundle version %d; this server reads version %d: %w", m.Version, Version, core.ErrInvalid)
	case m.Format != repo.Format:
		return nil, fmt.Errorf("the bundle holds %s packages; %s is a %s repository: %w", m.Format, repo.Name, repo.Format, core.ErrInvalid)
	case len(m.Components) > MaxComponents:
		return nil, fmt.Errorf("the bundle holds %d versions, more than %d: %w", len(m.Components), MaxComponents, core.ErrInvalid)
	case len(m.Blobs) > maxBlobs:
		return nil, fmt.Errorf("the bundle holds %d files, more than %d: %w", len(m.Blobs), maxBlobs, core.ErrInvalid)
	}
	want := map[core.Digest]int64{} // declared size
	var total int64
	for _, b := range m.Blobs {
		if b.Size < 0 || b.Size > maxBlobBytes {
			return nil, fmt.Errorf("bundle file %s: size %d: %w", b.Digest, b.Size, core.ErrInvalid)
		}
		want[b.Digest] = b.Size
		total += b.Size
	}
	// Nothing is stored when the bundle would not fit the repository's quota.
	if err := core.CheckQuota(ctx, s.opts.Components, repo, total); err != nil {
		return nil, err
	}
	bs, err := s.opts.Blobs.ForRepository(ctx, repo)
	if err != nil {
		return nil, err
	}
	res := &ImportResult{Repository: repo.Name}
	have := map[core.Digest]bool{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return res, fmt.Errorf("read the bundle: %w: %w", err, core.ErrInvalid)
		}
		d, ok := digestOf(hdr.Name)
		size, listed := want[d]
		if !ok || !listed || hdr.Typeflag != tar.TypeReg || have[d] {
			return res, fmt.Errorf("unexpected bundle entry %q (not listed, or twice): %w", hdr.Name, core.ErrInvalid)
		}
		if hdr.Size != size {
			return res, fmt.Errorf("bundle entry %q has %d bytes, the manifest lists %d: %w", hdr.Name, hdr.Size, size, core.ErrInvalid)
		}
		got, n, err := bs.Put(ctx, tr)
		if err != nil {
			return res, fmt.Errorf("store blob %s: %w", d, err)
		}
		if got != d {
			return res, fmt.Errorf("blob %s in the bundle has digest %s: %w", d, got, core.ErrDigestMismatch)
		}
		have[d] = true
		res.Blobs++
		res.Bytes += n
	}
	promoter := s.promoter(repo.Format)
	for _, c := range m.Components {
		for _, a := range append(append([]Asset{}, c.Assets...), c.Extra...) {
			// Only content the bundle carries: the blob store is shared by
			// repositories, and a digest alone must not copy another
			// repository's file.
			if !have[a.BlobDigest] {
				return res, fmt.Errorf("%s: blob %s of %s is missing from the bundle: %w", coordinates(c.Namespace, c.Name, c.Version), a.BlobDigest, a.Path, core.ErrInvalid)
			}
		}
		attrs := maps.Clone(c.Attributes)
		if attrs == nil {
			attrs = map[string]any{}
		}
		delete(attrs, "quarantine_reason")
		delete(attrs, "quarantine_source")
		attrs["imported_from"] = strings.TrimSpace(m.Source + " " + m.Repository)
		comp, _, err := s.opts.Components.Publish(ctx, repo, core.PublishRequest{
			Component: &core.Component{Namespace: c.Namespace, Name: c.Name, Version: c.Version, Attributes: attrs},
			Assets:    assets(c.Assets),
			Loose:     assets(c.Extra), // in the same transaction
		})
		if err != nil {
			return res, fmt.Errorf("%s: %w", coordinates(c.Namespace, c.Name, c.Version), err)
		}
		if s.opts.Licenses != nil && comp != nil && repo.Config.LicensePolicy.Active() {
			d, err := s.opts.Licenses.Enforce(ctx, repo, comp)
			if err != nil {
				return res, fmt.Errorf("%s: imported, but the license check failed: %w", coordinates(c.Namespace, c.Name, c.Version), err)
			}
			if d.Reason != "" {
				res.Quarantined++
			}
		}
		if promoter != nil && comp != nil {
			if err := promoter.Promoted(ctx, s.opts.Deps, repo, comp); err != nil {
				return res, fmt.Errorf("%s: imported, but updating the repository metadata failed: %w", coordinates(c.Namespace, c.Name, c.Version), err)
			}
		}
		res.Components++
	}
	s.record(ctx, AuditImport, "repo:"+repo.Name, map[string]any{"components": res.Components, "blobs": res.Blobs, "bytes": res.Bytes,
		"source": m.Source, "source_repository": m.Repository})
	return res, nil
}

func (s *Service) selected(ctx context.Context, repo *core.Repository, sel Selection) ([]*core.Component, error) {
	if len(sel.ComponentIDs) > 0 {
		if len(sel.ComponentIDs) > MaxComponents {
			return nil, fmt.Errorf("at most %d versions per bundle: %w", MaxComponents, core.ErrInvalid)
		}
		out := make([]*core.Component, 0, len(sel.ComponentIDs))
		for _, id := range sel.ComponentIDs {
			c, err := s.opts.Components.GetComponentByID(ctx, id)
			if err != nil {
				return nil, err
			}
			if c.RepositoryID != repo.ID {
				return nil, fmt.Errorf("version %s is not in %s: %w", id, repo.Name, core.ErrInvalid)
			}
			out = append(out, c)
		}
		return out, nil
	}
	var out []*core.Component
	q := core.ComponentQuery{RepositoryID: repo.ID, Limit: core.MaxPageSize}
	for {
		page, err := s.opts.Components.ListComponents(ctx, q)
		if err != nil {
			return nil, err
		}
		out = append(out, page.Items...)
		if len(out) > MaxComponents {
			return nil, fmt.Errorf("%s holds more than %d versions: export a selection: %w", repo.Name, MaxComponents, core.ErrInvalid)
		}
		if page.NextCursor == "" {
			return out, nil
		}
		q.Cursor = page.NextCursor
	}
}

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

func (s *Service) promoter(format string) core.Promoter {
	if s.opts.Formats == nil {
		return nil
	}
	f, ok := s.opts.Formats(format)
	if !ok {
		return nil
	}
	p, _ := f.(core.Promoter)
	return p
}

func (s *Service) record(ctx context.Context, action, target string, details map[string]any) {
	if s.opts.Audit == nil {
		return
	}
	if err := s.opts.Audit.Record(ctx, core.AuditEvent{Action: action, Target: target, Details: details}); err != nil {
		s.log.WarnContext(ctx, "bundle: audit record failed", "action", action, "error", err)
	}
}

func assets(in []Asset) []*core.Asset {
	out := make([]*core.Asset, 0, len(in))
	for _, a := range in {
		out = append(out, &core.Asset{Path: a.Path, Kind: a.Kind, BlobDigest: a.BlobDigest, ContentType: a.ContentType, Size: a.Size,
			Checksums: maps.Clone(a.Checksums), Attributes: maps.Clone(a.Attributes)})
	}
	return out
}

func writeEntry(tw *tar.Writer, name string, size int64, r io.Reader) error {
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: size, Typeflag: tar.TypeReg, ModTime: time.Unix(0, 0)}); err != nil {
		return err
	}
	n, err := io.Copy(tw, r)
	if err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	if n != size {
		return fmt.Errorf("write %s: %d of %d bytes", name, n, size)
	}
	return nil
}

func blobName(d core.Digest) string { return "blobs/" + d.Algorithm() + "/" + d.Hex() }

// digestOf parses an entry name blobs/<algorithm>/<hex>.
func digestOf(name string) (core.Digest, bool) {
	rest, ok := strings.CutPrefix(name, "blobs/")
	if !ok {
		return "", false
	}
	algo, hex, ok := strings.Cut(rest, "/")
	if !ok || strings.Contains(hex, "/") {
		return "", false
	}
	d, err := core.ParseDigest(algo + ":" + hex)
	if err != nil {
		return "", false
	}
	return d, true
}

func coordinates(ns, name, version string) string {
	n := name
	if ns != "" {
		n = ns + "/" + name
	}
	if version != "" {
		n += "@" + version
	}
	return n
}
