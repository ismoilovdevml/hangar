// Package ansible implements Ansible collections over the Galaxy v3 API, as
// read and written by ansible-galaxy collection install / publish.
//
// Routes, relative to /repository/{repo}/ (the v3 tree is also served under
// api/v3/, for clients configured with a URL ending in /api/):
//
//	GET  ""  and  api/                                   discovery: {"available_versions":{"v3":"v3/"}}
//	GET  v3/                                             {"published": ...}
//	GET  v3/collections/{ns}/{name}/                     collection summary
//	GET  v3/collections/{ns}/{name}/versions/            version list (limit, offset)
//	GET  v3/collections/{ns}/{name}/versions/{version}/  version document (download_url, sha256, dependencies)
//	POST v3/artifacts/collections/                       ansible-galaxy collection publish
//	GET  v3/imports/collections/{id}/                    the publish's import task, always completed
//	GET  download/{ns}-{name}-{version}.tar.gz           the collection tarball
//
// Hosted repositories store one component per version (namespace and name
// of the collection, the MANIFEST.json collection_info and requires_ansible
// as attributes) and one asset at
// collections/{ns}/{name}/{ns}-{name}-{version}.tar.gz. Every answer is
// rendered from the components, so deletes, cleanup policies and
// quarantine apply at once. Proxy repositories cache the remote's version
// lists and version documents under metadata/ (revalidated after the
// metadata TTL) and tarballs under the hosted layout (forever).
package ansible

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"
	"golang.org/x/sync/singleflight"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// Name is the format identifier stored in repositories.format.
const Name = "ansible"

// DefaultRemoteURL is the API root of the public Galaxy, the usual proxy remote.
const DefaultRemoteURL = "https://galaxy.ansible.com/api/"

// maxGroupDepth bounds nested group resolution.
const maxGroupDepth = 8

// Format implements core.Format for Ansible collections.
type Format struct{}

var (
	_ core.Format     = (*Format)(nil)
	_ core.Challenger = (*Format)(nil)
)

// New returns the ansible format.
func New() *Format { return &Format{} }

// Name implements core.Format.
func (f *Format) Name() string { return Name }

// Mount implements core.Format. Routes are relative to /repository/{repo}/.
func (f *Format) Mount(r chi.Router, deps core.Deps) {
	h := newHandler(deps)
	r.Get("/", h.discovery)
	r.Get("/api/", h.discovery)
	r.Get("/download/{file}", h.download)
	r.Head("/download/{file}", h.download)
	for _, mount := range []string{"v3", "api/v3"} {
		p := "/" + mount
		r.Get(p+"/", h.published)
		r.Get(p+"/collections/{ns}/{name}/", func(w http.ResponseWriter, r *http.Request) { h.collection(w, r, mount) })
		r.Get(p+"/collections/{ns}/{name}/versions/", func(w http.ResponseWriter, r *http.Request) { h.versionList(w, r, mount) })
		r.Get(p+"/collections/{ns}/{name}/versions/{version}/", func(w http.ResponseWriter, r *http.Request) { h.version(w, r, mount) })
		r.Post(p+"/artifacts/collections/", func(w http.ResponseWriter, r *http.Request) { h.publish(w, r, mount) })
		r.Get(p+"/imports/collections/{id}/", func(w http.ResponseWriter, r *http.Request) { h.importTask(w, r, mount) })
	}
}

// Challenge implements core.Challenger: the Galaxy v3 error document, which
// ansible-galaxy prints.
func (f *Format) Challenge(w http.ResponseWriter, r *http.Request, deps core.Deps, err error) {
	newHandler(deps).writeError(w, r, err)
}

// Validate implements core.Format. Ansible repositories have no format
// settings; a proxy's remote_url is a Galaxy server or its API root.
func (f *Format) Validate(repo *core.Repository) error {
	if repo.Format != Name {
		return fmt.Errorf("repository %q has format %q, not %s: %w", repo.Name, repo.Format, Name, core.ErrInvalid)
	}
	if !repo.Type.Valid() {
		return fmt.Errorf("repository %q: unknown type %q: %w", repo.Name, repo.Type, core.ErrInvalid)
	}
	for k := range repo.Config.Format {
		return fmt.Errorf("repository %q: unknown ansible setting %q (ansible repositories have none): %w", repo.Name, k, core.ErrInvalid)
	}
	if repo.Type == core.RepoProxy && repo.Config.Proxy != nil {
		u, err := url.Parse(repo.Config.Proxy.RemoteURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("repository %q: remote_url must be the http(s) URL of a Galaxy server or its API root (%s), without query: %w",
				repo.Name, DefaultRemoteURL, core.ErrInvalid)
		}
	}
	return nil
}

// Coordinates implements core.Format: namespace, name and version from the
// collections/{ns}/{name}/{ns}-{name}-{version}.tar.gz layout.
func (f *Format) Coordinates(a *core.Asset) core.Coordinates {
	c := core.Coordinates{Format: Name, Name: a.Path}
	parts := strings.Split(core.CleanPath(a.Path), "/")
	if len(parts) == 4 && parts[0] == "collections" {
		if ns, name, version, ok := parseArtifactFile(parts[3]); ok && ns == parts[1] && name == parts[2] {
			c.Namespace, c.Name, c.Version = ns, name, version
			c.Extra = map[string]string{"filename": parts[3]}
		}
	}
	return c
}

// handler carries the per-server state of the format.
type handler struct {
	deps core.Deps
	log  *slog.Logger

	flight singleflight.Group
	// locks serialise publishes of one collection on this node when
	// Deps.Locks is not set (single process).
	locks [64]sync.Mutex
}

func newHandler(deps core.Deps) *handler {
	log := deps.Logger
	if log == nil {
		log = slog.Default()
	}
	return &handler{deps: deps, log: log.With("format", Name)}
}

// repoPath is the absolute path of repo's root as clients address it
// (server.base_url's path included), without a trailing slash.
func (h *handler) repoPath(repo *core.Repository) string {
	p := ""
	if u, err := url.Parse(h.deps.BaseURL); err == nil {
		p = strings.TrimSuffix(u.Path, "/")
	}
	return p + "/repository/" + repo.Name
}

// v3Path is the absolute path of repo's v3 tree under mount ("v3" or
// "api/v3"), with a trailing slash.
func (h *handler) v3Path(repo *core.Repository, mount string) string {
	return h.repoPath(repo) + "/" + mount + "/"
}

// collectionHref is the absolute path of a collection's summary.
func (h *handler) collectionHref(repo *core.Repository, mount, ns, name string) string {
	return h.v3Path(repo, mount) + "collections/" + ns + "/" + name + "/"
}

// downloadURL is the absolute URL of a version's tarball. ansible-galaxy
// resolves it against the server URL, so it carries scheme and host.
func (h *handler) downloadURL(repo *core.Repository, ns, name, version string) string {
	return strings.TrimSuffix(h.deps.BaseURL, "/") + "/repository/" + repo.Name + "/download/" + ArtifactFile(ns, name, version)
}
