package terraform

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats/internal/quarantine"
	"github.com/ismoilovdevml/hangar/internal/proxy"
	"github.com/ismoilovdevml/hangar/internal/routing"
)

const (
	// maxGroupDepth bounds nested group resolution.
	maxGroupDepth = 8
	// maxProviderArchive bounds one uploaded provider archive.
	maxProviderArchive = 2 << 30
)

// archiveInfo is one platform archive of a provider version.
type archiveInfo struct {
	File   string
	Path   string // repository-relative path, in the repository that stores it
	SHA256 string // hex; the network mirror's zh: hash
}

// providerIndex answers GET providers/{hostname}/{namespace}/{type}/index.json.
func (h *handler) providerIndex(w http.ResponseWriter, r *http.Request) {
	repo := core.RepositoryFrom(r.Context())
	ctx, ok := h.authorize(w, r, repo, core.ActionRead)
	if !ok {
		return
	}
	p, err := providerParams(r)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	ctx, tally := proxy.WithCacheTally(ctx)
	defer tally.Record(Name, r.Method)
	versions, err := h.providerVersions(ctx, repo, p, 0)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	if len(versions) == 0 {
		h.writeError(w, r, fmt.Errorf("provider %s: %w", p, core.ErrNotFound))
		return
	}
	out := map[string]map[string]struct{}{"versions": {}}
	for _, v := range versions {
		out["versions"][v] = struct{}{}
	}
	writeJSON(w, http.StatusOK, out)
}

// providerVersion answers GET providers/{hostname}/{namespace}/{type}/{version}.json.
func (h *handler) providerVersion(w http.ResponseWriter, r *http.Request) {
	repo := core.RepositoryFrom(r.Context())
	ctx, ok := h.authorize(w, r, repo, core.ActionRead)
	if !ok {
		return
	}
	p, err := providerParams(r)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	version, ok := strings.CutSuffix(chi.URLParam(r, "file"), ".json")
	if !ok || !validVersion(version) {
		h.writeError(w, r, fmt.Errorf("provider %s: no version %q: %w", p, version, core.ErrNotFound))
		return
	}
	ctx, tally := proxy.WithCacheTally(ctx)
	defer tally.Record(Name, r.Method)
	archives, err := h.providerArchives(ctx, repo, p, version, 0)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	if len(archives) == 0 {
		h.writeError(w, r, fmt.Errorf("provider %s %s: %w", p, version, core.ErrNotFound))
		return
	}
	type entry struct {
		URL    string   `json:"url"`
		Hashes []string `json:"hashes,omitempty"`
	}
	out := map[string]map[string]entry{"archives": {}}
	for platform, a := range archives {
		u, err := h.archiveURL(ctx, repo, p.dir(version)+a.File)
		if err != nil {
			h.writeError(w, r, err)
			return
		}
		e := entry{URL: u}
		if a.SHA256 != "" {
			e.Hashes = []string{"zh:" + a.SHA256}
		}
		out["archives"][platform] = e
	}
	writeJSON(w, http.StatusOK, out)
}

// providerArchive answers GET/HEAD providers/.../{version}/{file}.
func (h *handler) providerArchive(w http.ResponseWriter, r *http.Request) {
	repo := core.RepositoryFrom(r.Context())
	ctx, ok := h.authorizeDownload(w, r, repo)
	if !ok {
		return
	}
	p, err := providerParams(r)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	version, file := chi.URLParam(r, "version"), chi.URLParam(r, "file")
	if _, ok := parseArchiveName(file, p.Type, version); !ok || !validVersion(version) {
		h.writeError(w, r, fmt.Errorf("no such archive %q: %w", file, core.ErrNotFound))
		return
	}
	ctx, tally := proxy.WithCacheTally(ctx)
	defer tally.Record(Name, r.Method)
	asset, owner, err := h.openArchive(ctx, repo, p, version, file, 0)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	h.serveAsset(w, r.WithContext(ctx), asset, owner, file)
}

// serveAsset streams a stored asset (refused when its version is quarantined).
func (h *handler) serveAsset(w http.ResponseWriter, r *http.Request, asset *core.Asset, owner *core.Repository, name string) {
	ctx := r.Context()
	if c, err := quarantine.Blocked(ctx, h.deps.Components, asset); err != nil || c != nil {
		if err == nil {
			err = fmt.Errorf("%s %s: %w", c.Name, c.Version, core.ErrQuarantined)
		}
		h.writeError(w, r, err)
		return
	}
	bs, err := h.deps.Blobs.ForRepository(ctx, owner)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	rc, err := bs.Get(ctx, asset.BlobDigest)
	if err != nil {
		h.writeError(w, r, fmt.Errorf("blob of %s: %w", asset.Path, err))
		return
	}
	defer rc.Close()
	w.Header().Set("Content-Type", asset.ContentType)
	w.Header().Set("ETag", `"`+asset.BlobDigest.Hex()+`"`)
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, name, asset.CreatedAt, rc)
	if r.Method == http.MethodGet {
		h.deps.Components.RecordDownload(ctx, asset)
	}
}

