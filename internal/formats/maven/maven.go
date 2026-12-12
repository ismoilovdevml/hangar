// Package maven implements the Maven repository format: the Maven 2 layout
// (https://maven.apache.org/repository/layout.html) served under
// /repository/{repo}/, with maven-metadata.xml generation
// (https://maven.apache.org/ref/3.9.6/maven-repository-metadata/repository-metadata.html),
// checksum side files, signatures, release/snapshot version policies, proxying
// of remote Maven repositories and group merging.
package maven

import (
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats/internal/repokit"
)

// Name is the format identifier stored in repositories.format.
const Name = "maven"

// Version policies (Config.VersionPolicy).
const (
	// PolicyRelease accepts only release versions (no -SNAPSHOT).
	PolicyRelease = "release"
	// PolicySnapshot accepts only -SNAPSHOT versions.
	PolicySnapshot = "snapshot"
	// PolicyMixed accepts both. The default.
	PolicyMixed = "mixed"
)

// Layout policies (Config.LayoutPolicy).
const (
	// LayoutStrict rejects uploads whose path is not a Maven artifact,
	// maven-metadata.xml or checksum. The default.
	LayoutStrict = "strict"
	// LayoutPermissive also stores other files (archetype-catalog.xml, ...).
	LayoutPermissive = "permissive"
)

// Config is the format-specific repository configuration (RepoConfig.Format):
//
//	format:
//	  version_policy: release   # release | snapshot | mixed (default)
//	  layout_policy: strict     # strict (default) | permissive
//	  snapshot_builds_kept: 5   # hosted: keep the newest 5 builds of each SNAPSHOT (0 = all)
//	  snapshot_max_age_days: 30 # hosted: delete builds older than 30 days, the newest kept (0 = off)
//	  snapshot_remove_on_release: true # hosted: drop X-SNAPSHOT once release X is deployed
//	  remote_keys: ["-----BEGIN PGP PUBLIC KEY BLOCK-----..."] # proxy: artifacts must carry a valid .asc
type Config struct {
	VersionPolicy string `json:"version_policy,omitempty"`
	LayoutPolicy  string `json:"layout_policy,omitempty"`
	// SnapshotBuildsKept bounds the timestamped builds kept of each SNAPSHOT
	// version of a hosted repository: deploying a new build deletes the
	// files of older builds beyond it. 0 keeps every build.
	SnapshotBuildsKept int `json:"snapshot_builds_kept,omitempty"`
	// SnapshotMaxAgeDays deletes, when a build is deployed, the builds of
	// its SNAPSHOT version older than this many days; the newest build is
	// always kept. 0 turns it off.
	SnapshotMaxAgeDays int `json:"snapshot_max_age_days,omitempty"`
	// SnapshotRemoveOnRelease deletes a SNAPSHOT version (1.4.0-SNAPSHOT)
	// once its release (1.4.0) is deployed to any hosted Maven repository
	// of this server.
	SnapshotRemoveOnRelease bool `json:"snapshot_remove_on_release,omitempty"`
	// RemoteKeys are ASCII-armored OpenPGP public keys (a project's KEYS
	// file): a proxy with them caches an artifact only when its .asc
	// signature, fetched from the remote, verifies with one of them.
	RemoteKeys []string `json:"remote_keys,omitempty"`
}

// snapshotRules reports whether c prunes snapshot builds when one is deployed.
func (c Config) snapshotRules() bool { return c.SnapshotBuildsKept > 0 || c.SnapshotMaxAgeDays > 0 }

// maxSnapshotBuildsKept bounds snapshot_builds_kept.
const maxSnapshotBuildsKept = 1000

var configKeys = []string{"version_policy", "layout_policy", "snapshot_builds_kept", "snapshot_max_age_days", "snapshot_remove_on_release", repokit.RemoteKeysSetting}

