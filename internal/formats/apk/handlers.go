package apk

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ismoilovdevml/hangar/internal/archive"
	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats/internal/repokit"
)

type handler struct {
	*repokit.Base
	// indexes caches the parsed checksums of cached proxy indexes, by blob
	// digest, for checking downloaded packages.
	mu      sync.Mutex
	indexes map[string]map[string]string
}

// maxCachedIndexes bounds the parsed indexes kept; the cache is cleared when full.
const maxCachedIndexes = 64

// keyFile is the name of a hosted repository's public key in
// /etc/apk/keys, which its index signatures name: the server's host and the
// repository, so keys of two servers or repositories never collide.
func (h *handler) keyFile(repo *core.Repository) string {
	host := "hangar"
	if u, err := url.Parse(h.RepoURL(repo)); err == nil && u.Hostname() != "" {
		host = u.Hostname()
	}
	return "hangar-" + host + "-" + repo.Name + ".rsa.pub"
}

// get serves an index, a package or a hosted repository's public key.
func (h *handler) get(w http.ResponseWriter, r *http.Request) {
	repo := core.RepositoryFrom(r.Context())
	if repo == nil {
		h.Fail(w, r, fmt.Errorf("no repository: %w", core.ErrNotFound))
		return
	}
	r, ok := h.Authorize(w, r, repo, core.ActionRead)
	if !ok {
		return
	}
	ctx := r.Context()
	p, err := repokit.RequestPath(r, "")
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	t, ok := parsePath(p)
	if !ok {
		h.Fail(w, r, fmt.Errorf("%s is no apk repository path: %w", p, core.ErrNotFound))
		return
	}
	switch {
	case t.key != "":
		h.serveKey(w, r, repo, t.key)
		return
	case t.index != "" && repo.Type == core.RepoHosted:
		h.serveIndex(w, r, repo, t)
		return
	case t.index != "":
		a, err := h.ProxyGet(ctx, repo, repokit.Fetch{
			Path: p, TTL: repokit.MetadataTTL(repo, DefaultMetadataTTL),
			Kind: core.AssetMetadata, MaxBytes: maxIndexBytes, ContentType: indexFiles[t.index],
		})
		if err != nil {
			h.Fail(w, r, err)
			return
		}
		h.ServeAsset(w, r, repo, a)
		return
	}
	var a *core.Asset
	if repo.Type == core.RepoProxy {
		a, err = h.proxyPackage(ctx, repo, p, t.pkgFile)
	} else {
		a, err = h.Deps.Components.GetAsset(ctx, repo.ID, p)
	}
	if err == nil {
		err = h.CheckQuarantine(ctx, a)
	}
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	h.ServeAsset(w, r, repo, a)
}

// serveKey answers a hosted repository's public key under the name its
// signatures use.
func (h *handler) serveKey(w http.ResponseWriter, r *http.Request, repo *core.Repository, name string) {
	if repo.Type != core.RepoHosted {
		h.Fail(w, r, fmt.Errorf("proxy repository %s passes the remote's signed indexes through; use the distribution's keys: %w", repo.Name, core.ErrNotFound))
		return
	}
	if want := h.keyFile(repo); name != want {
		h.Fail(w, r, fmt.Errorf("%s signs with keys/%s: %w", repo.Name, want, core.ErrNotFound))
		return
	}
	key, err := h.rsaKey(r.Context(), repo)
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	pemKey, err := publicKeyPEM(key.rsa)
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	h.ServeBytes(w, r, pemKey, "application/x-pem-file", key.created)
}

// signingKey is a repository's RSA key as apk uses it.
type signingKey struct {
	rsa         *rsa.PrivateKey
	created     time.Time
	fingerprint string
}

// rsaKey returns repo's RSA signing key.
func (h *handler) rsaKey(ctx context.Context, repo *core.Repository) (signingKey, error) {
	if h.Signer == nil {
		return signingKey{}, fmt.Errorf("metadata signing is not configured on this server: %w", core.ErrNotImplemented)
	}
	k, err := h.Signer.KeyFor(ctx, repo)
	if err != nil {
		return signingKey{}, err
	}
	pk, ok := k.RSA()
	if !ok {
		return signingKey{}, fmt.Errorf("%s's signing key is %s; apk verifies RSA signatures only: rotate it to rsa4096: %w", repo.Name, k.Algorithm(), core.ErrInvalid)
	}
	return signingKey{rsa: pk, created: k.CreatedAt(), fingerprint: k.Fingerprint()}, nil
}

