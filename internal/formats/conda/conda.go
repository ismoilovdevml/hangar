// Package conda implements conda channels (conda, mamba, micromamba and
// pixi) for hosted and proxy repositories, served under /repository/{repo}/.
//
// Routes, relative to the repository root (the channel URL):
//
//	GET    {subdir}/repodata.json           the packages of a subdir (noarch, linux-64, osx-arm64...)
//	GET    {subdir}/repodata.json.zst|.bz2  proxies: the remote's compressed copies
//	GET    {subdir}/current_repodata.json   proxies: passed through
//	GET    channeldata.json                 proxies: passed through
//	GET    {subdir}/{name}-{version}-{build}.conda|.tar.bz2   a package
//	PUT    {subdir}/{file}                  upload a package (hosted; curl -T,
//	                                        rattler-build upload artifactory)
//
// Clients add the repository as a channel: `conda install -c
// https://host/repository/{repo} pkg`, or channels in .condarc and
// pixi.toml; credentials go in the client's auth store (conda's
// channel_settings or a token in the URL, pixi auth login: Basic or Bearer).
// Deletes go through the API and UI.
//
// Component model: one component per package name and version, holding
// one asset per built file (each subdir and build), its index.json kept as
// the asset's "index" attribute. A hosted repodata.json is generated from
// them on request, without quarantined packages.
//
// A proxy (conda.anaconda.org/conda-forge, a private channel) passes the
// remote's repodata through, cached for the metadata TTL and served stale
// while the remote fails, and caches each package on its first download.
// Groups are not offered: conda combines channels itself, in the order the
// channels are listed, and conda-forge's repodata (hundreds of MB) is not
// worth merging on every change.
package conda

import (
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats/internal/repokit"
)

// Name is the format identifier stored in repositories.format.
const Name = "conda"

// DefaultRemoteURL is the conda-forge channel.
const DefaultRemoteURL = "https://conda.anaconda.org/conda-forge/"

// DefaultMetadataTTL applies when a proxy leaves MetadataTTL at zero.
const DefaultMetadataTTL = 30 * time.Minute

const (
	// maxPackageBytes bounds an uploaded or proxied package.
	maxPackageBytes = 4 << 30
	// maxRepodataBytes bounds a proxied repodata document: conda-forge's
	// linux-64 repodata.json is a few hundred MB.
	maxRepodataBytes = 2 << 30
	// maxIndexBytes bounds info/index.json in a package.
	maxIndexBytes = 1 << 20
)

// Asset attributes.
const (
	attrIndex  = "index"  // the package's info/index.json
	attrSubdir = "subdir" // the platform subdir
	attrBuild  = "build"  // the build string
)

var (
	// subdirRE matches conda subdirs: noarch, linux-64, osx-arm64,
	// linux-aarch64, emscripten-wasm32...
	subdirRE = regexp.MustCompile(`^(noarch|[a-z0-9]+-[a-z0-9_]+)$`)
	// partRE bounds the name, version and build of a package file.
	partRE = regexp.MustCompile(`^[A-Za-z0-9_.+!]+$`)
	nameRE = regexp.MustCompile(`^[a-z0-9_][a-z0-9_.+-]*$`)
)

// pkgFile is a package file name: name-version-build.ext.
type pkgFile struct {
	name, version, build, ext string
}

// parseFile splits a package file name. Names may hold dashes; versions
// and builds may not.
func parseFile(file string) (pkgFile, bool) {
	var p pkgFile
	switch {
	case strings.HasSuffix(file, ".conda"):
		p.ext = ".conda"
	case strings.HasSuffix(file, ".tar.bz2"):
		p.ext = ".tar.bz2"
	default:
		return p, false
	}
	stem := strings.TrimSuffix(file, p.ext)
	i := strings.LastIndexByte(stem, '-')
	if i <= 0 {
		return p, false
	}
	j := strings.LastIndexByte(stem[:i], '-')
	if j <= 0 {
		return p, false
	}
	p.name, p.version, p.build = stem[:j], stem[j+1:i], stem[i+1:]
	ok := nameRE.MatchString(p.name) && partRE.MatchString(p.version) && partRE.MatchString(p.build) && len(file) <= 255
	return p, ok
}

// Format implements core.Format for conda.
type Format struct{}

var _ core.Format = (*Format)(nil)

// New returns the conda format.
func New() *Format { return &Format{} }

// Name implements core.Format.
func (f *Format) Name() string { return Name }

// Validate implements core.Format: hosted and proxy repositories, no
// format settings, a proxy remote that is a channel URL.
func (f *Format) Validate(repo *core.Repository) error {
	if repo.Format != Name {
		return fmt.Errorf("repository %q has format %q, not %s: %w", repo.Name, repo.Format, Name, core.ErrInvalid)
	}
	switch repo.Type {
	case core.RepoHosted, core.RepoProxy:
	case core.RepoGroup:
		return fmt.Errorf("repository %q: conda combines channels itself: list the hosted and proxy channels in .condarc or pixi.toml instead of a group: %w", repo.Name, core.ErrInvalid)
	default:
		return fmt.Errorf("repository %q: unknown type %q: %w", repo.Name, repo.Type, core.ErrInvalid)
	}
	for k := range repo.Config.Format {
		return fmt.Errorf("repository %q: unknown conda setting %q (conda repositories have none): %w", repo.Name, k, core.ErrInvalid)
	}
	if repo.Type == core.RepoProxy && repo.Config.Proxy != nil {
		u, err := url.Parse(repo.Config.Proxy.RemoteURL)
		if err != nil || u.RawQuery != "" || u.Fragment != "" || strings.HasSuffix(u.Path, ".json") {
			return fmt.Errorf("repository %q: remote_url must be a channel URL such as %s: %w", repo.Name, DefaultRemoteURL, core.ErrInvalid)
		}
	}
	return nil
}

// Coordinates implements core.Format: {subdir}/{name}-{version}-{build}.ext.
func (f *Format) Coordinates(a *core.Asset) core.Coordinates {
	c := core.Coordinates{Format: Name, Name: a.Path}
	dir, file := path.Split(core.CleanPath(a.Path))
	if p, ok := parseFile(file); ok {
		c.Name, c.Version = p.name, p.version
		c.Extra = map[string]string{"subdir": strings.TrimSuffix(dir, "/"), "build": p.build, "filename": file}
	}
	return c
}

// Mount implements core.Format. Routes are relative to /repository/{repo}/.
func (f *Format) Mount(r chi.Router, deps core.Deps) {
	h := &handler{Base: repokit.NewBase(Name, deps, nil)}
	r.Get("/channeldata.json", h.channeldata)
	r.Head("/channeldata.json", h.channeldata)
	r.Get("/{subdir}/{file}", h.get)
	r.Head("/{subdir}/{file}", h.get)
	r.Put("/{subdir}/{file}", h.put)
}

type handler struct {
	*repokit.Base
}
