// Package apt implements Debian/Ubuntu APT repositories
// (https://wiki.debian.org/DebianRepository/Format) for hosted, proxy and
// group repositories, served under /repository/{repo}/:
//
//	GET  dists/{dist}/InRelease                      clearsigned Release
//	GET  dists/{dist}/Release, Release.gpg           Release and its detached signature
//	GET  dists/{dist}/{comp}/binary-{arch}/Packages[.gz|.xz]
//	GET  pool/{comp}/{prefix}/{source}/{file}.deb    packages
//	GET  public.key, public.gpg                      the signing key (armored, binary)
//	PUT  upload?distribution=&component=             upload a .deb (raw body)
//	POST upload                                      upload a .deb (multipart, fields distribution, component)
//	DELETE pool/...deb                               delete a package
//
// Hosted repositories store each .deb once under pool/ (one component per
// package version, one asset per architecture) and regenerate dists/ when
// packages change: Packages, Packages.gz and Packages.xz per distribution,
// component and architecture ("Architecture: all" packages are listed
// under every architecture), and a Release file with MD5Sum, SHA1, SHA256
// and SHA512 sections and Acquire-By-Hash: yes; every index is also stored
// under by-hash/SHA256/ and by-hash/SHA512/, and superseded by-hash files
// stay for ByHashGrace. A repository without packages serves an empty
// distribution. InRelease and Release.gpg are signed on request with the
// repository key (package signing).
//
// Proxy repositories mirror a remote archive (http://deb.debian.org/debian,
// http://archive.ubuntu.com/ubuntu). InRelease, Release and Release.gpg are
// passed through unchanged, so clients verify the remote's own signature;
// they are revalidated after the metadata TTL. Index files are served while
// they match the cached Release and refetched when they do not; by-hash
// files and pool/ packages are cached forever.
//
// Groups regenerate their Release from the members' packages and sign it
// with the group's key. Hosted members contribute their stored packages;
// a proxy member contributes the packages its remote lists for the
// requested distribution, read through the proxy's own cache. Because the
// group signs what it lists, a proxy member's Release must verify with the
// remote keys configured on the proxy (format.remote_keys); a proxy member
// without them is refused. Only the group's architectures are merged from a
// remote. Package downloads go to the first member, in group order, that
// has the file (for a proxy: in its cache or on its remote).
package apt

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/sync/singleflight"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats/internal/repokit"
	"github.com/ismoilovdevml/hangar/internal/signing"
)

// Name is the format identifier stored in repositories.format.
const Name = "apt"

// Defaults.
const (
	DefaultDistribution = "stable"
	DefaultComponent    = "main"
	// DefaultMetadataTTL applies to proxied Release files when the
	// repository leaves ProxyConfig.MetadataTTL at zero.
	DefaultMetadataTTL = 30 * time.Minute
)

// DefaultArchitectures are listed in every distribution of hosted and
// group repositories, so clients of these architectures find (possibly
// empty) indexes even before a package for them is uploaded.
var DefaultArchitectures = []string{"amd64", "arm64"}

// Config is the format-specific repository configuration (RepoConfig.Format).
type Config struct {
	// Architectures listed in every distribution besides those of the
	// uploaded packages. Empty means DefaultArchitectures.
	Architectures []string `json:"architectures,omitempty"`
	// SigningKey selects the key: "repository" (default) or "shared".
	SigningKey string `json:"signing_key,omitempty"`
	// RemoteKeys (proxy repositories) are the remote archive's
	// ASCII-armored public keys. A group merges the proxy only when the
	// remote's Release verifies with one of them.
	RemoteKeys []string `json:"remote_keys,omitempty"`
}

func formatConfig(repo *core.Repository) Config {
	var c Config
	_ = repo.Config.DecodeFormat(&c)
	if len(c.Architectures) == 0 {
		c.Architectures = DefaultArchitectures
	}
	return c
}

// Format implements core.Format for APT.
type Format struct {
	signer      signing.Signer
	now         func() time.Time
	byHashGrace time.Duration // 0 = ByHashGrace
}

var _ core.Format = (*Format)(nil)

