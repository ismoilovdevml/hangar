package terraform

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats/internal/repokit"
	"github.com/ismoilovdevml/hangar/internal/proxy"
)

// A proxy repository mirrors one provider registry (registry.terraform.io,
// registry.opentofu.org or a private one) through the provider registry
// protocol and serves it as a network mirror. It answers only for
// providers whose hostname is the remote's.
//
// Cached under providers/<hostname>/<namespace>/<type>/:
//
//	_meta/versions.json             the remote's version list (MetadataTTL)
//	<version>/_meta/archives.json   each platform's file, URL and sha256 (kept)
//	<version>/<file>                the archives themselves (kept)
//
// Archives are checked against the sha256 the registry reports, which is
// checked against the SHA256SUMS file the provider's publisher signed with
// one of the GPG keys the registry lists (fail closed).

const (
	maxMetaBytes      = 8 << 20
	discoveryTTL      = time.Hour
	maxShasumsBytes   = 1 << 20
	maxSignatureBytes = 64 << 10
)

// upstreamVersions is the provider registry's versions document.
type upstreamVersions struct {
	Versions []struct {
		Version   string   `json:"version"`
		Protocols []string `json:"protocols"`
		Platforms []struct {
			OS   string `json:"os"`
			Arch string `json:"arch"`
		} `json:"platforms"`
	} `json:"versions"`
}

// upstreamDownload is the registry's answer for one platform's package.
type upstreamDownload struct {
	Filename            string `json:"filename"`
	DownloadURL         string `json:"download_url"`
	SHASum              string `json:"shasum"`
	SHASumsURL          string `json:"shasums_url"`
	SHASumsSignatureURL string `json:"shasums_signature_url"`
	SigningKeys         struct {
		GPGPublicKeys []struct {
			KeyID      string `json:"key_id"`
			ASCIIArmor string `json:"ascii_armor"`
		} `json:"gpg_public_keys"`
	} `json:"signing_keys"`
}

// cachedArchive is one platform in archives.json.
type cachedArchive struct {
	File        string `json:"file"`
	DownloadURL string `json:"download_url"`
	SHA256      string `json:"sha256"`
}

// discovered is a remote's providers.v1 base URL.
type discovered struct {
	base string
	at   time.Time
}

var discoveries sync.Map // repo ID -> discovered

func remoteURL(repo *core.Repository) string {
	if repo.Config.Proxy != nil && repo.Config.Proxy.RemoteURL != "" {
		return strings.TrimSuffix(repo.Config.Proxy.RemoteURL, "/")
	}
	return DefaultRemoteURL
}

func (h *handler) metadataTTL(repo *core.Repository) time.Duration {
	if repo.Config.Proxy != nil {
		if d := repo.Config.Proxy.MetadataTTL.D(); d > 0 {
			return d
		}
	}
	return DefaultMetadataTTL
}

func formatConfig(repo *core.Repository) Config {
	var cfg Config
	_ = repo.Config.DecodeFormat(&cfg)
	if len(cfg.DownloadHosts) == 0 {
		cfg.DownloadHosts = DefaultDownloadHosts
	}
	return cfg
}

// remoteHost is the hostname of the remote, the only provider hostname a
// proxy serves.
func remoteHost(repo *core.Repository) string {
	u, err := url.Parse(remoteURL(repo))
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Host)
}

func (h *handler) checkProxyHost(repo *core.Repository, p provider) error {
	if p.Hostname != remoteHost(repo) {
		return fmt.Errorf("proxy %s mirrors %s, not %s: %w", repo.Name, remoteHost(repo), p.Hostname, core.ErrNotFound)
	}
	return nil
}

// fetch GETs a URL the remote named: a path under the remote URL, or any
// other URL from a download host (the remote's credentials are never sent
// there).
func (h *handler) fetch(ctx context.Context, repo *core.Repository, raw string, req core.UpstreamRequest) (*core.UpstreamResponse, error) {
	base := remoteURL(repo)
	if strings.HasPrefix(raw, base+"/") {
		req.Path = strings.TrimPrefix(raw, base+"/")
	} else {
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
			return nil, fmt.Errorf("remote named an unusable URL %q: %w", raw, core.ErrUpstream)
		}
		cfg := formatConfig(repo)
		if !core.MatchHost(cfg.DownloadHosts, u.Host) && !core.MatchHost(repo.Config.Proxy.RelatedHosts, u.Host) {
			return nil, fmt.Errorf("remote points to %s, which is not in download_hosts: %w", u.Host, core.ErrUpstream)
		}
		req.URL, req.RelatedHosts = raw, cfg.DownloadHosts
	}
	up, err := h.deps.Upstreams.ForRepository(ctx, repo)
	if err != nil {
		return nil, err
	}
	return up.Fetch(ctx, req)
}

