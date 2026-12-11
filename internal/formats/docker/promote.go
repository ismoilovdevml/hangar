package docker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/ismoilovdevml/hangar/internal/core"
)

var _ core.Promoter = (*Format)(nil)

// maxPromoteDepth bounds index nesting and referrer chains walked by a
// promotion.
const maxPromoteDepth = 8

// PromotionAssets implements core.Promoter: a tag is only its tag asset;
// the image needs its manifest by digest, the child manifests of an index,
// every config and layer blob, the referrers (signatures, attestations,
// SBOMs attached with the referrers API) with their own manifests and
// blobs, and cosign's tag-based signatures (sha256-<digest>.sig, .att,
// .sbom).
func (f *Format) PromotionAssets(ctx context.Context, deps core.Deps, src *core.Repository, c *core.Component) ([]*core.Asset, error) {
	d, _ := c.Attributes["digest"].(string)
	digest, ok := parseOCIDigest(d)
	if !ok {
		return nil, fmt.Errorf("tag %s:%s names no manifest digest: %w", joinImage(c.Namespace, c.Name), c.Version, core.ErrInvalid)
	}
	w := &promoteWalk{deps: deps, repo: src, image: joinImage(c.Namespace, c.Name), seen: map[string]bool{}}
	if err := w.manifest(ctx, digest, 0); err != nil {
		return nil, err
	}
	for _, suffix := range []string{".sig", ".att", ".sbom"} {
		tag := strings.Replace(string(digest), ":", "-", 1) + suffix
		a, err := deps.Components.GetAsset(ctx, src.ID, manifestPath(w.image, tag))
		if errors.Is(err, core.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		w.add(a)
		if sd, ok := parseOCIDigest(attr(a.Attributes, "digest")); ok {
			if err := w.manifest(ctx, sd, 1); err != nil {
				return nil, err
			}
		}
	}
	return w.out, nil
}

// Promoted implements core.Promoter: tags and manifests are listed from the
// stored assets, so nothing else needs updating.
func (f *Format) Promoted(context.Context, core.Deps, *core.Repository, *core.Component) error {
	return nil
}

type promoteWalk struct {
	deps  core.Deps
	repo  *core.Repository
	image string
	seen  map[string]bool
	out   []*core.Asset
}

func (w *promoteWalk) add(a *core.Asset) {
	if !w.seen[a.Path] {
		w.seen[a.Path] = true
		w.out = append(w.out, a)
	}
}

// manifest adds the manifest d, what it references and its referrers.
func (w *promoteWalk) manifest(ctx context.Context, d core.Digest, depth int) error {
	p := manifestPath(w.image, string(d))
	if w.seen[p] {
		return nil
	}
	if depth > maxPromoteDepth {
		return fmt.Errorf("manifest %s nests deeper than %d levels: %w", d, maxPromoteDepth, core.ErrInvalid)
	}
	a, err := w.deps.Components.GetAsset(ctx, w.repo.ID, p)
	if err != nil {
		return fmt.Errorf("manifest %s of %s in %s: %w", d, w.image, w.repo.Name, err)
	}
	w.add(a)
	body, err := w.read(ctx, a)
	if err != nil {
		return err
	}
	m, mt, err := parseManifest(body, a.ContentType)
	if err != nil {
		return fmt.Errorf("manifest %s of %s: %w", d, w.image, err)
	}
	if isIndex(mt) {
		for _, child := range m.Manifests {
			cd, ok := parseOCIDigest(child.Digest)
			if !ok {
				continue
			}
			if err := w.manifest(ctx, cd, depth+1); err != nil {
				return err
			}
		}
	} else {
		descs := append([]descriptor{}, m.Layers...)
		if m.Config != nil {
			descs = append(descs, *m.Config)
		}
		for _, desc := range descs {
			bd, ok := parseOCIDigest(desc.Digest)
			if !ok {
				continue
			}
			ba, err := w.deps.Components.GetAsset(ctx, w.repo.ID, blobPath(w.image, bd))
			if errors.Is(err, core.ErrNotFound) && len(desc.URLs) > 0 {
				continue // a foreign layer, pulled from its URLs
			}
			if err != nil {
				return fmt.Errorf("blob %s of %s in %s: %w", bd, w.image, w.repo.Name, err)
			}
			w.add(ba)
		}
	}
	// Referrers: their index entries and the referring manifests.
	cursor := ""
	for {
		page, err := w.deps.Components.ListAssets(ctx, core.AssetQuery{RepositoryID: w.repo.ID, PathPrefix: referrerPrefix(w.image, d), Limit: core.MaxPageSize, Cursor: cursor})
		if err != nil {
			return err
		}
		for _, ra := range page.Items {
			w.add(ra)
			rd, ok := parseOCIDigest(ra.Path[strings.LastIndexByte(ra.Path, '/')+1:])
			if ok {
				if err := w.manifest(ctx, rd, depth+1); err != nil {
					return err
				}
			}
		}
		if page.NextCursor == "" {
			return nil
		}
		cursor = page.NextCursor
	}
}

func (w *promoteWalk) read(ctx context.Context, a *core.Asset) ([]byte, error) {
	bs, err := w.deps.Blobs.ForRepository(ctx, w.repo)
	if err != nil {
		return nil, err
	}
	rc, err := bs.Get(ctx, a.BlobDigest)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, maxManifestSize))
}

func attr(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}