// New returns the APT format. signer provides the repository signing keys;
// nil serves unsigned repositories only as far as clients accept them (the
// signed files answer 501).
func New(signer signing.Signer) *Format { return &Format{signer: signer, now: time.Now} }

// Name implements core.Format.
func (f *Format) Name() string { return Name }

// Challenge implements core.Challenger: the Basic challenge apt answers
// with the credentials of auth.conf.d.
func (f *Format) Challenge(w http.ResponseWriter, r *http.Request, deps core.Deps, err error) {
	repokit.NewBase(Name, deps, f.signer).Fail(w, r, err)
}

// Validate implements core.Format.
func (f *Format) Validate(repo *core.Repository) error {
	if repo.Format != Name {
		return fmt.Errorf("repository %q has format %q, not %s: %w", repo.Name, repo.Format, Name, core.ErrInvalid)
	}
	var c Config
	if err := repo.Config.DecodeFormat(&c); err != nil {
		return fmt.Errorf("repository %q: %w", repo.Name, err)
	}
	for _, a := range c.Architectures {
		if !archRE.MatchString(a) || a == "all" {
			return fmt.Errorf("repository %q: architecture %q: want a Debian architecture such as amd64 (not all): %w", repo.Name, a, core.ErrInvalid)
		}
	}
	if err := signing.ValidateSetting(repo); err != nil {
		return err
	}
	if len(c.RemoteKeys) > 0 && repo.Type != core.RepoProxy {
		return fmt.Errorf("repository %q: remote_keys apply to proxy repositories: %w", repo.Name, core.ErrInvalid)
	}
	if _, err := repokit.ParseRemoteKeys(c.RemoteKeys); err != nil {
		return fmt.Errorf("repository %q: %w", repo.Name, err)
	}
	if repo.Type == core.RepoProxy && repo.Config.Proxy != nil {
		if c.SigningKey != "" || len(c.Architectures) > 0 {
			return fmt.Errorf("repository %q: architectures and signing_key apply to hosted and group repositories; "+
				"a proxy serves the remote's metadata: %w", repo.Name, core.ErrInvalid)
		}
		u := strings.TrimSuffix(repo.Config.Proxy.RemoteURL, "/")
		if strings.HasSuffix(u, "/dists") || strings.Contains(u, "/dists/") {
			return fmt.Errorf("repository %q: remote_url must be the archive root (e.g. http://deb.debian.org/debian), not a dists/ path: %w", repo.Name, core.ErrInvalid)
		}
	}
	return nil
}

// Coordinates implements core.Format: package, version and architecture.
func (f *Format) Coordinates(a *core.Asset) core.Coordinates {
	c := core.Coordinates{Format: Name, Name: a.Path}
	pkg := repokit.AttrString(a.Attributes, attrPackage)
	ver := repokit.AttrString(a.Attributes, attrVersion)
	arch := repokit.AttrString(a.Attributes, attrArchitecture)
	if pkg == "" {
		base := a.Path[strings.LastIndex(a.Path, "/")+1:]
		if p, v, ar, ok := parseFilename(base); ok {
			pkg, ver, arch = p, v, ar
		}
	}
	if pkg != "" {
		c.Name, c.Version = pkg, ver
		c.Extra = map[string]string{"architecture": arch}
	}
	return c
}

// ByHashGrace is how long a superseded by-hash index file stays available,
// so a client that read the previous Release can still fetch its indexes.
const ByHashGrace = time.Hour

type handler struct {
	*repokit.Base

	byHashGrace time.Duration
	clock       func() time.Time // compared with asset times (wall clock)

	groupMu sync.Mutex
	groups  map[string]*groupIndex // by group id (+ distribution with proxy members)
	// builds runs one regeneration of a group index at a time per key;
	// concurrent requests share its result.
	builds singleflight.Group
	// indexes merges hosted index regenerations asked for while one runs
	// (parallel uploads) into one next run.
	indexes repokit.Coalescer

	remoteMu sync.Mutex
	remotes  map[string]*remoteRelease // verified remote Releases by digest and keys
}