// readOK reads a 200 answer of at most limit bytes.
func readOK(resp *core.UpstreamResponse, limit int64, what string) ([]byte, error) {
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusGone:
		return nil, fmt.Errorf("%s: %w", what, core.ErrNotFound)
	default:
		return nil, fmt.Errorf("remote answered %d for %s: %w", resp.StatusCode, what, core.ErrUpstream)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w: %w", what, err, core.ErrUpstream)
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s exceeds %d bytes: %w", what, limit, core.ErrUpstream)
	}
	return b, nil
}

// providersBase returns the remote's providers.v1 URL (service discovery,
// remembered for an hour; /v1/providers/ when the remote has none).
func (h *handler) providersBase(ctx context.Context, repo *core.Repository) (string, error) {
	if d, ok := discoveries.Load(repo.ID); ok && time.Since(d.(discovered).at) < discoveryTTL {
		return d.(discovered).base, nil
	}
	base := remoteURL(repo)
	resolved := base + "/v1/providers/"
	resp, err := h.fetch(ctx, repo, base+"/.well-known/terraform.json", core.UpstreamRequest{Index: true})
	if err != nil {
		return "", err
	}
	body, err := readOK(resp, 64<<10, "service discovery")
	switch {
	case err == nil:
		var doc map[string]any
		if json.Unmarshal(body, &doc) == nil {
			if s, ok := doc["providers.v1"].(string); ok && s != "" {
				ref, perr := url.Parse(s)
				b, berr := url.Parse(base + "/")
				if perr == nil && berr == nil {
					resolved = b.ResolveReference(ref).String()
				}
			}
		}
	case !errors.Is(err, core.ErrNotFound):
		return "", err
	}
	if !strings.HasSuffix(resolved, "/") {
		resolved += "/"
	}
	discoveries.Store(repo.ID, discovered{base: resolved, at: time.Now()})
	return resolved, nil
}

// proxyVersions lists p's versions from the remote (cached for MetadataTTL,
// served stale while the remote fails).
func (h *handler) proxyVersions(ctx context.Context, repo *core.Repository, p provider) ([]string, error) {
	if err := h.checkProxyHost(repo, p); err != nil {
		return nil, err
	}
	doc, err := h.versionsDoc(ctx, repo, p)
	if err != nil {
		return nil, err
	}
	blocked, err := h.quarantinedVersions(ctx, repo, p)
	if err != nil {
		return nil, err
	}
	var vs []string
	for _, v := range doc.Versions {
		if validVersion(v.Version) && !blocked[v.Version] {
			vs = append(vs, v.Version)
		}
	}
	return sortVersions(vs), nil
}

// quarantinedVersions are the versions of p this proxy holds quarantined.
func (h *handler) quarantinedVersions(ctx context.Context, repo *core.Repository, p provider) (map[string]bool, error) {
	ns := p.componentNamespace()
	page, err := h.deps.Components.ListComponents(ctx, core.ComponentQuery{RepositoryID: repo.ID, Namespace: &ns, Name: p.Type, QuarantinedOnly: true, Limit: core.MaxPageSize})
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, c := range page.Items {
		out[c.Version] = true
	}
	return out, nil
}

func versionsPath(p provider) string {
	return "providers/" + p.componentNamespace() + "/" + p.Type + "/_meta/versions.json"
}

func archivesPath(p provider, version string) string { return p.dir(version) + "_meta/archives.json" }

func (h *handler) versionsDoc(ctx context.Context, repo *core.Repository, p provider) (*upstreamVersions, error) {
	cached, asset := h.readCachedJSON(ctx, repo, versionsPath(p))
	if cached != nil {
		fetched, _ := time.Parse(time.RFC3339Nano, attrString(asset.Attributes, "fetched_at"))
		if time.Since(fetched) < h.metadataTTL(repo) {
			var doc upstreamVersions
			if json.Unmarshal(cached, &doc) == nil {
				proxy.NoteCacheHit(ctx, asset.Size)
				return &doc, nil
			}
		}
	}
	v, err, _ := h.flight.Do("versions:"+repo.ID+"/"+p.String(), func() (any, error) {
		return h.refreshVersions(context.WithoutCancel(ctx), repo, p, cached)
	})
	proxy.NoteCacheMiss(ctx, err)
	if err != nil {
		return nil, err
	}
	return v.(*upstreamVersions), nil
}

