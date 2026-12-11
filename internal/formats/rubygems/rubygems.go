// Package rubygems implements RubyGems repositories for Ruby (gem and
// Bundler) for hosted, proxy and group repositories, served under
// /repository/{repo}/.
//
// Routes, relative to the repository root:
//
//	GET    versions                                 compact index: every gem and its versions
//	GET    info/{name}                              compact index: a gem's versions and dependencies
//	GET    names                                    compact index: every gem name
//	GET    gems/{name}-{version}[-{platform}].gem   a gem
//	POST   api/v1/gems                              gem push (the .gem as the body)
//	DELETE api/v1/gems/yank                         gem yank (gem_name, version, platform)
//	GET    quick/Marshal.4.8/{file}.gemspec.rz       proxies only: passed through
//	GET    specs.4.8.gz, latest_specs.4.8.gz,
//	       prerelease_specs.4.8.gz                  proxies only: passed through
//
// Bundler, and RubyGems 4 (gem install), resolve and install from the
// compact index alone; older RubyGems also read the Marshal indexes, which
// only proxies serve (passed through from the remote). Clients send HTTP
// Basic credentials (bundle config, a source URL with user:token) or, for
// gem push and yank, the token itself as the Authorization header
// (GEM_HOST_API_KEY).
//
// Component model: one component per gem version and platform (name the
// gem, version "1.0.0" or "1.0.0-java"), holding its .gem at gems/{file}.
// A hosted version's attributes keep what the index needs (runtime
// dependencies, required Ruby and RubyGems versions, the sha256), its
// licenses and summary.
//
// Proxies (https://rubygems.org) pass the compact index through, cached for
// the metadata TTL and served stale while the remote fails, and cache gems
// forever; a gem is checked against the sha256 its info file lists. Groups
// serve the first proxy member's index with the hosted members' gems added
// (a gem in both gets the versions of both, the first member winning per
// version).
package rubygems

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats/internal/repokit"
	"github.com/ismoilovdevml/hangar/internal/routing"
)

// Name is the format identifier stored in repositories.format.
const Name = "rubygems"

// DefaultRemoteURL is the remote a proxy of rubygems.org uses.
const DefaultRemoteURL = "https://rubygems.org"

// DefaultMetadataTTL applies when a proxy leaves MetadataTTL at zero.
const DefaultMetadataTTL = 10 * time.Minute

// DefaultGemHosts are the hosts, besides the remote's own, a proxy follows
// gem downloads to (rubygems.org redirects to its CDN).
var DefaultGemHosts = []string{".rubygems.org"}

const (
	contentTypeText = "text/plain; charset=utf-8"
	contentTypeGem  = "application/octet-stream"
	// maxIndexBytes bounds a remote's compact index file (rubygems.org's
	// versions file is tens of MB).
	maxIndexBytes = 256 << 20
)

// Component attributes.
const (
	attrDeps     = "dependencies"      // runtime: [{name, requirements}]
	attrRuby     = "required_ruby"     // [">= 2.7"]
	attrRubyGems = "required_rubygems" // [">= 1.3.6"]
	attrChecksum = "sha256"            // of the .gem
	attrPlatform = "platform"          // "ruby", "java", ...
	attrDevDeps  = "development_dependencies"
)

// Format implements core.Format.
type Format struct {
	now func() time.Time
}

var (
	_ core.Format     = (*Format)(nil)
	_ core.Challenger = (*Format)(nil)
)

// New returns the RubyGems format.
func New() *Format { return &Format{now: time.Now} }

// Name implements core.Format.
func (f *Format) Name() string { return Name }

// Challenge implements core.Challenger.
func (f *Format) Challenge(w http.ResponseWriter, r *http.Request, deps core.Deps, err error) {
	newHandler(deps, f.now).fail(w, r, err)
}

// Validate implements core.Format: no format settings.
func (f *Format) Validate(repo *core.Repository) error {
	if repo.Format != Name {
		return fmt.Errorf("repository %q has format %q, not %s: %w", repo.Name, repo.Format, Name, core.ErrInvalid)
	}
	if !repo.Type.Valid() {
		return fmt.Errorf("repository %q: unknown type %q: %w", repo.Name, repo.Type, core.ErrInvalid)
	}
	for k := range repo.Config.Format {
		return fmt.Errorf("repository %q: unknown rubygems setting %q (rubygems repositories have none): %w", repo.Name, k, core.ErrInvalid)
	}
	if repo.Type == core.RepoProxy && repo.Config.Proxy != nil {
		u, err := url.Parse(repo.Config.Proxy.RemoteURL)
		if err != nil || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("repository %q: remote_url must be a gem server such as %s, without a query: %w", repo.Name, DefaultRemoteURL, core.ErrInvalid)
		}
	}
	return nil
}

