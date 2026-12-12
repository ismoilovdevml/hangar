package maven

import (
	"context"
	"errors"
	"slices"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// retentionPrincipal deletes the builds snapshot_builds_kept no longer
// keeps: the repository's own policy, not the deploying client, removes them,
// and a deployer needs no delete privilege for it.
var retentionPrincipal = &core.Principal{Name: "system", Kind: core.PrincipalServiceAccount, Source: "system", Roles: []string{"Admin"}}

// snapshotBuild is one timestamped build of a SNAPSHOT version.
type snapshotBuild struct {
	number    int
	timestamp string
}

// pruneSnapshots deletes the files of every build of mp's SNAPSHOT version
// older than the newest keep builds. A CI job deploying a 1 GB Spark
// assembly several times a day otherwise keeps every one of them, and the
// version's metadata lists them all.
func (h *handler) pruneSnapshots(ctx context.Context, repo *core.Repository, mp *mavenPath, keep int) error {
	assets, _, err := h.listAssets(ctx, repo, mp.dir+"/", maxListScan)
	if err != nil {
		return err
	}
	byBuild := map[snapshotBuild][]string{}
	for _, a := range assets {
		p, err := parsePath(a.Path)
		if err != nil || p.kind != kindArtifact || p.timestamp == "" || p.artifactID != mp.artifactID || p.groupID != mp.groupID || p.version != mp.version {
			continue
		}
		b := snapshotBuild{p.buildNumber, p.timestamp}
		byBuild[b] = append(byBuild[b], a.Path)
	}
	if len(byBuild) <= keep {
		return nil
	}
	builds := make([]snapshotBuild, 0, len(byBuild))
	for b := range byBuild {
		builds = append(builds, b)
	}
	// Newest first: by build number, then timestamp.
	slices.SortFunc(builds, func(x, y snapshotBuild) int {
		if x.number != y.number {
			return y.number - x.number
		}
		switch {
		case x.timestamp > y.timestamp:
			return -1
		case x.timestamp < y.timestamp:
			return 1
		}
		return 0
	})
	sys := core.WithPrincipal(ctx, retentionPrincipal)
	var errs []error
	for _, b := range builds[keep:] {
		for _, p := range byBuild[b] {
			if err := h.deps.Components.DeleteAsset(sys, repo, p); err != nil && !errors.Is(err, core.ErrNotFound) {
				errs = append(errs, err)
			}
		}
	}
	if len(errs) == 0 {
		h.log.Info("snapshot builds pruned", "repository", repo.Name, "version", mp.dir, "kept", keep, "deleted", len(builds)-keep)
	}
	return errors.Join(errs...)
}