// serveIndex generates and signs a hosted directory's APKINDEX.tar.gz from
// its packages, without quarantined ones. A directory without packages
// answers an empty signed index: apk reports it as up to date.
func (h *handler) serveIndex(w http.ResponseWriter, r *http.Request, repo *core.Repository, t target) {
	if t.index != "APKINDEX.tar.gz" {
		h.Fail(w, r, fmt.Errorf("hosted repositories serve APKINDEX.tar.gz, which apk-tools 2 and 3 read: %w", core.ErrNotFound))
		return
	}
	ctx := r.Context()
	key, err := h.rsaKey(ctx, repo)
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	dir := t.dirPath() + "/"
	assets, err := h.AllAssets(ctx, repo.ID, dir)
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	blocked, err := h.QuarantinedPaths(ctx, repo.ID)
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	var (
		entries []indexEntry
		mod     = key.created
	)
	for _, a := range assets {
		rest := strings.TrimPrefix(a.Path, dir)
		if strings.Contains(rest, "/") || !strings.HasSuffix(rest, ".apk") || a.Kind != core.AssetContent || blocked[a.Path] {
			continue
		}
		info, ok := storedInfo(a)
		if !ok {
			continue
		}
		entries = append(entries, indexEntry{info: info, size: a.Size, arch: t.arch})
		if a.UpdatedAt.After(mod) {
			mod = a.UpdatedAt
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i].info, entries[j].info
		if a.get("pkgname") != b.get("pkgname") {
			return a.get("pkgname") < b.get("pkgname")
		}
		return a.get("pkgver") < b.get("pkgver")
	})
	mod = mod.UTC().Truncate(time.Second)
	data, err := signedIndex(indexText(entries), repo.Name+" "+t.dirPath(), h.keyFile(repo), key.rsa, mod)
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	h.ServeBytes(w, r, data, indexFiles[t.index], mod)
}

// storedInfo rebuilds the .PKGINFO and checksum kept on an asset.
func storedInfo(a *core.Asset) (pkgInfo, bool) {
	raw, ok := a.Attributes[attrPkgInfo].(map[string]any)
	sum, _ := a.Attributes[attrChecksum].(string)
	if !ok || sum == "" {
		return pkgInfo{}, false
	}
	info := pkgInfo{fields: map[string][]string{}, checksum: sum}
	for k, v := range raw {
		info.fields[k] = repokit.StringList(v)
	}
	return info, true
}

// pkgInfoAttr stores .PKGINFO as an asset attribute.
func pkgInfoAttr(info pkgInfo) map[string]any {
	out := make(map[string]any, len(info.fields))
	for k, v := range info.fields {
		out[k] = v
	}
	return out
}

// listed returns the checksums the cached index of p's directory lists, or
// nil when no index is cached.
func (h *handler) listed(ctx context.Context, repo *core.Repository, p pkgFile) map[string]string {
	a, err := h.Deps.Components.GetAsset(ctx, repo.ID, p.dirPath()+"/APKINDEX.tar.gz")
	if err != nil {
		return nil
	}
	key := a.BlobDigest.String()
	h.mu.Lock()
	m, ok := h.indexes[key]
	h.mu.Unlock()
	if ok {
		return m
	}
	data, err := h.ReadAsset(ctx, repo, a, maxIndexBytes)
	if err != nil {
		return nil
	}
	if m, err = indexChecksums(data); err != nil {
		return nil
	}
	h.mu.Lock()
	if len(h.indexes) >= maxCachedIndexes {
		clear(h.indexes)
	}
	h.indexes[key] = m
	h.mu.Unlock()
	return m
}