// Coordinates implements core.Format: gems/{name}-{version}.gem.
func (f *Format) Coordinates(a *core.Asset) core.Coordinates {
	c := core.Coordinates{Format: Name, Name: a.Path}
	if file, ok := strings.CutPrefix(core.CleanPath(a.Path), "gems/"); ok && strings.HasSuffix(file, ".gem") {
		if name, full, ok := splitFile(strings.TrimSuffix(file, ".gem")); ok {
			c.Name, c.Version = name, full
			c.Extra = map[string]string{"filename": file}
		}
	}
	return c
}

// splitFile splits "name-1.0.0[-platform]" at the first "-" followed by a
// digit. Gem names with such a dash are resolved with the index instead
// (candidates).
func splitFile(base string) (name, full string, ok bool) {
	for i := 1; i < len(base)-1; i++ {
		if base[i] == '-' && base[i+1] >= '0' && base[i+1] <= '9' {
			return base[:i], base[i+1:], true
		}
	}
	return "", "", false
}

// candidates are the ways to split "name-version[-platform]": a gem name
// may itself have a dash followed by a digit.
func candidates(base string) [][2]string {
	var out [][2]string
	for i := 1; i < len(base)-1; i++ {
		if base[i] == '-' && base[i+1] >= '0' && base[i+1] <= '9' {
			out = append(out, [2]string{base[:i], base[i+1:]})
		}
	}
	return out
}

// Mount implements core.Format.
func (f *Format) Mount(r chi.Router, deps core.Deps) {
	h := newHandler(deps, f.now)
	get := func(pattern string, fn http.HandlerFunc) {
		r.Get(pattern, fn)
		r.Head(pattern, fn)
	}
	get("/versions", h.serveVersions)
	get("/names", h.serveNames)
	get("/info/{name}", h.serveInfo)
	get("/gems/{file}", h.serveGem)
	get("/quick/Marshal.4.8/{file}", h.passThrough)
	get("/{specs:(?:latest_|prerelease_)?specs\\.4\\.8\\.gz}", h.passThrough)
	r.Post("/api/v1/gems", h.push)
	r.Delete("/api/v1/gems/yank", h.yank)
}

type handler struct {
	*repokit.Base
	now func() time.Time
}

func newHandler(deps core.Deps, now func() time.Time) *handler {
	b := repokit.NewBase(Name, deps, nil)
	if now == nil {
		now = time.Now
	}
	b.Now = now
	return &handler{Base: b, now: now}
}

// credentials reads Basic or Bearer credentials, or the token as the whole
// Authorization header (gem push and yank with GEM_HOST_API_KEY).
func credentials(r *http.Request) core.Credentials {
	if c := core.CredentialsFromRequest(r); !c.Empty() {
		return c
	}
	v := strings.TrimSpace(r.Header.Get("Authorization"))
	if v == "" || strings.ContainsAny(v, " \t") {
		return core.Credentials{}
	}
	return core.Credentials{Token: v}
}

// authorize authenticates r and checks action on repo.
func (h *handler) authorize(w http.ResponseWriter, r *http.Request, repo *core.Repository, action core.Action) (*http.Request, bool) {
	ctx := r.Context()
	p, err := h.Deps.Auth.Authenticate(ctx, credentials(r))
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

func (h *handler) read(w http.ResponseWriter, r *http.Request) (*core.Repository, *http.Request, bool) {
	repo := core.RepositoryFrom(r.Context())
	if repo == nil {
		h.fail(w, r, fmt.Errorf("no repository: %w", core.ErrNotFound))
		return nil, r, false
	}
	r, ok := h.authorize(w, r, repo, core.ActionRead)
	return repo, r, ok
}

// fail answers with a plain-text message, which gem and bundle print.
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
		msg = "authentication required: a Hangar token as the password of the source (bundle config), or GEM_HOST_API_KEY for gem push"
	case code == http.StatusForbidden && !errors.Is(err, core.ErrQuarantined) && !errors.Is(err, core.ErrRoutingBlocked):
		msg = "access denied"
	case code == http.StatusTooManyRequests:
		h.Log.WarnContext(r.Context(), "rubygems upstream rate limited", "path", r.URL.Path, "err", err)
		core.SetRetryAfter(w.Header(), err)
	case code >= http.StatusInternalServerError && code != http.StatusBadGateway && code != http.StatusServiceUnavailable && code != http.StatusNotImplemented:
		h.Log.ErrorContext(r.Context(), "rubygems request failed", "method", r.Method, "path", r.URL.Path, "err", err)
		msg = "internal error"
	}
	w.Header().Set("Content-Type", contentTypeText)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	_, _ = fmt.Fprintln(w, msg) //nolint:gosec // text/plain with nosniff
}

