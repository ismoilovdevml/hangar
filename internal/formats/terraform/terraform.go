// Package terraform implements Terraform and OpenTofu registries: providers
// through the provider network mirror protocol, modules through the module
// registry protocol.
//
// Routes, relative to /repository/{repo}/:
//
//	GET providers/{hostname}/{namespace}/{type}/index.json        versions (network mirror)
//	GET providers/{hostname}/{namespace}/{type}/{version}.json    archives of a version
//	GET providers/{hostname}/{namespace}/{type}/{version}/{file}  archive download
//	PUT providers/{hostname}/{namespace}/{type}/{version}/{file}  upload an archive (hosted)
//	GET v1/modules/{namespace}/{name}/{system}/versions           module versions
//	GET v1/modules/{namespace}/{name}/{system}/{version}/download 204 + X-Terraform-Get
//	GET v1/modules/{namespace}/{name}/{system}/{version}.tar.gz   module archive
//	PUT v1/modules/{namespace}/{name}/{system}/{version}          upload a module (hosted)
//
// Module addresses need service discovery at the host root, so the format
// also mounts /.well-known/terraform.json and /terraform/modules/v1/, which
// takes the repository from the namespace as Artifactory does:
// hangar.example.com/<repo>__<namespace>/<name>/<system>.
//
// Terraform downloads archives without credentials. Archive URLs of a
// repository without anonymous read are therefore signed: they carry the
// caller's identity, an expiry and an HMAC, and the download re-checks the
// account and its read privilege.
//
// Storage: a provider version is one component (namespace
// "<hostname>/<namespace>", name "<type>") with one asset per platform
// archive at providers/<hostname>/<namespace>/<type>/<version>/<file>; a
// module version is one component (namespace "<namespace>", name
// "<name>/<system>") with its archive at
// v1/modules/<namespace>/<name>/<system>/<version>.tar.gz. Proxy
// repositories cache provider metadata under providers/.../_meta/.
package terraform

