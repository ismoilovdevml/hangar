package ansible

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats/internal/quarantine"
	"github.com/ismoilovdevml/hangar/internal/proxy"
	"github.com/ismoilovdevml/hangar/internal/routing"
)

// DefaultMetadataTTL applies when a proxy repository leaves
// ProxyConfig.MetadataTTL at zero.
const DefaultMetadataTTL = 30 * time.Minute

const (
	maxDocBytes = 16 << 20 // one remote JSON document (a page of versions, a version document)
	// maxVersionPages bounds how many pages of a remote version list are
	// followed (100 versions each).
	maxVersionPages = 200
)

func metadataTTL(repo *core.Repository) time.Duration {
	if d := repo.Config.Proxy.MetadataTTL.D(); d > 0 {
		return d
	}
	return DefaultMetadataTTL
}

// remoteBase is the remote URL with a trailing slash.
func remoteBase(repo *core.Repository) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSuffix(repo.Config.Proxy.RemoteURL, "/") + "/")
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("proxy %s: remote_url %q: %w", repo.Name, repo.Config.Proxy.RemoteURL, core.ErrInvalid)
	}
	return u, nil
}

// proxyVersions returns the remote's versions of ns.name, minus those
// quarantined in this repository. Routing rules are applied first: a
// blocked collection is neither served from the cache nor asked of the
// remote.
func (h *handler) proxyVersions(ctx context.Context, repo *core.Repository, ns, name string) ([]versionItem, error) {
	if err := routing.Check(ctx, repo, FQCN(ns, name)); err != nil {
		return nil, err
	}
	body, err := h.remoteDoc(ctx, repo, versionsCachePath(ns, name), FQCN(ns, name), func(ctx context.Context) ([]byte, error) {
		return h.fetchVersions(ctx, repo, ns, name)
	})
	if err != nil {
		return nil, err
	}
	var items []versionItem
	if err := json.Unmarshal(body, &items); err != nil {
		return nil, fmt.Errorf("cached version list of %s: %w", FQCN(ns, name), err)
	}
	blocked, err := quarantine.Versions(ctx, h.deps.Components, repo.ID, &ns, name)
	if err != nil {
		return nil, err
	}
	out := items[:0]
	for _, it := range items {
		if !blocked[it.Version] {
			out = append(out, it)
		}
	}
	return out, nil
}

// proxyVersionDoc returns the remote's document of ns.name@version.
func (h *handler) proxyVersionDoc(ctx context.Context, repo *core.Repository, ns, name, version string) (map[string]any, error) {
	if err := routing.Check(ctx, repo, FQCN(ns, name)); err != nil {
		return nil, err
	}
	// Fail closed: a database error must not let a quarantined version
	// through as if it had never been cached.
	switch c, err := h.deps.Components.GetComponent(ctx, repo.ID, ns, name, version); {
	case err == nil && c.Quarantined:
		return nil, fmt.Errorf("collection %s version %s is quarantined: %w", FQCN(ns, name), version, core.ErrQuarantined)
	case err != nil && !errors.Is(err, core.ErrNotFound):
		return nil, err
	}
	body, err := h.remoteDoc(ctx, repo, versionCachePath(ns, name, version), FQCN(ns, name), func(ctx context.Context) ([]byte, error) {
		v3, err := h.remoteV3(ctx, repo)
		if err != nil {
			return nil, err
		}
		return h.fetchJSON(ctx, repo, core.UpstreamRequest{
			Path: v3 + "collections/" + ns + "/" + name + "/versions/" + version + "/", Package: FQCN(ns, name),
		})
	})
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil || doc == nil {
		return nil, fmt.Errorf("remote document of %s version %s is not a JSON object: %w", FQCN(ns, name), version, core.ErrUpstream)
	}
	return doc, nil
}