// serveIndexBytes serves a generated compact index file. Range requests are
// answered in full: the file is not append-only, and Bundler takes a full
// answer to a range request as the new file.
func (h *handler) serveIndexBytes(w http.ResponseWriter, r *http.Request, data []byte) {
	r.Header.Del("Range")
	h.ServeBytes(w, r, data, contentTypeText, time.Time{})
}

// ---- compact index ----

func (h *handler) serveVersions(w http.ResponseWriter, r *http.Request) {
	repo, r, ok := h.read(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	switch repo.Type {
	case core.RepoProxy:
		h.serveProxyFile(w, r, repo, "versions", "")
	case core.RepoHosted:
		data, err := h.hostedVersions(ctx, repo)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		h.serveIndexBytes(w, r, data)
	default:
		data, err := h.groupVersions(ctx, repo)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		h.serveIndexBytes(w, r, data)
	}
}

func (h *handler) serveNames(w http.ResponseWriter, r *http.Request) {
	repo, r, ok := h.read(w, r)
	if !ok {
		return
	}
	if repo.Type == core.RepoProxy {
		h.serveProxyFile(w, r, repo, "names", "")
		return
	}
	names, err := h.namesOf(r.Context(), repo)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.serveIndexBytes(w, r, namesFile(names))
}

func (h *handler) serveInfo(w http.ResponseWriter, r *http.Request) {
	repo, r, ok := h.read(w, r)
	if !ok {
		return
	}
	name := chi.URLParam(r, "name")
	if !nameRE.MatchString(name) {
		h.fail(w, r, fmt.Errorf("no gem %q: %w", name, core.ErrNotFound))
		return
	}
	if repo.Type == core.RepoProxy {
		h.serveProxyFile(w, r, repo, "info/"+name, name)
		return
	}
	data, err := h.infoOf(r.Context(), repo, name)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.serveIndexBytes(w, r, data)
}

// serveProxyFile serves a compact index or Marshal index file of a proxy,
// cached for the metadata TTL (pkg: the gem it is about, for routing rules).
func (h *handler) serveProxyFile(w http.ResponseWriter, r *http.Request, repo *core.Repository, path, pkg string) {
	a, err := h.ProxyGet(r.Context(), repo, repokit.Fetch{Path: path, Package: pkg,
		TTL: repokit.MetadataTTL(repo, DefaultMetadataTTL), ContentType: contentTypeText})
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.ServeAsset(w, r, repo, a)
}

// passThrough serves the Marshal indexes and gemspecs of a proxy's remote
// (older RubyGems); hosted repositories and groups have none.
func (h *handler) passThrough(w http.ResponseWriter, r *http.Request) {
	repo, r, ok := h.read(w, r)
	if !ok {
		return
	}
	if f := chi.URLParam(r, "file"); f != "" && repo.Type != core.RepoProxy {
		h.serveQuickSpec(w, r, repo, f)
		return
	}
	if repo.Type != core.RepoProxy {
		h.fail(w, r, fmt.Errorf("%s: this repository serves the compact index (Bundler, RubyGems 4) and gemspecs, not the full Marshal index: %w", r.URL.Path, core.ErrNotFound))
		return
	}
	p := chi.URLParam(r, "specs")
	if f := chi.URLParam(r, "file"); f != "" {
		if !strings.HasSuffix(f, ".gemspec.rz") || strings.ContainsAny(f, "/\\") {
			h.fail(w, r, fmt.Errorf("no gemspec %q: %w", f, core.ErrNotFound))
			return
		}
		p = "quick/Marshal.4.8/" + f
		// A gemspec belongs to a gem: routing rules that block any name it
		// could be a version of refuse it.
		for _, c := range candidates(strings.TrimSuffix(f, ".gemspec.rz")) {
			if err := routing.Check(r.Context(), repo, c[0]); err != nil {
				h.fail(w, r, err)
				return
			}
		}
	}
	ttl := repokit.MetadataTTL(repo, DefaultMetadataTTL)
	if strings.HasPrefix(p, "quick/") {
		ttl = 0 // a version's gemspec never changes
	}
	a, err := h.ProxyGet(r.Context(), repo, repokit.Fetch{Path: p, TTL: ttl, ContentType: "application/octet-stream"})
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.ServeAsset(w, r, repo, a)
}

// ---- gems ----

func (h *handler) serveGem(w http.ResponseWriter, r *http.Request) {
	repo, r, ok := h.read(w, r)
	if !ok {
		return
	}
	file := chi.URLParam(r, "file")
	base, isGem := strings.CutSuffix(file, ".gem")
	if !isGem || len(candidates(base)) == 0 || strings.ContainsAny(file, "/\\") {
		h.fail(w, r, fmt.Errorf("no gem %q: %w", file, core.ErrNotFound))
		return
	}
	ctx := r.Context()
	p := "gems/" + file
	var (
		a     *core.Asset
		owner = repo
		err   error
	)
	switch repo.Type {
	case core.RepoHosted:
		a, err = h.Deps.Components.GetAsset(ctx, repo.ID, p)
	case core.RepoProxy:
		a, err = h.proxyGem(ctx, repo, base)
	default:
		var leaves []repokit.Leaf
		if leaves, err = h.Leaves(ctx, repo); err == nil {
			// Routing rules see the gem's own name: foo-2fa-1.0.0.gem is
			// a version of foo-2fa, not of foo.
			name := h.gemName(ctx, repo, base)
			a, owner, err = h.FindInLeaves(ctx, leaves, p, name, func(ctx context.Context, m *core.Repository) (*core.Asset, error) {
				return h.proxyGem(ctx, m, base)
			})
		}
	}
	if err == nil {
		err = h.CheckQuarantine(ctx, a)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.ServeAsset(w, r, owner, a)
}

// gemName is the name of the gem whose file is base+".gem" in group repo:
// the split whose info lists the version, else the shortest.
func (h *handler) gemName(ctx context.Context, repo *core.Repository, base string) string {
	cs := candidates(base)
	for _, c := range cs {
		if !nameRE.MatchString(c[0]) {
			continue
		}
		info, _, err := h.groupInfo(ctx, repo, c[0])
		if err != nil {
			continue
		}
		for _, l := range parseInfo(info) {
			if l.Full == c[1] {
				return c[0]
			}
		}
	}
	return cs[0][0]
}

// proxyGem returns repo's cached copy of the gem file base+".gem",
// downloading it from the remote and checking it against the sha256 the
// gem's info file lists.
func (h *handler) proxyGem(ctx context.Context, repo *core.Repository, base string) (*core.Asset, error) {
	p := "gems/" + base + ".gem"
	var lastErr error
	for _, c := range candidates(base) {
		name, full := c[0], c[1]
		if !nameRE.MatchString(name) {
			continue
		}
		info, err := h.proxyInfo(ctx, repo, name)
		if err != nil {
			if errors.Is(err, core.ErrNotFound) {
				continue
			}
			lastErr = err
			continue
		}
		var want string
		for _, l := range parseInfo(info) {
			if l.Full == full {
				want = l.Checksum
			}
		}
		if want == "" {
			continue
		}
		remote := strings.TrimSuffix(repo.Config.Proxy.RemoteURL, "/") + "/gems/" + url.PathEscape(base+".gem")
		valid := func(a *core.Asset) bool { return a.BlobDigest.Hex() == want }
		a, err := h.ProxyGet(ctx, repo, repokit.Fetch{
			Path: p, URL: remote, RelatedHosts: DefaultGemHosts, Package: name, Kind: core.AssetContent,
			ContentType: contentTypeGem, Valid: valid, MaxBytes: maxGemBytes,
			Describe: func(ctx context.Context, bs core.BlobStore, a *core.Asset) (*core.Component, map[string]any) {
				attrs := map[string]any{attrChecksum: want}
				// The licenses the gem declares: license policies read them.
				if rc, err := bs.Get(ctx, a.BlobDigest); err == nil {
					if s, err := readSpec(rc); err == nil {
						if len(s.Licenses) > 0 {
							attrs["license"] = s.Licenses
						}
						if s.Summary != "" {
							attrs["description"] = s.Summary
						}
					}
					_ = rc.Close()
				}
				return &core.Component{Name: name, Version: full, Attributes: attrs}, nil
			},
		})
		if err != nil {
			return nil, err
		}
		if !valid(a) {
			return nil, fmt.Errorf("%s does not match the sha256 %s's index lists: %w", base+".gem", name, core.ErrUpstream)
		}
		return a, nil
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, fmt.Errorf("no gem %s.gem: %w", base, core.ErrNotFound)
}

// proxyInfo returns the remote's info file of name (cached).
func (h *handler) proxyInfo(ctx context.Context, repo *core.Repository, name string) ([]byte, error) {
	a, err := h.ProxyGet(ctx, repo, repokit.Fetch{Path: "info/" + name, Package: name,
		TTL: repokit.MetadataTTL(repo, DefaultMetadataTTL), ContentType: contentTypeText})
	if err != nil {
		return nil, err
	}
	return h.ReadAsset(ctx, repo, a, maxIndexBytes)
}

// serveQuickSpec serves quick/Marshal.4.8/<file> of a hosted repository,
// made from the gem's own metadata, or of a group: from its first member
// that has the gem (a proxy passes its remote's through). gem install reads
// it for every gem it installs.
func (h *handler) serveQuickSpec(w http.ResponseWriter, r *http.Request, repo *core.Repository, file string) {
	base, ok := strings.CutSuffix(file, ".gemspec.rz")
	if !ok || strings.ContainsAny(file, "/\\") || len(candidates(base)) == 0 {
		h.fail(w, r, fmt.Errorf("no gemspec %q: %w", file, core.ErrNotFound))
		return
	}
	ctx := r.Context()
	leaves := []repokit.Leaf{{Repo: repo}}
	if repo.Type == core.RepoGroup {
		var err error
		if leaves, err = h.Leaves(ctx, repo); err != nil {
			h.fail(w, r, err)
			return
		}
	}
	for _, l := range leaves {
		name := h.gemNameIn(ctx, l.Repo, base)
		if name != "" && l.Block(name) != nil {
			continue // the member's routing rules keep this gem out
		}
		switch l.Repo.Type {
		case core.RepoHosted:
			body, err := h.hostedQuickSpec(ctx, l.Repo, base)
			if errors.Is(err, core.ErrNotFound) {
				continue
			}
			if err != nil {
				h.fail(w, r, err)
				return
			}
			h.ServeBytes(w, r, body, "application/octet-stream", time.Time{})
			return
		case core.RepoProxy:
			if err := routing.Check(ctx, l.Repo, name); err != nil {
				continue
			}
			a, err := h.ProxyGet(ctx, l.Repo, repokit.Fetch{Path: "quick/Marshal.4.8/" + file, ContentType: "application/octet-stream"})
			if errors.Is(err, core.ErrNotFound) {
				continue
			}
			if err != nil {
				h.fail(w, r, err)
				return
			}
			h.ServeAsset(w, r, l.Repo, a)
			return
		}
	}
	h.fail(w, r, fmt.Errorf("no gemspec %q: %w", file, core.ErrNotFound))
}

// gemNameIn is the name of the gem whose file is base+".gem" in repo: the
// split for which repo has that version, else the shortest.
func (h *handler) gemNameIn(ctx context.Context, repo *core.Repository, base string) string {
	cs := candidates(base)
	if repo.Type == core.RepoHosted {
		for _, c := range cs {
			if _, err := h.Deps.Components.GetComponent(ctx, repo.ID, "", c[0], c[1]); err == nil {
				return c[0]
			}
		}
	}
	return cs[0][0]
}

// hostedQuickSpec makes the quick gemspec of base+".gem" in hosted repo.
func (h *handler) hostedQuickSpec(ctx context.Context, repo *core.Repository, base string) ([]byte, error) {
	a, err := h.Deps.Components.GetAsset(ctx, repo.ID, "gems/"+base+".gem")
	if err != nil {
		return nil, err
	}
	if err := h.CheckQuarantine(ctx, a); err != nil {
		return nil, err
	}
	bs, err := h.Deps.Blobs.ForRepository(ctx, repo)
	if err != nil {
		return nil, err
	}
	rc, err := bs.Get(ctx, a.BlobDigest)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	s, err := readSpec(rc)
	if err != nil {
		return nil, err
	}
	return quickSpec(s)
}
