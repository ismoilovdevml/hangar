package cran

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/md5" //nolint:gosec // PACKAGES lists each package's MD5sum
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/ismoilovdevml/hangar/internal/archive"
	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats/internal/repokit"
)

func contentType(typ string) string {
	switch typ {
	case typeWin:
		return "application/zip"
	default:
		return "application/gzip"
	}
}

// get serves an index, a package or (proxies) Meta/*.rds.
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
		h.Fail(w, r, fmt.Errorf("%s is no CRAN repository path: %w", p, core.ErrNotFound))
		return
	}
	switch {
	case t.index != "" && repo.Type == core.RepoHosted:
		h.serveIndex(w, r, repo, t)
		return
	case t.meta == "archive.rds" && repo.Type == core.RepoHosted:
		h.serveArchive(w, r, repo)
		return
	case t.meta != "" && repo.Type == core.RepoHosted:
		h.Fail(w, r, fmt.Errorf("hosted repositories serve src/contrib/Meta/archive.rds only: %w", core.ErrNotFound))
		return
	case t.index != "" || t.meta != "":
		a, err := h.ProxyGet(ctx, repo, repokit.Fetch{
			Path: p, TTL: repokit.MetadataTTL(repo, DefaultMetadataTTL),
			Kind: core.AssetMetadata, MaxBytes: maxIndexBytes, ContentType: metaContentType(t),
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
		a, err = h.proxyPackage(ctx, repo, p, t)
	} else {
		a, err = h.Deps.Components.GetAsset(ctx, repo.ID, t.assetPath())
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

func metaContentType(t target) string {
	if t.index != "" {
		return indexFiles[t.index]
	}
	return "application/octet-stream"
}

// proxyPackage returns repo's cached copy of a package, downloading it from
// the same path on the remote on first use. A source package is cached
// under its current path even when it was requested from Archive/ (CRAN
// moves superseded versions there), so both paths share one copy. A
// download whose DESCRIPTION does not match its file name is refused.
func (h *handler) proxyPackage(ctx context.Context, repo *core.Repository, reqPath string, t target) (*core.Asset, error) {
	var (
		desc    map[string]string
		readErr error
	)
	f := repokit.Fetch{
		Path: t.assetPath(), Package: t.pkg.name, Kind: core.AssetContent,
		MaxBytes: maxPackageBytes, ContentType: contentType(t.typ),
		Describe: func(ctx context.Context, bs core.BlobStore, a *core.Asset) (*core.Component, map[string]any) {
			rc, err := bs.Get(ctx, a.BlobDigest)
			if err != nil {
				readErr = err
				return nil, nil
			}
			defer rc.Close()
			if desc, readErr = readDescription(rc, a.Size, t.typ, t.pkg.name); readErr != nil {
				return nil, nil
			}
			comp := map[string]any{}
			if l := licenses(desc); l != nil {
				comp["license"] = l // license policies read it
			}
			return &core.Component{Name: t.pkg.name, Version: t.pkg.version, Attributes: comp},
				map[string]any{attrDescription: descriptionAttr(desc), attrType: t.typ}
		},
		// The remote's bytes are at fault, not the request: the errors
		// lose core.ErrInvalid so the client gets 502, not 400.
		Verify: func(context.Context, core.BlobStore, *core.Asset) error {
			err := readErr
			if err == nil {
				err = checkDescription(desc, t.pkg, t.typ)
			}
			if err != nil {
				return errors.New(err.Error())
			}
			return nil
		},
	}
	if t.archive {
		// Archived versions live only under Archive/ on the remote.
		f.URL = strings.TrimSuffix(remoteRoot(repo), "/") + "/" + repokit.RemotePath(reqPath)
	}
	return h.ProxyGet(ctx, repo, f)
}

// remoteRoot is a proxy's remote URL.
func remoteRoot(repo *core.Repository) string {
	if repo.Config.Proxy == nil || repo.Config.Proxy.RemoteURL == "" {
		return DefaultRemoteURL
	}
	return repo.Config.Proxy.RemoteURL
}

// serveIndex generates a hosted contrib directory's PACKAGES (plain or
// gzipped) from the stored packages' DESCRIPTION, without quarantined
// packages. A directory without packages answers an empty index: R reads
// the binary directory before falling back to source and warns on a 404.
// PACKAGES.rds answers 404: R then reads PACKAGES.gz.
func (h *handler) serveIndex(w http.ResponseWriter, r *http.Request, repo *core.Repository, t target) {
	if t.index == "PACKAGES.rds" {
		h.Fail(w, r, fmt.Errorf("hosted repositories serve PACKAGES and PACKAGES.gz: %w", core.ErrNotFound))
		return
	}
	ctx := r.Context()
	assets, err := h.AllAssets(ctx, repo.ID, t.dir+"/")
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	blocked, err := h.QuarantinedPaths(ctx, repo.ID)
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	type rec struct {
		name, version string
		desc          map[string]any
		md5           string
	}
	var (
		recs []rec
		mod  time.Time
	)
	for _, a := range assets {
		at, ok := parsePath(a.Path)
		if !ok || at.dir != t.dir || at.index != "" || at.meta != "" || a.Kind != core.AssetContent || blocked[a.Path] {
			continue
		}
		d, ok := a.Attributes[attrDescription].(map[string]any)
		if !ok {
			continue
		}
		recs = append(recs, rec{name: at.pkg.name, version: at.pkg.version, desc: d, md5: a.Checksums["md5"]})
		if a.UpdatedAt.After(mod) {
			mod = a.UpdatedAt
		}
	}
	sort.Slice(recs, func(i, j int) bool {
		if recs[i].name != recs[j].name {
			return recs[i].name < recs[j].name
		}
		return recs[i].version < recs[j].version
	})
	var buf bytes.Buffer
	for i, rc := range recs {
		if i > 0 {
			buf.WriteByte('\n')
		}
		for _, k := range indexFields {
			v, _ := rc.desc[k].(string)
			if v = strings.TrimSpace(v); v != "" {
				fmt.Fprintf(&buf, "%s: %s\n", k, v)
			}
		}
		if rc.md5 != "" {
			fmt.Fprintf(&buf, "MD5sum: %s\n", rc.md5)
		}
	}
	data := buf.Bytes()
	if t.index == "PACKAGES.gz" {
		var gz bytes.Buffer
		zw := gzip.NewWriter(&gz)
		_, _ = zw.Write(data)
		if err := zw.Close(); err != nil {
			h.Fail(w, r, err)
			return
		}
		data = gz.Bytes()
	}
	h.ServeBytes(w, r, data, indexFiles[t.index], mod)
}

// serveArchive generates a hosted repository's src/contrib/Meta/archive.rds
// from its source packages, without quarantined ones: every version, so
// remotes::install_version finds the versions PACKAGES' duplicates filter
// hides, at their Archive/ paths.
func (h *handler) serveArchive(w http.ResponseWriter, r *http.Request, repo *core.Repository) {
	ctx := r.Context()
	assets, err := h.AllAssets(ctx, repo.ID, "src/contrib/")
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
		entries []archiveEntry
		mod     time.Time
	)
	for _, a := range assets {
		at, ok := parsePath(a.Path)
		if !ok || at.dir != "src/contrib" || at.index != "" || at.meta != "" || a.Kind != core.AssetContent || blocked[a.Path] {
			continue
		}
		entries = append(entries, archiveEntry{name: at.pkg.name, version: at.pkg.version, size: a.Size, mtime: a.CreatedAt})
		if a.UpdatedAt.After(mod) {
			mod = a.UpdatedAt
		}
	}
	h.ServeBytes(w, r, archiveRDS(entries), "application/octet-stream", mod)
}

// put stores an uploaded package under {contrib}/{name}_{version}{ext}: the
// path `curl -T` uses, as for Nexus and Artifactory R repositories.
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
	if !ok || t.index != "" || t.meta != "" || t.archive {
		h.Fail(w, r, fmt.Errorf("upload to src/contrib/{name}_{version}.tar.gz, bin/windows/contrib/{R x.y}/{name}_{version}.zip or bin/macosx[/{flavour}]/contrib/{R x.y}/{name}_{version}.tgz: %w", core.ErrInvalid))
		return
	}
	tmp, err := os.CreateTemp("", "hangar-cran-*")
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	defer func() { _ = tmp.Close(); _ = os.Remove(tmp.Name()) }()
	sum := md5.New() //nolint:gosec // PACKAGES' MD5sum
	n, err := io.Copy(io.MultiWriter(tmp, sum), archive.Limit(r.Body, maxPackageBytes, "R package"))
	if err != nil {
		h.Fail(w, r, fmt.Errorf("read the package: %w", err))
		return
	}
	desc, err := readDescription(tmp, n, t.typ, t.pkg.name)
	if err == nil {
		err = checkDescription(desc, t.pkg, t.typ)
	}
	if err == nil {
		// The quota is checked before the package is stored.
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
	comp := map[string]any{"uploaded": time.Now().UTC().Format(time.RFC3339)}
	if l := licenses(desc); l != nil {
		comp["license"] = l
	}
	md5sum := hex.EncodeToString(sum.Sum(nil))
	if _, _, err := h.Deps.Components.Publish(ctx, target, core.PublishRequest{
		Component: &core.Component{Name: t.pkg.name, Version: t.pkg.version, Attributes: comp},
		Assets: []*core.Asset{{
			Path: t.assetPath(), Kind: core.AssetContent, BlobDigest: d, Size: size, ContentType: contentType(t.typ),
			Checksums:  map[string]string{"md5": md5sum, "sha256": d.Hex()},
			Attributes: map[string]any{attrDescription: descriptionAttr(desc), attrType: t.typ},
		}},
	}); err != nil {
		h.Fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"name": t.pkg.name, "version": t.pkg.version, "type": t.typ,
		"md5": md5sum, "sha256": d.Hex(), "url": h.RepoURL(repo) + t.assetPath(),
	})
}