// ConfigOf returns repo's Maven settings with defaults applied.
func ConfigOf(repo *core.Repository) (Config, error) {
	var c Config
	for k := range repo.Config.Format {
		if !slices.Contains(configKeys, k) {
			return c, fmt.Errorf("repository %q: unknown maven setting %q (known: %v): %w", repo.Name, k, configKeys, core.ErrInvalid)
		}
	}
	if err := repo.Config.DecodeFormat(&c); err != nil {
		return c, fmt.Errorf("repository %q: %w", repo.Name, err)
	}
	switch c.VersionPolicy {
	case "":
		c.VersionPolicy = PolicyMixed
	case PolicyRelease, PolicySnapshot, PolicyMixed:
	default:
		return c, fmt.Errorf("repository %q: version_policy %q: want release, snapshot or mixed: %w", repo.Name, c.VersionPolicy, core.ErrInvalid)
	}
	switch c.LayoutPolicy {
	case "":
		c.LayoutPolicy = LayoutStrict
	case LayoutStrict, LayoutPermissive:
	default:
		return c, fmt.Errorf("repository %q: layout_policy %q: want strict or permissive: %w", repo.Name, c.LayoutPolicy, core.ErrInvalid)
	}
	if c.SnapshotBuildsKept < 0 || c.SnapshotBuildsKept > maxSnapshotBuildsKept {
		return c, fmt.Errorf("repository %q: snapshot_builds_kept %d: want 0 (keep all) to %d: %w", repo.Name, c.SnapshotBuildsKept, maxSnapshotBuildsKept, core.ErrInvalid)
	}
	if _, err := repokit.ParseRemoteKeys(c.RemoteKeys); err != nil {
		return c, fmt.Errorf("repository %q: %w", repo.Name, err)
	}
	if c.SnapshotMaxAgeDays < 0 || c.SnapshotMaxAgeDays > 36500 {
		return c, fmt.Errorf("repository %q: snapshot_max_age_days %d: want 0 (off) to 36500: %w", repo.Name, c.SnapshotMaxAgeDays, core.ErrInvalid)
	}
	return c, nil
}

// allowsVersion reports whether the version policy admits a (base) version.
func (c Config) allowsVersion(v string) bool {
	switch c.VersionPolicy {
	case PolicyRelease:
		return !isSnapshot(v)
	case PolicySnapshot:
		return isSnapshot(v)
	}
	return true
}

// Format implements core.Format for Maven.
type Format struct{}

var _ core.Format = (*Format)(nil)

// New returns the Maven format.
func New() *Format { return &Format{} }

// Name implements core.Format.
func (f *Format) Name() string { return Name }

// Mount implements core.Format. Routes are relative to /repository/{repo}/.
func (f *Format) Mount(r chi.Router, deps core.Deps) {
	h := newHandler(deps)
	r.Get("/*", h.get)
	r.Head("/*", h.get)
	r.Put("/*", h.put)
	r.Delete("/*", h.delete)
}

// Challenge implements core.Challenger: the Basic challenge that makes Maven
// and Gradle send their configured credentials.
func (f *Format) Challenge(w http.ResponseWriter, r *http.Request, deps core.Deps, err error) {
	(&handler{deps: deps, log: slog.New(slog.DiscardHandler)}).fail(w, r, err)
}

// Validate implements core.Format.
func (f *Format) Validate(repo *core.Repository) error {
	if repo.Format != Name {
		return fmt.Errorf("repository %q has format %q, not %s: %w", repo.Name, repo.Format, Name, core.ErrInvalid)
	}
	if _, err := ConfigOf(repo); err != nil {
		return err
	}
	if c, _ := ConfigOf(repo); len(c.RemoteKeys) > 0 && repo.Type != core.RepoProxy {
		return fmt.Errorf("repository %q: remote_keys verifies a proxy's downloads: %w", repo.Name, core.ErrInvalid)
	}
	if c, _ := ConfigOf(repo); (c.snapshotRules() || c.SnapshotRemoveOnRelease) && repo.Type != core.RepoHosted {
		return fmt.Errorf("repository %q: snapshot retention applies to hosted repositories: %w", repo.Name, core.ErrInvalid)
	}
	return nil
}

// Coordinates implements core.Format: groupId:artifactId:version, with
// classifier, extension and the timestamped snapshot version in Extra.
func (f *Format) Coordinates(a *core.Asset) core.Coordinates {
	mp, err := parsePath(a.Path)
	if err != nil || mp.kind != kindArtifact {
		return core.Coordinates{Format: Name, Name: a.Path}
	}
	c := core.Coordinates{Format: Name, Namespace: mp.groupID, Name: mp.artifactID, Version: mp.version,
		Extra: map[string]string{"extension": mp.extension}}
	if mp.classifier != "" {
		c.Extra["classifier"] = mp.classifier
	}
	if mp.fileVersion != mp.version {
		c.Extra["snapshot_version"] = mp.fileVersion
	}
	return c
}