// remoteV3 returns the path of the remote's v3 API relative to the remote
// URL ("v3/", "api/v3/"), discovered the way ansible-galaxy does: the
// available_versions of the remote URL, else of its api/.
func (h *handler) remoteV3(ctx context.Context, repo *core.Repository) (string, error) {
	body, err := h.remoteDoc(ctx, repo, rootCachePath, "", func(ctx context.Context) ([]byte, error) {
		var lastErr error
		for _, root := range []string{"", "api/"} {
			b, err := h.fetchJSON(ctx, repo, core.UpstreamRequest{Path: root, Index: true})
			if err != nil {
				lastErr = err
				continue
			}
			var d struct {
				AvailableVersions map[string]string `json:"available_versions"`
			}
			if json.Unmarshal(b, &d) == nil {
				if v3 := strings.Trim(d.AvailableVersions["v3"], "/"); v3 != "" {
					return json.Marshal(map[string]string{"v3": root + v3 + "/"})
				}
			}
			lastErr = fmt.Errorf("remote %s%s lists no v3 API: %w", repo.Config.Proxy.RemoteURL, root, core.ErrUpstream)
		}
		if errors.Is(lastErr, core.ErrNotFound) {
			// The remote answers, but is no Galaxy server.
			lastErr = fmt.Errorf("remote %s is not a Galaxy API: %w", repo.Config.Proxy.RemoteURL, core.ErrUpstream)
		}
		return nil, lastErr
	})
	if err != nil {
		return "", err
	}
	var d struct {
		V3 string `json:"v3"`
	}
	if err := json.Unmarshal(body, &d); err != nil || d.V3 == "" {
		return "", fmt.Errorf("cached API root of %s: %w", repo.Name, core.ErrUpstream)
	}
	return d.V3, nil
}

// fetchVersions reads every page of the remote's version list of ns.name.
// Galaxy answers the first page with a redirect to its plugin path, which
// the upstream follows; next links (absolute paths, or URLs) are followed on
// the remote's own origin only.
func (h *handler) fetchVersions(ctx context.Context, repo *core.Repository, ns, name string) ([]byte, error) {
	v3, err := h.remoteV3(ctx, repo)
	if err != nil {
		return nil, err
	}
	base, err := remoteBase(repo)
	if err != nil {
		return nil, err
	}
	fqcn := FQCN(ns, name)
	req := core.UpstreamRequest{Path: v3 + "collections/" + ns + "/" + name + "/versions/?limit=100", Package: fqcn}
	items := []versionItem{}
	seen := map[string]bool{}
	for page := 0; ; page++ {
		if page >= maxVersionPages {
			return nil, fmt.Errorf("remote version list of %s has more than %d pages: %w", fqcn, maxVersionPages, core.ErrUpstream)
		}
		body, err := h.fetchJSON(ctx, repo, req)
		if err != nil {
			return nil, err
		}
		var doc struct {
			Data    []versionItem `json:"data"`
			Results []versionItem `json:"results"`
			Links   *struct {
				Next *string `json:"next"`
			} `json:"links"`
			Next *string `json:"next"`
		}
		if err := json.Unmarshal(body, &doc); err != nil {
			return nil, fmt.Errorf("remote version list of %s is not valid JSON: %w", fqcn, core.ErrUpstream)
		}
		list := doc.Data
		if list == nil {
			list = doc.Results
		}
		for _, it := range list {
			if !ValidVersion(it.Version) || seen[it.Version] {
				continue
			}
			seen[it.Version] = true
			if len(it.RequiresAnsible) == 0 {
				it.RequiresAnsible = json.RawMessage("null")
			}
			it.Href = ""
			items = append(items, it)
		}
		next := doc.Next
		if doc.Links != nil {
			next = doc.Links.Next
		}
		if next == nil || *next == "" {
			break
		}
		u, err := requestedURL(base, *next)
		if err != nil {
			return nil, err
		}
		if u.Scheme != base.Scheme || !strings.EqualFold(u.Host, base.Host) {
			return nil, fmt.Errorf("remote version list of %s links to another host (%s): %w", fqcn, u.Host, core.ErrUpstream)
		}
		req = core.UpstreamRequest{URL: u.String(), Package: fqcn}
	}
	return marshal(items)
}

// fetchJSON GETs a remote document. A remote 404 fails with
// core.ErrNotFound, other failures with core.ErrUpstream.
func (h *handler) fetchJSON(ctx context.Context, repo *core.Repository, req core.UpstreamRequest) ([]byte, error) {
	up, err := h.deps.Upstreams.ForRepository(ctx, repo)
	if err != nil {
		return nil, err
	}
	req.Header = http.Header{"Accept": {"application/json"}}
	resp, err := up.Fetch(ctx, req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	what := req.Path
	if req.URL != "" {
		what = core.RedactURL(req.URL)
	}
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusGone, http.StatusUnavailableForLegalReasons:
		return nil, fmt.Errorf("%s not found on the remote: %w", what, core.ErrNotFound)
	default:
		return nil, fmt.Errorf("remote answered %d for %s: %w", resp.StatusCode, what, core.ErrUpstream)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxDocBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read remote %s: %w: %w", what, err, core.ErrUpstream)
	}
	if len(body) > maxDocBytes {
		return nil, fmt.Errorf("remote %s exceeds %d bytes: %w", what, maxDocBytes, core.ErrUpstream)
	}
	if !json.Valid(body) {
		return nil, fmt.Errorf("remote %s is not JSON: %w", what, core.ErrUpstream)
	}
	return body, nil
}