// Mount implements core.Format. Routes are relative to /repository/{repo}/.
func (f *Format) Mount(r chi.Router, deps core.Deps) {
	h := &handler{Base: repokit.NewBase(Name, deps, f.signer), groups: map[string]*groupIndex{},
		remotes: map[string]*remoteRelease{}, byHashGrace: ByHashGrace, clock: time.Now}
	if f.now != nil {
		h.Now = f.now
	}
	if f.byHashGrace != 0 {
		h.byHashGrace = f.byHashGrace
	}
	get := func(p string, fn http.HandlerFunc) {
		r.Get(p, fn)
		r.Head(p, fn)
	}
	get("/public.key", h.publicKey(false))
	get("/public.gpg", h.publicKey(true))
	get("/dists/*", h.serveDists)
	get("/pool/*", h.servePool)
	r.Put("/upload", h.upload)
	r.Post("/upload", h.upload)
	r.Delete("/pool/*", h.deletePool)
	if deps.Jobs != nil {
		if err := deps.Jobs.Handle(ReindexJob, h.reindexJob); err != nil {
			h.Log.Warn("apt: index regeneration jobs are not handled on this node", "err", err)
		}
	}
	if deps.Events != nil {
		h.watch(deps.Events)
	}
}

// ReindexJob regenerates the indexes of one hosted repository (payload
// repokit.ReindexPayload). It is coalesced per repository: a burst of
// deletes or quarantines regenerates the indexes once, on one node.
const ReindexJob = "apt.reindex"

// reindexJob is the ReindexJob handler.
func (h *handler) reindexJob(ctx context.Context, j core.Job) error {
	ctx = core.WithPrincipal(ctx, systemPrincipal())
	repo, err := h.ReindexTarget(ctx, j)
	if repo == nil || err != nil {
		return err
	}
	return h.reindex(ctx, repo)
}

// reindexAsSystem regenerates the indexes acting as the system.
func (h *handler) reindexAsSystem(ctx context.Context, repo *core.Repository) error {
	return h.reindex(core.WithPrincipal(ctx, systemPrincipal()), repo)
}

// watch regenerates hosted indexes when packages are deleted outside this
// handler (the REST API, cleanup policies), and creates the signing key of
// new repositories ahead of their first client.
func (h *handler) watch(bus core.EventBus) {
	ctx := context.Background()
	onRepo := func(e core.Event, fn func(context.Context, *core.Repository)) {
		repo, err := h.Deps.Repos.Get(ctx, e.Repository)
		if err != nil || repo.Format != Name {
			return
		}
		go fn(core.WithPrincipal(context.Background(), systemPrincipal()), repo)
	}
	// Quarantined packages leave the indexes; released ones return. Every
	// node receives the event and enqueues; the queue keeps one job.
	for _, typ := range []string{core.EventComponentDeleted, core.EventComponentQuarantined, core.EventComponentReleased} {
		_, _ = bus.Subscribe(ctx, typ, func(_ context.Context, e core.Event) {
			if e.Type == core.EventResync {
				return
			}
			repo, err := h.Deps.Repos.Get(ctx, e.Repository)
			if err != nil || repo.Format != Name || repo.Type != core.RepoHosted {
				return
			}
			if err := h.EnqueueReindex(ctx, ReindexJob, repo, h.reindexAsSystem); err != nil {
				h.Log.WarnContext(ctx, "regenerate indexes", "repository", repo.Name, "event", e.Type, "err", err)
			}
		})
	}
	_, _ = bus.Subscribe(ctx, core.EventRepositoryCreated, func(_ context.Context, e core.Event) {
		onRepo(e, func(ctx context.Context, repo *core.Repository) {
			if repo.Type != core.RepoProxy && h.Signer != nil {
				if _, err := h.Signer.KeyFor(ctx, repo); err != nil {
					h.Log.WarnContext(ctx, "create signing key", "repository", repo.Name, "err", err)
				}
			}
		})
	})
}

// systemPrincipal acts for background index regeneration.
func systemPrincipal() *core.Principal {
	return &core.Principal{Name: "system", Kind: core.PrincipalServiceAccount, Source: "system", Roles: []string{"Admin"}}
}
