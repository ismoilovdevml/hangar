package maven

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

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
func (h *handler) pruneSnapshots(ctx context.Context, repo *core.Repository, mp *mavenPath, keep, maxAgeDays int) error {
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
	if (keep == 0 || len(byBuild) <= keep) && maxAgeDays == 0 {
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
	// Beyond keep, and older than maxAgeDays; the newest build always stays.
	var drop []snapshotBuild
	cutoff := time.Now().UTC().AddDate(0, 0, -maxAgeDays).Format("20060102.150405")
	for i, b := range builds {
		if i == 0 {
			continue
		}
		if (keep > 0 && i >= keep) || (maxAgeDays > 0 && b.timestamp < cutoff) {
			drop = append(drop, b)
		}
	}
	if len(drop) == 0 {
		return nil
	}
	sys := core.WithPrincipal(ctx, retentionPrincipal)
	var errs []error
	for _, b := range drop {
		for _, p := range byBuild[b] {
			if err := h.deps.Components.DeleteAsset(sys, repo, p); err != nil && !errors.Is(err, core.ErrNotFound) {
				errs = append(errs, err)
			}
		}
	}
	if len(errs) == 0 {
		h.log.Info("snapshot builds pruned", "repository", repo.Name, "version", mp.dir, "deleted", len(drop))
	}
	return errors.Join(errs...)
}

// removeReleasedSnapshots deletes version-SNAPSHOT of group:artifact from
// the hosted Maven repositories with snapshot_remove_on_release, now that
// the release version was deployed. Only repositories the
// deployer may write to are touched: a release deployed elsewhere, by
// someone outside the team, does not remove the team's snapshots.
func (h *handler) removeReleasedSnapshots(ctx context.Context, group, artifact, version string) {
	snapshot := version + snapshotSuffix
	if strings.HasSuffix(version, snapshotSuffix) {
		return
	}
	deployer := core.PrincipalFrom(ctx)
	q := core.RepositoryQuery{Format: Name, Type: core.RepoHosted, Limit: 500}
	sys := core.WithPrincipal(ctx, retentionPrincipal)
	for {
		page, err := h.deps.Repos.List(ctx, q)
		if err != nil {
			h.log.Warn("snapshot removal on release: list repositories", "err", err)
			return
		}
		for _, repo := range page.Items {
			cfg, err := ConfigOf(repo)
			if err != nil || !cfg.SnapshotRemoveOnRelease {
				continue
			}
			if h.deps.AuthZ == nil || h.deps.AuthZ.Authorize(ctx, deployer, core.ActionWrite, core.RepoResource(repo.Name)) != nil {
				continue
			}
			c, err := h.deps.Components.GetComponent(ctx, repo.ID, group, artifact, snapshot)
			if err != nil {
				continue
			}
			if err := h.deps.Components.DeleteComponent(sys, repo, c.ID); err != nil && !errors.Is(err, core.ErrNotFound) {
				h.log.Warn("snapshot removal on release", "repository", repo.Name, "version", snapshot, "err", err)
				continue
			}
			h.meta.invalidate(repo.Name)
			h.log.Info("snapshot removed: its release was deployed", "repository", repo.Name, "component", group+":"+artifact+":"+snapshot)
		}
		if page.NextCursor == "" {
			return
		}
		q.Cursor = page.NextCursor
	}
}
