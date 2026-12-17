// Package cran implements CRAN-style R package repositories (R's
// install.packages, available.packages, pak, renv and remotes) for hosted and
// proxy repositories, served under /repository/{repo}/.
//
// Routes, relative to the repository root (the URL given to repos=):
//
//	GET  {contrib}/PACKAGES[.gz|.rds]          the index of a contrib directory
//	GET  {contrib}/{name}_{version}.{ext}      a package
//	GET  src/contrib/Archive/{name}/{file}     an older source package
//	GET  src/contrib/Meta/{file}.rds           proxies: passed through (remotes)
//	PUT  {contrib}/{name}_{version}.{ext}      upload a package (hosted; curl -T)
//
// {contrib} is a directory R's contrib.url() builds:
//
//	src/contrib                                source packages, .tar.gz
//	bin/windows/contrib/{R x.y}                Windows binaries, .zip
//	bin/macosx[/{flavour}]/contrib/{R x.y}     macOS binaries, .tgz
//
// Component model: one component per package name and version, holding one
// asset per file (the source tarball and any binaries), the package's
// DESCRIPTION fields kept as the asset's "description" attribute. A hosted
// PACKAGES index is generated from them on request, without quarantined
// packages; every version is listed, and R's duplicates filter installs the
// newest. PACKAGES.rds is not generated: R reads PACKAGES.gz when it gets a
// 404 for it.
//
// A proxy (cloud.r-project.org, a Posit Package Manager or another CRAN-like
// repository) passes the remote's indexes through, cached for the metadata
// TTL and served stale while the remote fails, and caches each package on
// its first download, refusing one whose DESCRIPTION does not match its file
// name. Groups are not offered: R combines repositories itself, in the order
// of getOption("repos").
package cran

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
const Name = "cran"

// DefaultRemoteURL is CRAN's global mirror.
const DefaultRemoteURL = "https://cloud.r-project.org/"

// DefaultMetadataTTL applies when a proxy leaves MetadataTTL at zero.
const DefaultMetadataTTL = 30 * time.Minute

const (
	// maxPackageBytes bounds an uploaded or proxied package: CRAN limits
	// source packages to a few MB, Bioconductor data packages reach GBs.
	maxPackageBytes = 4 << 30
	// maxIndexBytes bounds a proxied index: CRAN's PACKAGES is a few MB.
	maxIndexBytes = 256 << 20
	// maxDescriptionBytes bounds a package's DESCRIPTION file.
	maxDescriptionBytes = 1 << 20
)

// Asset attributes.
const (
	attrDescription = "description" // the package's DESCRIPTION fields
	attrType        = "type"        // source, win.binary or mac.binary
)

// Package types, named as R's install.packages(type=) names them.
const (
	typeSource = "source"
	typeWin    = "win.binary"
	typeMac    = "mac.binary"
)