// proxyPackage returns repo's cached copy of a package, downloading it on
// first use and refusing bytes that do not match their path or index.
func (h *handler) proxyPackage(ctx context.Context, repo *core.Repository, p string, f pkgFile) (*core.Asset, error) {
	var (
		info    pkgInfo
		readErr error
	)
	listed := h.listed(ctx, repo, f)
	return h.ProxyGet(ctx, repo, repokit.Fetch{
		Path: p, Package: strings.TrimSuffix(f.file, ".apk"), Kind: core.AssetContent,
		MaxBytes: maxPackageBytes, ContentType: "application/vnd.apk",
		Describe: func(ctx context.Context, bs core.BlobStore, a *core.Asset) (*core.Component, map[string]any) {
			rc, err := bs.Get(ctx, a.BlobDigest)
			if err != nil {
				readErr = err
				return nil, nil
			}
			defer rc.Close()
			if info, readErr = readPackage(rc); readErr != nil {
				return nil, nil
			}
			return component(info), map[string]any{attrPkgInfo: pkgInfoAttr(info), attrChecksum: info.checksum, attrArch: f.arch}
		},
		// The remote's bytes are at fault, not the request: the errors
		// lose core.ErrInvalid so the client gets 502, not 400.
		Verify: func(context.Context, core.BlobStore, *core.Asset) error {
			err := readErr
			if err == nil {
				err = checkProxied(info, f, f.arch, listed)
			}
			if err != nil {
				return errors.New(err.Error())
			}
			return nil
		},
	})
}

// component is the component of a package: its name and version, with the
// license and origin.
func component(info pkgInfo) *core.Component {
	attrs := map[string]any{}
	if l := strings.TrimSpace(info.get("license")); l != "" {
		attrs["license"] = []string{l} // license policies read it
	}
	if o := info.get("origin"); o != "" {
		attrs["origin"] = o
	}
	return &core.Component{Name: info.get("pkgname"), Version: info.get("pkgver"), Attributes: attrs}
}

// put stores an uploaded package under [{dir}/]{arch}/{name}-{version}.apk.
func (h *handler) put(w http.ResponseWriter, r *http.Request) {
	repo := core.RepositoryFrom(r.Context())
	r, target, ok := h.AuthorizeWrite(w, r, repo)
	if !ok {
		return
	}
	ctx := r.Context()
	p, err := repokit.RequestPath(r, "")
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	t, ok := parsePath(p)
	if !ok || t.index != "" || t.key != "" {
		h.Fail(w, r, fmt.Errorf("upload to [{dir}/]{arch}/{name}-{version}-r{n}.apk, e.g. v3.25/main/x86_64/acme-1.0.0-r0.apk: %w", core.ErrInvalid))
		return
	}
	tmp, err := os.CreateTemp("", "hangar-apk-*")
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	defer func() { _ = tmp.Close(); _ = os.Remove(tmp.Name()) }()
	n, err := io.Copy(tmp, archive.Limit(r.Body, maxPackageBytes, "apk package"))
	if err == nil {
		_, err = tmp.Seek(0, io.SeekStart)
	}
	if err != nil {
		h.Fail(w, r, fmt.Errorf("read the package: %w", err))
		return
	}
	info, err := readPackage(tmp)
	if err == nil {
		err = checkPackage(info, t.pkgFile, t.arch)
	}
	if err == nil {
		err = core.CheckQuota(ctx, h.Deps.Components, target, n)
	}
	if err == nil {
		_, err = tmp.Seek(0, io.SeekStart)
	}
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	bs, err := h.Deps.Blobs.ForRepository(ctx, target)
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	d, size, err := bs.Put(ctx, tmp)
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	comp := component(info)
	comp.Attributes["uploaded"] = time.Now().UTC().Format(time.RFC3339)
	if _, _, err := h.Deps.Components.Publish(ctx, target, core.PublishRequest{
		Component: comp,
		Assets: []*core.Asset{{
			Path: p, Kind: core.AssetContent, BlobDigest: d, Size: size, ContentType: "application/vnd.apk",
			Checksums:  map[string]string{"sha256": d.Hex()},
			Attributes: map[string]any{attrPkgInfo: pkgInfoAttr(info), attrChecksum: info.checksum, attrArch: t.arch},
		}},
	}); err != nil {
		h.Fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"name": info.get("pkgname"), "version": info.get("pkgver"), "arch": info.get("arch"),
		"checksum": info.checksum, "sha256": d.Hex(), "url": h.RepoURL(repo) + p,
	})
}