func (h *handler) refreshVersions(ctx context.Context, repo *core.Repository, p provider, cached []byte) (*upstreamVersions, error) {
	stale := func(cause error) (*upstreamVersions, error) {
		var doc upstreamVersions
		if cached != nil && json.Unmarshal(cached, &doc) == nil {
			h.log.WarnContext(ctx, "remote unavailable, serving cached provider versions", "repo", repo.Name, "provider", p.String(), "err", cause)
			return &doc, nil
		}
		return nil, cause
	}
	base, err := h.providersBase(ctx, repo)
	if err != nil {
		return stale(err)
	}
	resp, err := h.fetch(ctx, repo, base+p.Namespace+"/"+p.Type+"/versions", core.UpstreamRequest{Package: p.routingName()})
	if err != nil {
		return stale(err)
	}
	body, err := readOK(resp, maxMetaBytes, "versions of "+p.String())
	if errors.Is(err, core.ErrNotFound) {
		return nil, fmt.Errorf("provider %s not found on remote: %w", p, core.ErrNotFound)
	}
	if err != nil {
		return stale(err)
	}
	var doc upstreamVersions
	if err := json.Unmarshal(body, &doc); err != nil {
		return stale(fmt.Errorf("remote versions of %s: %w: %w", p, err, core.ErrUpstream))
	}
	if err := h.storeJSON(ctx, repo, versionsPath(p), body, map[string]any{"fetched_at": time.Now().UTC().Format(time.RFC3339Nano)}); err != nil {
		h.log.WarnContext(ctx, "caching provider versions failed", "repo", repo.Name, "provider", p.String(), "err", err)
	}
	return &doc, nil
}

// proxyArchives returns the archives of one version, from archives.json
// once it was built: the platforms come from the version list, each
// platform's file and sha256 from the registry, every sha256 is checked
// against the signed SHA256SUMS.
func (h *handler) proxyArchives(ctx context.Context, repo *core.Repository, p provider, version string) (map[string]archiveInfo, error) {
	if err := h.checkProxyHost(repo, p); err != nil {
		return nil, err
	}
	if blocked, err := h.quarantinedVersions(ctx, repo, p); err != nil || blocked[version] {
		if err == nil {
			err = fmt.Errorf("%s %s: %w", p, version, core.ErrQuarantined)
		}
		return nil, err
	}
	entries, err := h.archiveEntries(ctx, repo, p, version)
	if err != nil {
		return nil, err
	}
	out := make(map[string]archiveInfo, len(entries))
	for platform, e := range entries {
		out[platform] = archiveInfo{File: e.File, Path: p.dir(version) + e.File, SHA256: e.SHA256}
	}
	return out, nil
}

func (h *handler) archiveEntries(ctx context.Context, repo *core.Repository, p provider, version string) (map[string]cachedArchive, error) {
	if b, a := h.readCachedJSON(ctx, repo, archivesPath(p, version)); b != nil {
		var m map[string]cachedArchive
		if json.Unmarshal(b, &m) == nil {
			proxy.NoteCacheHit(ctx, a.Size)
			return m, nil
		}
	}
	v, err, _ := h.flight.Do("archives:"+repo.ID+"/"+p.String()+"/"+version, func() (any, error) {
		return h.buildArchives(context.WithoutCancel(ctx), repo, p, version)
	})
	proxy.NoteCacheMiss(ctx, err)
	if err != nil {
		return nil, err
	}
	return v.(map[string]cachedArchive), nil
}