var (
	// nameRE is an R package name: letters, digits and dots, starting with
	// a letter, not ending in a dot, at least two characters.
	nameRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9.]*[A-Za-z0-9]$`)
	// versionRE is an R package version: at least two non-negative
	// integers separated by single dots or dashes.
	versionRE = regexp.MustCompile(`^[0-9]+([.-][0-9]+)+$`)
	// rVersionRE is the R x.y of a binary contrib directory.
	rVersionRE = regexp.MustCompile(`^[0-9]+\.[0-9]+$`)
	// flavourRE is a macOS binary flavour (big-sur-arm64, sonoma-arm64...).
	flavourRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
)

// indexFiles are the index files of a contrib directory, with the content
// type they are served with.
var indexFiles = map[string]string{
	"PACKAGES":     "text/plain; charset=utf-8",
	"PACKAGES.gz":  "application/gzip",
	"PACKAGES.rds": "application/octet-stream",
}

// contribType returns the package type of a contrib directory, or false
// when dir is not one R builds.
func contribType(dir string) (string, bool) {
	segs := strings.Split(dir, "/")
	switch {
	case dir == "src/contrib":
		return typeSource, true
	case len(segs) == 4 && segs[0] == "bin" && segs[1] == "windows" && segs[2] == "contrib" && rVersionRE.MatchString(segs[3]):
		return typeWin, true
	case len(segs) == 4 && segs[0] == "bin" && segs[1] == "macosx" && segs[2] == "contrib" && rVersionRE.MatchString(segs[3]):
		return typeMac, true
	case len(segs) == 5 && segs[0] == "bin" && segs[1] == "macosx" && flavourRE.MatchString(segs[2]) &&
		segs[3] == "contrib" && rVersionRE.MatchString(segs[4]):
		return typeMac, true
	}
	return "", false
}

// extOf is the file extension of a package type.
func extOf(typ string) string {
	switch typ {
	case typeWin:
		return ".zip"
	case typeMac:
		return ".tgz"
	}
	return ".tar.gz"
}

// pkgFile is a package file name: {name}_{version}{ext}.
type pkgFile struct {
	name, version, ext string
}

// parseFile splits a package file name of the given type.
func parseFile(file, typ string) (pkgFile, bool) {
	p := pkgFile{ext: extOf(typ)}
	stem, ok := strings.CutSuffix(file, p.ext)
	if !ok {
		return p, false
	}
	i := strings.LastIndexByte(stem, '_')
	if i <= 0 {
		return p, false
	}
	p.name, p.version = stem[:i], stem[i+1:]
	return p, nameRE.MatchString(p.name) && versionRE.MatchString(p.version) && len(file) <= 255
}

// target is what a repository path names.
type target struct {
	dir     string // the contrib directory
	typ     string // its package type
	index   string // an index file name, when the path is an index
	pkg     pkgFile
	archive bool   // src/contrib/Archive/{name}/{file}
	meta    string // src/contrib/Meta/{file}
}

// parsePath classifies a repository path.
func parsePath(p string) (target, bool) {
	if rest, ok := strings.CutPrefix(p, "src/contrib/Archive/"); ok {
		name, file, ok := strings.Cut(rest, "/")
		if !ok || strings.Contains(file, "/") {
			return target{}, false
		}
		pf, ok := parseFile(file, typeSource)
		if !ok || pf.name != name {
			return target{}, false
		}
		return target{dir: "src/contrib", typ: typeSource, pkg: pf, archive: true}, true
	}
	if rest, ok := strings.CutPrefix(p, "src/contrib/Meta/"); ok {
		if rest == "" || strings.Contains(rest, "/") || !strings.HasSuffix(rest, ".rds") {
			return target{}, false
		}
		return target{dir: "src/contrib", typ: typeSource, meta: rest}, true
	}
	dir, file := path.Split(p)
	dir = strings.TrimSuffix(dir, "/")
	typ, ok := contribType(dir)
	if !ok {
		return target{}, false
	}
	if _, ok := indexFiles[file]; ok {
		return target{dir: dir, typ: typ, index: file}, true
	}
	pf, ok := parseFile(file, typ)
	if !ok {
		return target{}, false
	}
	return target{dir: dir, typ: typ, pkg: pf}, true
}

// assetPath is where a package is stored: archived source packages are
// stored next to the current ones, so every version is one path.
func (t target) assetPath() string {
	return t.dir + "/" + t.pkg.name + "_" + t.pkg.version + t.pkg.ext
}

// Format implements core.Format for CRAN repositories.
type Format struct{}

var _ core.Format = (*Format)(nil)

// New returns the CRAN format.
func New() *Format { return &Format{} }

// Name implements core.Format.
func (f *Format) Name() string { return Name }

// Validate implements core.Format: hosted and proxy repositories, no
// format settings, a proxy remote that is a repository root.
func (f *Format) Validate(repo *core.Repository) error {
	if repo.Format != Name {
		return fmt.Errorf("repository %q has format %q, not %s: %w", repo.Name, repo.Format, Name, core.ErrInvalid)
	}
	switch repo.Type {
	case core.RepoHosted, core.RepoProxy:
	case core.RepoGroup:
		return fmt.Errorf("repository %q: R combines repositories itself: list the hosted and proxy repositories in options(repos = ...) instead of a group: %w", repo.Name, core.ErrInvalid)
	default:
		return fmt.Errorf("repository %q: unknown type %q: %w", repo.Name, repo.Type, core.ErrInvalid)
	}
	for k := range repo.Config.Format {
		return fmt.Errorf("repository %q: unknown cran setting %q (cran repositories have none): %w", repo.Name, k, core.ErrInvalid)
	}
	if repo.Type == core.RepoProxy && repo.Config.Proxy != nil {
		u, err := url.Parse(repo.Config.Proxy.RemoteURL)
		if err != nil || u.RawQuery != "" || u.Fragment != "" || strings.Contains(strings.TrimSuffix(u.Path, "/"), "/src/contrib") ||
			strings.HasSuffix(strings.TrimSuffix(u.Path, "/"), "/contrib") {
			return fmt.Errorf("repository %q: remote_url must be a repository root such as %s, not its contrib directory: %w", repo.Name, DefaultRemoteURL, core.ErrInvalid)
		}
	}
	return nil
}

// Coordinates implements core.Format: {contrib}/{name}_{version}{ext}.
func (f *Format) Coordinates(a *core.Asset) core.Coordinates {
	c := core.Coordinates{Format: Name, Name: a.Path}
	if t, ok := parsePath(core.CleanPath(a.Path)); ok && t.index == "" && t.meta == "" {
		c.Name, c.Version = t.pkg.name, t.pkg.version
		c.Extra = map[string]string{"type": t.typ, "contrib": t.dir, "filename": path.Base(a.Path)}
	}
	return c
}

// Mount implements core.Format. Routes are relative to /repository/{repo}/.
func (f *Format) Mount(r chi.Router, deps core.Deps) {
	h := &handler{Base: repokit.NewBase(Name, deps, nil)}
	r.Get("/*", h.get)
	r.Head("/*", h.get)
	r.Put("/*", h.put)
}

type handler struct {
	*repokit.Base
}
