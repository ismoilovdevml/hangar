// Package composer implements Composer repositories for PHP
// (https://getcomposer.org/doc/05-repositories.md#composer) for hosted,
// proxy and group repositories, served under /repository/{repo}/.
//
// Routes, relative to the repository root:
//
//	GET packages.json                                      repository root (metadata-url)
//	GET p2/{vendor}/{package}.json                         tagged versions (Composer 2 metadata)
//	GET p2/{vendor}/{package}~dev.json                     dev versions (branches)
//	GET dists/{vendor}/{package}/{version}/{ref}.{zip|tar} a version's archive
//	PUT packages/upload/{vendor}/{package}/{version}       upload a zip (Nexus compatible)
//
// Clients point at the repository with a "composer" repository of url
// https://host/repository/{repo} and credentials in auth.json (http-basic,
// or a bearer token).
//
// Component model: one component per package version (namespace the
// vendor, name the package, version as given) holding its archive at
// dists/{vendor}/{package}/{version}/package.zip (a proxy's at
// .../{reference}.{zip|tar}, as the remote names it). A hosted version's
// attributes keep the composer.json of the upload, the archive's sha1
// (Composer's "shasum", also its dist reference) and its license.
//
// Proxy repositories (repo.packagist.org, or any Composer 2 repository)
// fetch a package's metadata on demand, cached for the metadata TTL and
// served stale while the remote fails; every dist URL is rewritten to the
// layout above and the archive is fetched from the original URL (GitHub,
// GitLab, Bitbucket or the remote) on the first download and cached
// forever. GitHub API zipball URLs are fetched from codeload.github.com,
// which is not rate limited. Groups merge the versions of their members,
// the first member winning per version.
package composer

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats/internal/repokit"
	"github.com/ismoilovdevml/hangar/internal/routing"
)

// Name is the format identifier stored in repositories.format.
const Name = "composer"

// DefaultRemoteURL is the remote a proxy uses for Packagist.
const DefaultRemoteURL = "https://repo.packagist.org"

// DefaultMetadataTTL applies when a proxy leaves MetadataTTL at zero.
const DefaultMetadataTTL = 10 * time.Minute

// DefaultDistHosts are the hosts, besides the remote's own and the
// repository's related_hosts, a proxy downloads archives from: where
// Packagist's dist URLs point.
var DefaultDistHosts = []string{"codeload.github.com", "api.github.com", "github.com", "gitlab.com", "bitbucket.org", ".packagist.org"}

const (
	// maxArchiveBytes bounds an uploaded or proxied archive.
	maxArchiveBytes = 512 << 20
	// maxMetadataBytes bounds a package's metadata document.
	maxMetadataBytes = 64 << 20
	// maxManifestBytes bounds composer.json in an archive.
	maxManifestBytes = 1 << 20

	contentTypeJSON = "application/json"
	contentTypeZip  = "application/zip"
)

// Component attributes.
const (
	attrManifest = "composer"  // the composer.json of a hosted upload
	attrShasum   = "shasum"    // sha1 hex of the archive
	attrRef      = "reference" // dist reference
	attrDistType = "dist_type" // zip or tar
)

