package npm

import (
	"context"
	"fmt"

	"github.com/ismoilovdevml/hangar/internal/core"
)

var _ core.Promoter = (*Format)(nil)

// PromotionAssets implements core.Promoter: a version's tarball and
// manifest are its component's own assets.
func (f *Format) PromotionAssets(context.Context, core.Deps, *core.Repository, *core.Component) ([]*core.Asset, error) {
	return nil, nil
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