import (
	"context"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/sync/singleflight"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// Name is the format identifier stored in repositories.format.
const Name = "terraform"

// Asset kinds of the attributes "kind" of components.
const (
	kindProvider = "provider"
	kindModule   = "module"
)

// DefaultRemoteURL is the provider registry a proxy uses when its
// remote_url names no other: registry.terraform.io or registry.opentofu.org.
const DefaultRemoteURL = "https://registry.terraform.io"

// DefaultMetadataTTL applies when a proxy repository leaves
// ProxyConfig.MetadataTTL at zero: how long a provider's version list is
// served before the remote is asked again. A version's archives never
// change, so their metadata is kept.
const DefaultMetadataTTL = 30 * time.Minute

// DefaultDownloadHosts are the hosts a proxy downloads provider archives
// and their checksums from, besides the remote's own.
var DefaultDownloadHosts = []string{"releases.hashicorp.com", "github.com", ".githubusercontent.com"}

// Config is the format-specific repository configuration (RepoConfig.Format).
type Config struct {
	// DownloadHosts lists the hosts (host, host:port or ".domain") a proxy
	// may download provider archives, SHA256SUMS files and signatures from
	// when the registry points elsewhere. Empty means DefaultDownloadHosts.
	DownloadHosts []string `json:"download_hosts,omitempty"`
}

// Options configures the format.
type Options struct {
	// Key signs archive URLs. Every node of a cluster must use the same
	// key; the server derives it from security.secret_key. Empty takes a
	// random key, which only one node can verify.
	Key []byte
	// Reload rebuilds the principal a signed URL was issued to from current
	// account data (auth.Service.ReloadPrincipal), so a disabled account or
	// a revoked token ends access before the URL expires. Nil trusts the
	// identity in the URL until it expires (tests).
	Reload func(ctx context.Context, p *core.Principal) (*core.Principal, error)
	// URLTTL is how long a signed archive URL is valid. Zero means 15 minutes.
	URLTTL time.Duration
	// Now is the clock (tests).
	Now func() time.Time
}

// DeriveKey derives the archive URL signing key from a server secret
// (security.secret_key, or docker.token_key without one), so every node
// agrees without another setting.
func DeriveKey(secret []byte) ([]byte, error) {
	return hkdf.Key(sha256.New, secret, nil, "hangar terraform archive urls v1", 32)
}

// Format implements core.Format and core.RootMounter.
type Format struct {
	opts Options
	// forward serves a request as one for a repository path (set by
	// formats.Mount through SetForward before any request).
	forward func(w http.ResponseWriter, r *http.Request, repo, rest string)
}

var (
	_ core.Format      = (*Format)(nil)
	_ core.RootMounter = (*Format)(nil)
	_ core.Challenger  = (*Format)(nil)
)

// New returns the format with default options (a random signing key).
func New() *Format { return NewWithOptions(Options{}) }

// NewWithOptions returns the format configured by o.
func NewWithOptions(o Options) *Format {
	if len(o.Key) == 0 {
		o.Key = make([]byte, 32)
		_, _ = rand.Read(o.Key)
	}
	if o.URLTTL <= 0 {
		o.URLTTL = 15 * time.Minute
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Format{opts: o}
}

// Name implements core.Format.
func (f *Format) Name() string { return Name }

// handler carries the per-server state of the format.
type handler struct {
	deps   core.Deps
	log    *slog.Logger
	opts   Options
	flight singleflight.Group
}

func (f *Format) handler(deps core.Deps) *handler {
	log := deps.Logger
	if log == nil {
		log = slog.Default()
	}
	return &handler{deps: deps, log: log, opts: f.opts}
}

// Mount implements core.Format. Routes are relative to /repository/{repo}/.
func (f *Format) Mount(r chi.Router, deps core.Deps) {
	h := f.handler(deps)
	r.Get("/providers/{hostname}/{namespace}/{type}/index.json", h.providerIndex)
	r.Get("/providers/{hostname}/{namespace}/{type}/{file}", h.providerVersion)
	r.Get("/providers/{hostname}/{namespace}/{type}/{version}/{file}", h.providerArchive)
	r.Head("/providers/{hostname}/{namespace}/{type}/{version}/{file}", h.providerArchive)
	r.Put("/providers/{hostname}/{namespace}/{type}/{version}/{file}", h.providerUpload)
	r.Get("/v1/modules/{namespace}/{name}/{system}/versions", h.moduleVersions)
	r.Get("/v1/modules/{namespace}/{name}/{system}/{version}/download", h.moduleDownload)
	r.Get("/v1/modules/{namespace}/{name}/{system}/{file}", h.moduleArchive)
	r.Head("/v1/modules/{namespace}/{name}/{system}/{file}", h.moduleArchive)
	// {file} is the version here; chi needs one wildcard name per position.
	r.Put("/v1/modules/{namespace}/{name}/{system}/{file}", h.moduleUpload)
}

// MountRoot implements core.RootMounter: service discovery and module
// addresses at the host root, which re-enter the repository routes.
func (f *Format) MountRoot(r chi.Router, deps core.Deps) {
	h := f.handler(deps)
	r.Get("/.well-known/terraform.json", h.discovery)
	r.Get(rootModulesPath+"*", func(w http.ResponseWriter, req *http.Request) { f.rootModules(w, req, h) })
}

// SetForward implements formats.Forwarder.
func (f *Format) SetForward(fn func(w http.ResponseWriter, r *http.Request, repo, rest string)) {
	f.forward = fn
}

// Challenge implements core.Challenger.
func (f *Format) Challenge(w http.ResponseWriter, r *http.Request, deps core.Deps, err error) {
	f.handler(deps).writeError(w, r, err)
}

// Validate implements core.Format.
func (f *Format) Validate(repo *core.Repository) error {
	if repo.Format != Name {
		return fmt.Errorf("repository %q has format %q, not %s: %w", repo.Name, repo.Format, Name, core.ErrInvalid)
	}
	if strings.Contains(repo.Name, "__") {
		return fmt.Errorf("repository %q: a Terraform repository name may not contain \"__\", which separates it from the module namespace: %w", repo.Name, core.ErrInvalid)
	}
	var cfg Config
	if err := repo.Config.DecodeFormat(&cfg); err != nil {
		return fmt.Errorf("repository %q: %w", repo.Name, err)
	}
	for _, h := range cfg.DownloadHosts {
		if h == "" || strings.ContainsAny(h, "/?#@ ") {
			return fmt.Errorf("repository %q: download_hosts entry %q must be a host name: %w", repo.Name, h, core.ErrInvalid)
		}
	}
	return nil
}

// Coordinates implements core.Format.
func (f *Format) Coordinates(a *core.Asset) core.Coordinates {
	c := core.Coordinates{Format: Name, Name: a.Path}
	parts := strings.Split(core.CleanPath(a.Path), "/")
	switch {
	case len(parts) == 6 && parts[0] == "providers":
		c.Namespace, c.Name, c.Version = parts[1]+"/"+parts[2], parts[3], parts[4]
		if p, ok := parseArchiveName(parts[5], parts[3], parts[4]); ok {
			c.Extra = map[string]string{"platform": p}
		}
	case len(parts) == 6 && parts[0] == "v1" && parts[1] == "modules":
		c.Namespace, c.Name = parts[2], parts[3]+"/"+parts[4]
		c.Version = strings.TrimSuffix(parts[5], moduleArchiveSuffix)
	}
	return c
}