// remoteDoc returns the remote document cached at cachePath: from the
// cache while younger than the metadata TTL, else fetched again, and served
// stale while the remote fails (but not once it says the document is
// gone). pkg is the collection the document is about ("" for the API
// root), for the logs.
func (h *handler) remoteDoc(ctx context.Context, repo *core.Repository, cachePath, pkg string, fetch func(context.Context) ([]byte, error)) ([]byte, error) {
	cached, asset := h.cachedDoc(ctx, repo, cachePath)
	if cached != nil {
		at, _ := time.Parse(time.RFC3339Nano, attrString(asset.Attributes, "fetched_at"))
		if time.Since(at) < metadataTTL(repo) {
			proxy.NoteCacheHit(ctx, asset.Size)
			return cached, nil
		}
	}
	v, err, _ := h.flight.Do("doc:"+repo.ID+"/"+cachePath, func() (any, error) {
		fctx := context.WithoutCancel(ctx)
		body, err := fetch(fctx)
		if err != nil {
			if cached != nil && !errors.Is(err, core.ErrNotFound) {
				h.log.WarnContext(ctx, "remote unavailable, serving cached document", "repo", repo.Name, "path", cachePath, "collection", pkg, "err", err)
				return fetched{body: cached, stale: true}, nil
			}
			return nil, err
		}
		if err := h.storeDoc(fctx, repo, cachePath, body); err != nil {
			// Serving the fresh document matters more than caching it.
			h.log.WarnContext(ctx, "caching remote document failed", "repo", repo.Name, "path", cachePath, "err", err)
		}
		return fetched{body: body}, nil
	})
	if err != nil {
		proxy.NoteCacheMiss(ctx, err)
		return nil, err
	}
	res := v.(fetched)
	if res.stale {
		proxy.NoteCacheHit(ctx, asset.Size)
	} else {
		proxy.NoteCacheMiss(ctx, nil)
	}
	return res.body, nil
}

// fetched is the outcome of one remote refresh, shared by the requests
// collapsed into it.
type fetched struct {
	body  []byte
	stale bool
}

func (h *handler) cachedDoc(ctx context.Context, repo *core.Repository, cachePath string) ([]byte, *core.Asset) {
	a, err := h.deps.Components.GetAsset(ctx, repo.ID, cachePath)
	if err != nil {
		return nil, nil
	}
	bs, err := h.deps.Blobs.ForRepository(ctx, repo)
	if err != nil {
		return nil, nil
	}
	rc, err := bs.Get(ctx, a.BlobDigest)
	if err != nil {
		h.log.WarnContext(ctx, "cached document blob missing", "repo", repo.Name, "path", cachePath, "err", err)
		return nil, nil
	}
	defer rc.Close()
	body, err := io.ReadAll(io.LimitReader(rc, maxDocBytes))
	if err != nil {
		return nil, nil
	}
	return body, a
}

func (h *handler) storeDoc(ctx context.Context, repo *core.Repository, cachePath string, body []byte) error {
	bs, err := h.deps.Blobs.ForRepository(ctx, repo)
	if err != nil {
		return err
	}
	d, n, err := bs.Put(ctx, bytes.NewReader(body))
	if err != nil {
		return err
	}
	_, _, err = h.deps.Components.Publish(ctx, repo, core.PublishRequest{Assets: []*core.Asset{{
		Path: cachePath, Kind: core.AssetMetadata, BlobDigest: d, Size: n, ContentType: "application/json",
		Attributes: map[string]any{"fetched_at": time.Now().UTC().Format(time.RFC3339Nano)},
	}}})
	return err
}

// cacheArtifact downloads a remote collection tarball, verifies it against
// the sha256 of the remote's version document and stores it with its
// component. Tarballs are immutable: once cached they are served without
// asking the remote.
func (h *handler) cacheArtifact(ctx context.Context, repo *core.Repository, ns, name, version string) (*core.Asset, error) {
	v, err, _ := h.flight.Do("artifact:"+repo.ID+"/"+CollectionPath(ns, name, version), func() (any, error) {
		return h.fetchArtifact(context.WithoutCancel(ctx), repo, ns, name, version)
	})
	if err != nil {
		return nil, err
	}
	return v.(*core.Asset), nil
}