func providerParams(r *http.Request) (provider, error) {
	host, e1 := url.PathUnescape(chi.URLParam(r, "hostname"))
	ns, e2 := url.PathUnescape(chi.URLParam(r, "namespace"))
	typ, e3 := url.PathUnescape(chi.URLParam(r, "type"))
	if e1 != nil || e2 != nil || e3 != nil {
		return provider{}, fmt.Errorf("not a provider address: %w", core.ErrNotFound)
	}
	return parseProvider(host, ns, typ)
}

// providerVersions lists the versions repo can serve of p.
func (h *handler) providerVersions(ctx context.Context, repo *core.Repository, p provider, depth int) ([]string, error) {
	switch repo.Type {
	case core.RepoGroup:
		var all []string
		err := h.eachMember(ctx, repo, depth, p.routingName(), func(m *core.Repository) error {
			vs, err := h.providerVersions(ctx, m, p, depth+1)
			if err != nil && !errors.Is(err, core.ErrNotFound) {
				h.log.WarnContext(ctx, "group member provider versions failed", "group", repo.Name, "member", m.Name, "provider", p.String(), "err", err)
				return nil
			}
			all = append(all, vs...)
			return nil
		})
		return sortVersions(all), err
	case core.RepoProxy:
		if err := routing.Check(ctx, repo, p.routingName()); err != nil {
			return nil, err
		}
		return h.proxyVersions(ctx, repo, p)
	default:
		comps, err := h.components(ctx, repo, p.componentNamespace(), p.Type)
		if err != nil {
			return nil, err
		}
		vs := make([]string, 0, len(comps))
		for _, c := range comps {
			vs = append(vs, c.Version)
		}
		return sortVersions(vs), nil
	}
}

// providerArchives returns the archives of one version by platform.
func (h *handler) providerArchives(ctx context.Context, repo *core.Repository, p provider, version string, depth int) (map[string]archiveInfo, error) {
	switch repo.Type {
	case core.RepoGroup:
		var found map[string]archiveInfo
		var lastErr error
		err := h.eachMember(ctx, repo, depth, p.routingName(), func(m *core.Repository) error {
			if found != nil {
				return nil
			}
			a, err := h.providerArchives(ctx, m, p, version, depth+1)
			switch {
			case err == nil && len(a) > 0:
				found = a
			case err != nil && !errors.Is(err, core.ErrNotFound):
				h.log.WarnContext(ctx, "group member provider archives failed", "group", repo.Name, "member", m.Name, "provider", p.String(), "err", err)
				lastErr = err
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		if found == nil && lastErr != nil {
			return nil, lastErr
		}
		return found, nil
	case core.RepoProxy:
		if err := routing.Check(ctx, repo, p.routingName()); err != nil {
			return nil, err
		}
		return h.proxyArchives(ctx, repo, p, version)
	default:
		c, err := h.deps.Components.GetComponent(ctx, repo.ID, p.componentNamespace(), p.Type, version)
		if err != nil {
			return nil, err
		}
		assets, err := h.componentAssets(ctx, repo, c.ID)
		if err != nil {
			return nil, err
		}
		out := map[string]archiveInfo{}
		for _, a := range assets {
			file := a.Path[strings.LastIndexByte(a.Path, '/')+1:]
			if platform, ok := parseArchiveName(file, p.Type, version); ok {
				out[platform] = archiveInfo{File: file, Path: a.Path, SHA256: a.BlobDigest.Hex()}
			}
		}
		return out, nil
	}
}

// openArchive finds an archive in repo (fetching it for proxies, asking
// members in order for groups) and returns it with the repository that
// stores it.
func (h *handler) openArchive(ctx context.Context, repo *core.Repository, p provider, version, file string, depth int) (*core.Asset, *core.Repository, error) {
	switch repo.Type {
	case core.RepoGroup:
		var (
			found   *core.Asset
			owner   *core.Repository
			lastErr error
		)
		err := h.eachMember(ctx, repo, depth, p.routingName(), func(m *core.Repository) error {
			if found != nil {
				return nil
			}
			a, o, err := h.openArchive(ctx, m, p, version, file, depth+1)
			switch {
			case err == nil:
				found, owner = a, o
			case !errors.Is(err, core.ErrNotFound):
				h.log.WarnContext(ctx, "group member archive failed", "group", repo.Name, "member", m.Name, "file", file, "err", err)
				lastErr = err
			}
			return nil
		})
		switch {
		case err != nil:
			return nil, nil, err
		case found != nil:
			return found, owner, nil
		case lastErr != nil:
			return nil, nil, lastErr
		}
		return nil, nil, fmt.Errorf("archive %s: %w", file, core.ErrNotFound)
	case core.RepoProxy:
		if err := routing.Check(ctx, repo, p.routingName()); err != nil {
			return nil, nil, err
		}
		a, err := h.proxyArchive(ctx, repo, p, version, file)
		if err != nil {
			return nil, nil, err
		}
		return a, repo, nil
	default:
		a, err := h.deps.Components.GetAsset(ctx, repo.ID, p.dir(version)+file)
		if err != nil {
			return nil, nil, err
		}
		return a, repo, nil
	}
}

// providerUpload answers PUT providers/.../{version}/{file}: one platform
// archive of a provider version, into a hosted repository.
func (h *handler) providerUpload(w http.ResponseWriter, r *http.Request) {
	repo := core.RepositoryFrom(r.Context())
	if repo.Type != core.RepoHosted {
		h.writeError(w, r, fmt.Errorf("uploads go to a hosted repository, %s is a %s: %w", repo.Name, repo.Type, errMethod))
		return
	}
	ctx, ok := h.authorize(w, r, repo, core.ActionWrite)
	if !ok {
		return
	}
	p, err := providerParams(r)
	if err != nil {
		h.writeError(w, r, fmt.Errorf("%s: %w", core.Message(err), core.ErrInvalid))
		return
	}
	version, file := chi.URLParam(r, "version"), chi.URLParam(r, "file")
	if !validVersion(version) {
		h.writeError(w, r, fmt.Errorf("version %q is not a semantic version (MAJOR.MINOR.PATCH): %w", version, core.ErrInvalid))
		return
	}
	platform, ok := parseArchiveName(file, p.Type, version)
	if !ok {
		h.writeError(w, r, fmt.Errorf("file name must be %s (os_arch, e.g. linux_amd64): %w", archiveName(p.Type, version, "<os>_<arch>"), core.ErrInvalid))
		return
	}
	bs, err := h.deps.Blobs.ForRepository(ctx, repo)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	body := bufio.NewReader(http.MaxBytesReader(w, r.Body, maxProviderArchive))
	if magic, err := body.Peek(4); err != nil || string(magic) != "PK\x03\x04" {
		h.writeError(w, r, fmt.Errorf("%s is not a zip archive: %w", file, core.ErrInvalid))
		return
	}
	digest, size, err := bs.Put(ctx, body)
	if err != nil {
		h.writeError(w, r, fmt.Errorf("store %s: %w", file, err))
		return
	}
	if want := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Checksum-Sha256"))); want != "" && want != digest.Hex() {
		h.writeError(w, r, fmt.Errorf("%s: sha256 is %s, client declared %s: %w", file, digest.Hex(), want, core.ErrDigestMismatch))
		return
	}
	_, assets, err := h.deps.Components.Publish(ctx, repo, core.PublishRequest{
		Component: &core.Component{Namespace: p.componentNamespace(), Name: p.Type, Version: version,
			Attributes: map[string]any{"kind": kindProvider, "source": p.String()}},
		Assets: []*core.Asset{{
			Path: p.dir(version) + file, Kind: core.AssetContent, BlobDigest: digest, Size: size,
			ContentType: "application/zip", Checksums: map[string]string{"sha256": digest.Hex()},
			Attributes: map[string]any{"platform": platform},
		}},
	})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"provider": p.String(), "version": version, "platform": platform,
		"path": assets[0].Path, "sha256": digest.Hex(), "size": size,
	})
}