var (
	// packageRE is Composer's package name pattern (vendor/package).
	packageRE = regexp.MustCompile(`^[a-z0-9]([_.-]?[a-z0-9]+)*/[a-z0-9](([_.]|-{1,2})?[a-z0-9]+)*$`)
	// versionRE bounds the versions this server stores.
	versionRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+/-]{0,99}$`)
	// refRE bounds dist references (commit hashes, sha1s).
	refRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
)

// Format implements core.Format for Composer.
type Format struct {
	now func() time.Time
}

var (
	_ core.Format     = (*Format)(nil)
	_ core.Challenger = (*Format)(nil)
)

// New returns the Composer format.
func New() *Format { return &Format{now: time.Now} }

// Name implements core.Format.
func (f *Format) Name() string { return Name }

// Challenge implements core.Challenger.
func (f *Format) Challenge(w http.ResponseWriter, r *http.Request, deps core.Deps, err error) {
	newHandler(deps, f.now).fail(w, r, err)
}

// Validate implements core.Format. Composer repositories take no format
// settings.
func (f *Format) Validate(repo *core.Repository) error {
	if repo.Format != Name {
		return fmt.Errorf("repository %q has format %q, not %s: %w", repo.Name, repo.Format, Name, core.ErrInvalid)
	}
	if !repo.Type.Valid() {
		return fmt.Errorf("repository %q: unknown type %q: %w", repo.Name, repo.Type, core.ErrInvalid)
	}
	for k := range repo.Config.Format {
		return fmt.Errorf("repository %q: unknown composer setting %q (composer repositories have none): %w", repo.Name, k, core.ErrInvalid)
	}
	if repo.Type == core.RepoProxy && repo.Config.Proxy != nil {
		u, err := url.Parse(repo.Config.Proxy.RemoteURL)
		if err != nil || u.RawQuery != "" || u.Fragment != "" || strings.HasSuffix(u.Path, ".json") {
			return fmt.Errorf("repository %q: remote_url must be a Composer repository root such as %s, without packages.json or a query: %w", repo.Name, DefaultRemoteURL, core.ErrInvalid)
		}
	}
	return nil
}

// Coordinates implements core.Format: dists/{vendor}/{package}/{version}/{file}.
func (f *Format) Coordinates(a *core.Asset) core.Coordinates {
	c := core.Coordinates{Format: Name, Name: a.Path}
	parts := strings.Split(core.CleanPath(a.Path), "/")
	if len(parts) == 5 && parts[0] == "dists" {
		v, err := url.PathUnescape(parts[3])
		if err != nil {
			v = parts[3]
		}
		c.Namespace, c.Name, c.Version = parts[1], parts[2], v
		c.Extra = map[string]string{"filename": parts[4]}
	}
	return c
}

// Mount implements core.Format. Routes are relative to /repository/{repo}/.
func (f *Format) Mount(r chi.Router, deps core.Deps) {
	h := newHandler(deps, f.now)
	get := func(pattern string, fn http.HandlerFunc) {
		r.Get(pattern, fn)
		r.Head(pattern, fn)
	}
	get("/packages.json", h.serveRoot)
	get("/p2/{vendor}/{file}", h.serveMetadata)
	get("/dists/{vendor}/{package}/{version}/{file}", h.serveDist)
	r.Put("/packages/upload/{vendor}/{package}/{version}", h.upload)
}

type handler struct {
	*repokit.Base
}

func newHandler(deps core.Deps, now func() time.Time) *handler {
	b := repokit.NewBase(Name, deps, nil)
	if now != nil {
		b.Now = now
	}
	return &handler{Base: b}
}

// read authorizes a read of the request's repository.
func (h *handler) read(w http.ResponseWriter, r *http.Request) (*core.Repository, *http.Request, bool) {
	repo := core.RepositoryFrom(r.Context())
	if repo == nil {
		h.fail(w, r, fmt.Errorf("no repository: %w", core.ErrNotFound))
		return nil, r, false
	}
	r, ok := h.authorize(w, r, repo, core.ActionRead)
	return repo, r, ok
}

func (h *handler) authorize(w http.ResponseWriter, r *http.Request, repo *core.Repository, action core.Action) (*http.Request, bool) {
	ctx := r.Context()
	p, err := h.Deps.Auth.Authenticate(ctx, core.CredentialsFromRequest(r))
	if err == nil {
		err = h.Deps.AuthZ.Authorize(ctx, p, action, core.RepoResource(repo.Name))
	}
	if err != nil {
		h.fail(w, r, err)
		return r, false
	}
	ctx = core.WithPrincipal(ctx, p)
	if action == core.ActionRead && repo.Type == core.RepoGroup {
		ctx = core.WithAccessVia(ctx, repo.Name)
	}
	return r.WithContext(ctx), true
}

// fail answers with Composer's JSON error document; Composer prints the
// status and, for 401, asks for credentials (auth.json http-basic).
func (h *handler) fail(w http.ResponseWriter, r *http.Request, err error) {
	if core.AnswerClientGone(w, r, h.Log, err) {
		return
	}
	err = routing.Annotate(r.Context(), err)
	code := core.HTTPStatus(err)
	msg := err.Error()
	switch {
	case code == http.StatusUnauthorized:
		w.Header().Set("WWW-Authenticate", `Basic realm="Hangar"`)
		msg = "authentication required: put a Hangar token in auth.json (http-basic or bearer)"
	case code == http.StatusForbidden && !errors.Is(err, core.ErrQuarantined) && !errors.Is(err, core.ErrRoutingBlocked):
		msg = "access denied"
	case code == http.StatusTooManyRequests:
		h.Log.WarnContext(r.Context(), "composer upstream rate limited", "path", r.URL.Path, "err", err)
		core.SetRetryAfter(w.Header(), err)
	case code >= http.StatusInternalServerError && code != http.StatusBadGateway && code != http.StatusServiceUnavailable && code != http.StatusNotImplemented:
		h.Log.ErrorContext(r.Context(), "composer request failed", "method", r.Method, "path", r.URL.Path, "err", err)
		msg = "internal error"
	}
	writeJSON(w, code, map[string]any{"status": "error", "message": msg})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", contentTypeJSON)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// repoURL is repo's client URL without a trailing slash.
func (h *handler) repoURL(repo *core.Repository) string {
	return strings.TrimSuffix(h.RepoURL(repo), "/")
}

// distPath is the repository path of a version's archive.
func distPath(name, version, ref, typ string) string {
	vendor, pkg, _ := strings.Cut(name, "/")
	ext := "zip"
	if typ == "tar" {
		ext = "tar"
	}
	return "dists/" + vendor + "/" + pkg + "/" + url.PathEscape(version) + "/" + ref + "." + ext
}

// hostedFile names a hosted version's archive (its dist reference is the
// archive's sha1, in the metadata).
const hostedFile = "package"

// devVersion reports a branch version, listed in the ~dev metadata file.
func devVersion(v string) bool {
	return strings.HasPrefix(v, "dev-") || strings.HasSuffix(v, "-dev")
}

// serveRoot serves packages.json: where the per-package metadata is.
func (h *handler) serveRoot(w http.ResponseWriter, r *http.Request) {
	repo, r, ok := h.read(w, r)
	if !ok {
		return
	}
	root := map[string]any{
		"packages":     []any{},
		"metadata-url": h.repoURL(repo) + "/p2/%package%.json",
	}
	// A repository that holds only its own packages lists them, so Composer
	// does not ask it for every other dependency.
	if names, ok, err := h.availablePackages(r.Context(), repo); err != nil {
		h.fail(w, r, err)
		return
	} else if ok {
		root["available-packages"] = names
	}
	writeJSON(w, http.StatusOK, root)
}

// serveMetadata serves p2/{vendor}/{package}.json and ~dev.json.
func (h *handler) serveMetadata(w http.ResponseWriter, r *http.Request) {
	repo, r, ok := h.read(w, r)
	if !ok {
		return
	}
	file := chi.URLParam(r, "file")
	base, ok := strings.CutSuffix(file, ".json")
	dev := false
	if b, isDev := strings.CutSuffix(base, "~dev"); isDev {
		base, dev = b, true
	}
	name := strings.ToLower(chi.URLParam(r, "vendor") + "/" + base)
	if !ok || !packageRE.MatchString(name) {
		h.fail(w, r, fmt.Errorf("%s is no package metadata path: %w", r.URL.Path, core.ErrNotFound))
		return
	}
	versions, err := h.versionsOf(r.Context(), repo, name, dev)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"packages": map[string]any{name: versions}})
}