func (h *handler) buildArchives(ctx context.Context, repo *core.Repository, p provider, version string) (map[string]cachedArchive, error) {
	doc, err := h.versionsDoc(proxy.WithoutCacheTally(ctx), repo, p)
	if err != nil {
		return nil, err
	}
	var platforms []string
	for _, v := range doc.Versions {
		if v.Version == version {
			for _, pl := range v.Platforms {
				if platform := pl.OS + "_" + pl.Arch; validPlatform(platform) {
					platforms = append(platforms, platform)
				}
			}
		}
	}
	if len(platforms) == 0 {
		return nil, fmt.Errorf("provider %s has no version %s on remote: %w", p, version, core.ErrNotFound)
	}
	base, err := h.providersBase(ctx, repo)
	if err != nil {
		return nil, err
	}
	out := map[string]cachedArchive{}
	var sums map[string]string // file -> sha256, from the signed SHA256SUMS
	for _, platform := range platforms {
		os, arch, _ := strings.Cut(platform, "_")
		resp, err := h.fetch(ctx, repo, base+p.Namespace+"/"+p.Type+"/"+version+"/download/"+os+"/"+arch, core.UpstreamRequest{Package: p.routingName()})
		if err != nil {
			return nil, err
		}
		body, err := readOK(resp, maxMetaBytes, "download of "+p.String()+" "+version+" "+platform)
		if err != nil {
			return nil, err
		}
		var d upstreamDownload
		if err := json.Unmarshal(body, &d); err != nil || d.Filename == "" || d.DownloadURL == "" {
			return nil, fmt.Errorf("remote download document of %s %s %s is unusable: %w", p, version, platform, core.ErrUpstream)
		}
		if got, ok := parseArchiveName(d.Filename, p.Type, version); !ok || got != platform {
			return nil, fmt.Errorf("remote named archive %q for %s %s %s: %w", d.Filename, p, version, platform, core.ErrUpstream)
		}
		if sums == nil {
			if sums, err = h.verifiedSums(ctx, repo, &d); err != nil {
				return nil, err
			}
		}
		if want := strings.ToLower(d.SHASum); want == "" || sums[d.Filename] != want {
			return nil, fmt.Errorf("sha256 of %s is not the one in the signed SHA256SUMS: %w", d.Filename, core.ErrUpstream)
		}
		out[platform] = cachedArchive{File: d.Filename, DownloadURL: d.DownloadURL, SHA256: strings.ToLower(d.SHASum)}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	if err := h.storeJSON(ctx, repo, archivesPath(p, version), b, map[string]any{"fetched_at": time.Now().UTC().Format(time.RFC3339Nano)}); err != nil {
		h.log.WarnContext(ctx, "caching provider archives failed", "repo", repo.Name, "provider", p.String(), "version", version, "err", err)
	}
	return out, nil
}

// verifiedSums downloads a version's SHA256SUMS and its detached signature
// and checks the signature against the signing keys the registry lists.
func (h *handler) verifiedSums(ctx context.Context, repo *core.Repository, d *upstreamDownload) (map[string]string, error) {
	if d.SHASumsURL == "" || d.SHASumsSignatureURL == "" || len(d.SigningKeys.GPGPublicKeys) == 0 {
		return nil, fmt.Errorf("remote gave no signed checksums for %s: %w", d.Filename, core.ErrUpstream)
	}
	var armored []string
	for _, k := range d.SigningKeys.GPGPublicKeys {
		armored = append(armored, k.ASCIIArmor)
	}
	keys, err := repokit.ParseRemoteKeys(armored)
	if err != nil || keys == nil {
		return nil, fmt.Errorf("signing keys of %s are unreadable: %w", d.Filename, core.ErrUpstream)
	}
	get := func(u string, limit int64, what string) ([]byte, error) {
		resp, err := h.fetch(ctx, repo, u, core.UpstreamRequest{Index: true})
		if err != nil {
			return nil, err
		}
		b, err := readOK(resp, limit, what)
		if errors.Is(err, core.ErrNotFound) {
			return nil, fmt.Errorf("%s is missing on remote: %w", what, core.ErrUpstream)
		}
		return b, err
	}
	sumsDoc, err := get(d.SHASumsURL, maxShasumsBytes, "SHA256SUMS")
	if err != nil {
		return nil, err
	}
	sig, err := get(d.SHASumsSignatureURL, maxSignatureBytes, "SHA256SUMS signature")
	if err != nil {
		return nil, err
	}
	if err := keys.VerifyDetached(sumsDoc, sig, "SHA256SUMS of "+d.Filename); err != nil {
		return nil, fmt.Errorf("%s: %w", core.Message(err), core.ErrUpstream)
	}
	sums := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(sumsDoc))
	for sc.Scan() {
		if f := strings.Fields(sc.Text()); len(f) == 2 {
			sums[f[1]] = strings.ToLower(f[0])
		}
	}
	return sums, nil
}