// components lists every component of repo with namespace and name.
func (h *handler) components(ctx context.Context, repo *core.Repository, namespace, name string) ([]*core.Component, error) {
	var out []*core.Component
	cursor := ""
	for {
		page, err := h.deps.Components.ListComponents(ctx, core.ComponentQuery{RepositoryID: repo.ID, Namespace: &namespace, Name: name, Limit: core.MaxPageSize, Cursor: cursor})
		if err != nil {
			return nil, err
		}
		out = append(out, page.Items...)
		if page.NextCursor == "" {
			return out, nil
		}
		cursor = page.NextCursor
	}
}

// componentAssets lists the assets of one component.
func (h *handler) componentAssets(ctx context.Context, repo *core.Repository, componentID string) ([]*core.Asset, error) {
	var out []*core.Asset
	cursor := ""
	for {
		page, err := h.deps.Components.ListAssets(ctx, core.AssetQuery{RepositoryID: repo.ID, ComponentID: componentID, Limit: core.MaxPageSize, Cursor: cursor})
		if err != nil {
			return nil, err
		}
		out = append(out, page.Items...)
		if page.NextCursor == "" {
			return out, nil
		}
		cursor = page.NextCursor
	}
}

// eachMember calls fn for every online member of group that may serve
// name (routing rules), in order.
func (h *handler) eachMember(ctx context.Context, group *core.Repository, depth int, name string, fn func(*core.Repository) error) error {
	if depth >= maxGroupDepth {
		return fmt.Errorf("group %q nests deeper than %d levels: %w", group.Name, maxGroupDepth, core.ErrInvalid)
	}
	members, err := routing.Members(ctx, h.deps.Repos, group, name)
	if err != nil {
		return err
	}
	for _, m := range members {
		if m.Format != Name || !m.Online {
			continue
		}
		if err := fn(m); err != nil {
			return err
		}
	}
	return nil
}
