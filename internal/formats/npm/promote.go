package npm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ismoilovdevml/hangar/internal/core"
)

var _ core.Promoter = (*Format)(nil)

// PromotionAssets implements core.Promoter. A hosted version's tarball and
// manifest are its component's own assets. A version a proxy cached has
// only its tarball: its manifest is the version's entry in the cached
// packument, which is stored (in the source's blob store, unreferenced
// until the target publishes it) as the manifest a hosted repository reads.
func (f *Format) PromotionAssets(ctx context.Context, deps core.Deps, src *core.Repository, c *core.Component) ([]*core.Asset, error) {
	if src.Type != core.RepoProxy {
		return nil, nil
	}
	full := c.Name
	if c.Namespace != "" {
		full = c.Namespace + "/" + c.Name
	}
	name, err := parseName(full)
	if err != nil {
		return nil, fmt.Errorf("npm promote: %w", err)
	}
	h := &handler{f: f, deps: deps}
	bs, err := deps.Blobs.ForRepository(ctx, src)
	if err != nil {
		return nil, err
	}
	var doc *packument
	for _, abbreviated := range []bool{false, true} {
		a, err := deps.Components.GetAsset(ctx, src.ID, proxyDocPath(name, abbreviated))
		if errors.Is(err, core.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if doc, err = h.readProxyDoc(ctx, src, bs, a, name); err != nil {
			return nil, err
		}
		break
	}
	if doc == nil {
		return nil, fmt.Errorf("%s: the proxy holds no packument of it: %w", full, core.ErrNotFound)
	}
	m, ok := doc.Versions[c.Version]
	if !ok {
		return nil, fmt.Errorf("%s@%s is not in the cached packument: %w", full, c.Version, core.ErrNotFound)
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	d, n, err := bs.Put(ctx, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	return []*core.Asset{{Path: manifestPath(name, c.Version), Kind: core.AssetMetadata, BlobDigest: d, Size: n, ContentType: mediaJSON}}, nil
}

// Promoted implements core.Promoter: the promoted version gets its publish
// time in the target's package state, and "latest" when it is now the
// highest release there (as a publish of it would).
func (f *Format) Promoted(ctx context.Context, deps core.Deps, dst *core.Repository, c *core.Component) error {
	full := c.Name
	if c.Namespace != "" {
		full = c.Namespace + "/" + c.Name
	}
	name, err := parseName(full)
	if err != nil {
		return fmt.Errorf("npm promote: %w", err)
	}
	h := &handler{f: f, deps: deps}
	unlock, err := h.lock(ctx, dst, name)
	if err != nil {
		return err
	}
	defer unlock()
	bs, err := deps.Blobs.ForRepository(ctx, dst)
	if err != nil {
		return err
	}
	state, err := h.loadState(ctx, dst, bs, name)
	if err != nil {
		return err
	}
	now := h.nowString()
	if _, ok := state.Time[c.Version]; !ok {
		state.Time[c.Version] = now
	}
	state.Time["modified"] = now
	versions := []string{c.Version}
	if cur := state.DistTags["latest"]; cur != "" {
		versions = append(versions, cur)
	}
	state.DistTags["latest"] = highestVersion(versions)
	delete(state.Unpublished, c.Version)
	return h.writeMetadata(ctx, dst, bs, statePath(name), state, nil)
}
