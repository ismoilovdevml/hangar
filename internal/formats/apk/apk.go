// Package apk implements Alpine Linux package repositories (apk-tools 2 and
// 3, as Alpine 3.x and docker builds FROM alpine use them) for hosted and
// proxy repositories, served under /repository/{repo}/.
//
// Routes, relative to the repository root:
//
//	GET  [{dir}/]{arch}/APKINDEX.tar.gz   the index of an architecture directory
//	GET  [{dir}/]{arch}/Packages.adb      proxies: the apk-tools 3 index, passed through
//	GET  [{dir}/]{arch}/{name}-{ver}.apk  a package
//	GET  keys/{key file}                  hosted: the public key that signs the indexes
//	PUT  [{dir}/]{arch}/{name}-{ver}.apk  upload a package (hosted; curl -T)
//
// A line of /etc/apk/repositories is the repository URL followed by {dir}
// (https://{host}/repository/alpine/v3.25/main for a proxy of
// https://cdn.alpinelinux.org/); apk appends /{arch}/APKINDEX.tar.gz.
//
// A proxy passes the remote's indexes through (signed by the remote, so
// clients keep the distribution's keys), cached for the metadata TTL and
// served stale while the remote fails, and caches each package on first
// download: refused when its .PKGINFO does not match its file name and
// directory, or when its control checksum differs from the one the cached
// index lists.
//
// A hosted repository generates each directory's APKINDEX.tar.gz from the
// stored packages' .PKGINFO and control checksums, without quarantined
// packages, signed with the repository's RSA key (the signing service's
// key, always RSA for apk). Clients install the public key once into
// /etc/apk/keys under the name the signature names. Groups are not offered:
// apk reads every line of /etc/apk/repositories itself.
package apk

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
	"github.com/ismoilovdevml/hangar/internal/signing"
)

// Name is the format identifier stored in repositories.format.
const Name = "apk"

// DefaultRemoteURL is Alpine's CDN; the branch and repository are the path
// clients add (v3.25/main, edge/community).
const DefaultRemoteURL = "https://cdn.alpinelinux.org/"

// DefaultMetadataTTL applies when a proxy leaves MetadataTTL at zero.
const DefaultMetadataTTL = 30 * time.Minute

const (
	// maxPackageBytes bounds an uploaded or proxied package.
	maxPackageBytes = 2 << 30
	// maxIndexBytes bounds a proxied index.
	maxIndexBytes = 256 << 20
)

// Asset attributes.
const (
	attrPkgInfo  = "pkginfo"  // the .PKGINFO fields
	attrChecksum = "checksum" // the control segment checksum (APKINDEX C:)
	attrArch     = "arch"     // the architecture directory
)

// indexFiles are the index files of an architecture directory.
var indexFiles = map[string]string{
	"APKINDEX.tar.gz": "application/gzip",
	"Packages.adb":    "application/octet-stream",
}

var (
	archRE    = regexp.MustCompile(`^[a-z0-9_]+$`)
	segmentRE = regexp.MustCompile(`^[A-Za-z0-9._+-]+$`)
	fileRE    = regexp.MustCompile(`^[A-Za-z0-9._+-]+-[0-9][^/-]*-r[0-9]+\.apk$`)
)

// pkgFile is a package path: [{dir}/]{arch}/{file}.
type pkgFile struct {
	dir, arch, file string
}

// target is what a repository path names.
type target struct {
	pkgFile
	index string // an index file name, when the path is an index
	key   string // keys/{key}, when the path is a key
}

// parsePath classifies a repository path.
func parsePath(p string) (target, bool) {
	if k, ok := strings.CutPrefix(p, "keys/"); ok {
		return target{key: k}, k != "" && !strings.Contains(k, "/")
	}
	rest, file := path.Split(p)
	rest = strings.TrimSuffix(rest, "/")
	dir, arch := path.Split(rest)
	dir = strings.TrimSuffix(dir, "/")
	if !archRE.MatchString(arch) {
		return target{}, false
	}
	if dir != "" {
		for _, s := range strings.Split(dir, "/") {
			if !segmentRE.MatchString(s) || s == "." || s == ".." {
				return target{}, false
			}
		}
	}
	t := target{pkgFile: pkgFile{dir: dir, arch: arch, file: file}}
	if _, ok := indexFiles[file]; ok {
		t.index = file
		return t, true
	}
	return t, fileRE.MatchString(file) && len(file) <= 255
}