func (h *handler) fetchArtifact(ctx context.Context, repo *core.Repository, ns, name, version string) (*core.Asset, error) {
	if a, err := h.deps.Components.GetAsset(ctx, repo.ID, CollectionPath(ns, name, version)); err == nil {
		return a, nil // a concurrent request cached it
	}
	fqcn := FQCN(ns, name)
	// The version document only locates the tarball: it is not what the
	// client asked for.
	doc, err := h.proxyVersionDoc(proxy.WithoutCacheTally(ctx), repo, ns, name, version)
	if err != nil {
		return nil, err
	}
	artifact, _ := doc["artifact"].(map[string]any)
	sum, _ := artifact["sha256"].(string)
	link, _ := doc["download_url"].(string)
	if sum == "" || link == "" {
		return nil, fmt.Errorf("remote document of %s version %s has no download_url or artifact.sha256: %w", fqcn, version, core.ErrUpstream)
	}
	base, err := remoteBase(repo)
	if err != nil {
		return nil, err
	}
	u, err := requestedURL(base, link)
	if err != nil {
		return nil, err
	}
	// A download host the remote names is trusted for this request (Galaxy
	// redirects to its content app and then to object storage); the
	// remote's credentials only ever go to the remote's own host.
	req := core.UpstreamRequest{URL: u.String(), Package: fqcn}
	if u.Scheme != base.Scheme || !strings.EqualFold(u.Host, base.Host) {
		req.RelatedHosts = []string{u.Host}
	}
	up, err := h.deps.Upstreams.ForRepository(ctx, repo)
	if err != nil {
		return nil, err
	}
	resp, err := up.Fetch(ctx, req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusGone, http.StatusForbidden:
		return nil, fmt.Errorf("remote artifact %s: %w", core.RedactURL(u.String()), core.ErrNotFound)
	default:
		return nil, fmt.Errorf("remote answered %d for %s: %w", resp.StatusCode, core.RedactURL(u.String()), core.ErrUpstream)
	}
	bs, err := h.deps.Blobs.ForRepository(ctx, repo)
	if err != nil {
		return nil, err
	}
	// The same size limit as an upload: the remote is trusted for content
	// (its sha256 is checked below), not for how much it sends.
	d, n, err := bs.Put(ctx, io.LimitReader(resp.Body, maxCollectionBytes+1))
	if err != nil {
		return nil, fmt.Errorf("store %s: %w: %w", ArtifactFile(ns, name, version), err, core.ErrUpstream)
	}
	if n > maxCollectionBytes {
		return nil, fmt.Errorf("remote artifact %s is larger than %d MiB: %w", ArtifactFile(ns, name, version), maxCollectionBytes>>20, core.ErrUpstream)
	}
	if !strings.EqualFold(sum, d.Hex()) {
		return nil, fmt.Errorf("remote artifact %s has sha256 %s, its version document says %s: %w",
			ArtifactFile(ns, name, version), d.Hex(), sum, core.ErrUpstream)
	}
	asset := &core.Asset{
		Path: CollectionPath(ns, name, version), Kind: core.AssetContent, BlobDigest: d, Size: n, ContentType: artifactContentType,
		Attributes: map[string]any{"filename": ArtifactFile(ns, name, version), "remote_url": core.RedactURL(u.String())},
	}
	_, assets, err := h.deps.Components.Publish(ctx, repo, core.PublishRequest{
		Component: &core.Component{Namespace: ns, Name: name, Version: version, Attributes: remoteAttributes(doc)},
		Assets:    []*core.Asset{asset},
	})
	if err != nil {
		return nil, err
	}
	return assets[0], nil
}

// remoteAttributes are the component attributes of a cached remote
// version: the metadata of its version document.
func remoteAttributes(doc map[string]any) map[string]any {
	a := map[string]any{}
	if meta, ok := doc["metadata"].(map[string]any); ok {
		for _, k := range []string{"description", "authors", "license", "tags", "dependencies", "homepage", "repository", "documentation", "issues"} {
			if v, ok := meta[k]; ok && v != nil {
				a[k] = v
			}
		}
	}
	if s, ok := doc["requires_ansible"].(string); ok {
		a["requires_ansible"] = s
	}
	return a
}

func attrString(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}