// proxyArchive returns the cached archive, downloading it on first use.
func (h *handler) proxyArchive(ctx context.Context, repo *core.Repository, p provider, version, file string) (*core.Asset, error) {
	if err := h.checkProxyHost(repo, p); err != nil {
		return nil, err
	}
	path := p.dir(version) + file
	if a, err := h.deps.Components.GetAsset(ctx, repo.ID, path); err == nil {
		proxy.NoteCacheHit(ctx, a.Size)
		return a, nil
	} else if !errors.Is(err, core.ErrNotFound) {
		return nil, err
	}
	v, err, _ := h.flight.Do("archive:"+repo.ID+"/"+path, func() (any, error) {
		return h.cacheArchive(context.WithoutCancel(ctx), repo, p, version, file)
	})
	proxy.NoteCacheMiss(ctx, err)
	if err != nil {
		return nil, err
	}
	return v.(*core.Asset), nil
}

func (h *handler) cacheArchive(ctx context.Context, repo *core.Repository, p provider, version, file string) (*core.Asset, error) {
	path := p.dir(version) + file
	if a, err := h.deps.Components.GetAsset(ctx, repo.ID, path); err == nil {
		return a, nil // a concurrent request cached it
	}
	entries, err := h.archiveEntries(proxy.WithoutCacheTally(ctx), repo, p, version)
	if err != nil {
		return nil, err
	}
	var entry *cachedArchive
	platform := ""
	for pl, e := range entries {
		if e.File == file {
			entry, platform = &e, pl
			break
		}
	}
	if entry == nil {
		return nil, fmt.Errorf("archive %s: %w", file, core.ErrNotFound)
	}
	resp, err := h.fetch(ctx, repo, entry.DownloadURL, core.UpstreamRequest{Package: p.routingName()})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("remote answered %d for %s: %w", resp.StatusCode, file, core.ErrUpstream)
	}
	bs, err := h.deps.Blobs.ForRepository(ctx, repo)
	if err != nil {
		return nil, err
	}
	d, n, err := bs.Put(ctx, io.LimitReader(resp.Body, maxProviderArchive))
	if err != nil {
		return nil, fmt.Errorf("store %s: %w", file, err)
	}
	if d.Hex() != entry.SHA256 {
		return nil, fmt.Errorf("remote archive %s does not match its signed sha256: %w", file, core.ErrUpstream)
	}
	_, assets, err := h.deps.Components.Publish(ctx, repo, core.PublishRequest{
		Component: &core.Component{Namespace: p.componentNamespace(), Name: p.Type, Version: version,
			Attributes: map[string]any{"kind": kindProvider, "source": p.String()}},
		Assets: []*core.Asset{{
			Path: path, Kind: core.AssetContent, BlobDigest: d, Size: n, ContentType: "application/zip",
			Checksums:  map[string]string{"sha256": d.Hex()},
			Attributes: map[string]any{"platform": platform, "remote_url": entry.DownloadURL},
		}},
	})
	if err != nil {
		return nil, err
	}
	return assets[0], nil
}

// readCachedJSON returns a cached metadata document and its asset.
func (h *handler) readCachedJSON(ctx context.Context, repo *core.Repository, path string) ([]byte, *core.Asset) {
	a, err := h.deps.Components.GetAsset(ctx, repo.ID, path)
	if err != nil {
		return nil, nil
	}
	bs, err := h.deps.Blobs.ForRepository(ctx, repo)
	if err != nil {
		return nil, nil
	}
	rc, err := bs.Get(ctx, a.BlobDigest)
	if err != nil {
		return nil, nil
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, maxMetaBytes))
	if err != nil {
		return nil, nil
	}
	return b, a
}

// storeJSON caches a metadata document at path.
func (h *handler) storeJSON(ctx context.Context, repo *core.Repository, path string, body []byte, attrs map[string]any) error {
	bs, err := h.deps.Blobs.ForRepository(ctx, repo)
	if err != nil {
		return err
	}
	d, n, err := bs.Put(ctx, bytes.NewReader(body))
	if err != nil {
		return err
	}
	_, _, err = h.deps.Components.Publish(ctx, repo, core.PublishRequest{Assets: []*core.Asset{{
		Path: path, Kind: core.AssetMetadata, BlobDigest: d, Size: n, ContentType: "application/json", Attributes: attrs,
	}}, Replace: true})
	return err
}

func attrString(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}