// dirPath is the repository path of an architecture directory.
func (p pkgFile) dirPath() string {
	if p.dir == "" {
		return p.arch
	}
	return p.dir + "/" + p.arch
}

// splitFile splits {name}-{version}.apk; apk versions end in -r{n}, so the
// version is the last two dash-separated parts.
func splitFile(file string) (name, version string, ok bool) {
	stem := strings.TrimSuffix(file, ".apk")
	i := strings.LastIndexByte(stem, '-')
	if i <= 0 {
		return "", "", false
	}
	j := strings.LastIndexByte(stem[:i], '-')
	if j <= 0 {
		return "", "", false
	}
	return stem[:j], stem[j+1:], true
}

// Format implements core.Format for Alpine repositories.
type Format struct {
	signer signing.Signer
}

var _ core.Format = (*Format)(nil)

// New returns the apk format; signer provides the RSA keys that sign hosted
// indexes (nil: hosted indexes cannot be served).
func New(signer signing.Signer) *Format { return &Format{signer: signer} }

// Name implements core.Format.
func (f *Format) Name() string { return Name }

// Validate implements core.Format: hosted and proxy repositories, no format
// settings, a proxy remote that is a mirror root.
func (f *Format) Validate(repo *core.Repository) error {
	if repo.Format != Name {
		return fmt.Errorf("repository %q has format %q, not %s: %w", repo.Name, repo.Format, Name, core.ErrInvalid)
	}
	switch repo.Type {
	case core.RepoHosted, core.RepoProxy:
	case core.RepoGroup:
		return fmt.Errorf("repository %q: apk reads every line of /etc/apk/repositories itself: list the hosted and proxy repositories there instead of a group: %w", repo.Name, core.ErrInvalid)
	default:
		return fmt.Errorf("repository %q: unknown type %q: %w", repo.Name, repo.Type, core.ErrInvalid)
	}
	for k := range repo.Config.Format {
		return fmt.Errorf("repository %q: unknown apk setting %q (apk repositories have none; each signs with its own RSA key): %w", repo.Name, k, core.ErrInvalid)
	}
	if repo.Type == core.RepoProxy && repo.Config.Proxy != nil {
		u, err := url.Parse(repo.Config.Proxy.RemoteURL)
		if err != nil || u.RawQuery != "" || u.Fragment != "" || strings.HasSuffix(u.Path, ".tar.gz") {
			return fmt.Errorf("repository %q: remote_url must be a mirror root such as %s: %w", repo.Name, DefaultRemoteURL, core.ErrInvalid)
		}
	}
	return nil
}

// Coordinates implements core.Format: [{dir}/]{arch}/{name}-{version}.apk.
func (f *Format) Coordinates(a *core.Asset) core.Coordinates {
	c := core.Coordinates{Format: Name, Name: a.Path}
	t, ok := parsePath(core.CleanPath(a.Path))
	if !ok || t.index != "" || t.key != "" {
		return c
	}
	if name, version, ok := splitFile(t.file); ok {
		c.Name, c.Version = name, version
		c.Extra = map[string]string{"arch": t.arch, "dir": t.dir, "filename": t.file}
	}
	return c
}

// Mount implements core.Format. Routes are relative to /repository/{repo}/.
func (f *Format) Mount(r chi.Router, deps core.Deps) {
	h := &handler{Base: repokit.NewBase(Name, deps, f.signer), indexes: map[string]map[string]string{}}
	r.Get("/*", h.get)
	r.Head("/*", h.get)
	r.Put("/*", h.put)
}
