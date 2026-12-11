package composer

import (
	"archive/zip"
	"context"
	"crypto/sha1" //nolint:gosec // Composer's dist "shasum" is sha1
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/ismoilovdevml/hangar/internal/archive"
	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats/internal/repokit"
	"github.com/ismoilovdevml/hangar/internal/routing"
)

// distRequest is a parsed dists/{vendor}/{package}/{version}/{ref}.{ext} path.
type distRequest struct {
	name, version, ref, typ, path string
}

func parseDist(vendor, pkg, version, file string) (distRequest, bool) {
	name := vendor + "/" + pkg
	v, err := url.PathUnescape(version)
	if err != nil || !packageRE.MatchString(name) || !versionRE.MatchString(v) {
		return distRequest{}, false
	}
	ref, typ := strings.TrimSuffix(file, ".zip"), "zip"
	if strings.HasSuffix(file, ".tar") {
		ref, typ = strings.TrimSuffix(file, ".tar"), "tar"
	} else if !strings.HasSuffix(file, ".zip") {
		return distRequest{}, false
	}
	if !refRE.MatchString(ref) {
		return distRequest{}, false
	}
	return distRequest{name: name, version: v, ref: ref, typ: typ, path: distPath(name, v, ref, typ)}, true
}

// serveDist serves a version's archive: stored (hosted), cached or fetched
// (proxy), or from the first member that has it (group).
func (h *handler) serveDist(w http.ResponseWriter, r *http.Request) {
	repo, r, ok := h.read(w, r)
	if !ok {
		return
	}
	d, ok := parseDist(chi.URLParam(r, "vendor"), chi.URLParam(r, "package"), chi.URLParam(r, "version"), chi.URLParam(r, "file"))
	if !ok {
		h.fail(w, r, fmt.Errorf("%s is no archive path: %w", r.URL.Path, core.ErrNotFound))
		return
	}
	ctx := r.Context()
	var (
		a     *core.Asset
		owner = repo
		err   error
	)
	switch repo.Type {
	case core.RepoHosted:
		a, err = h.Deps.Components.GetAsset(ctx, repo.ID, d.path)
	case core.RepoProxy:
		a, err = h.proxyDist(ctx, repo, d)
	default:
		var leaves []repokit.Leaf
		if leaves, err = h.Leaves(ctx, repo); err == nil {
			a, owner, err = h.FindInLeaves(ctx, leaves, d.path, d.name, func(ctx context.Context, m *core.Repository) (*core.Asset, error) {
				return h.proxyDist(ctx, m, d)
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

// proxyDist returns repo's cached copy of an archive, downloading it from
// the URL the remote's metadata lists for that version and reference.
func (h *handler) proxyDist(ctx context.Context, repo *core.Repository, d distRequest) (*core.Asset, error) {
	// Routing rules apply to cached archives too.
	if err := routing.Check(ctx, repo, d.name); err != nil {
		return nil, err
	}
	if a, err := h.Deps.Components.GetAsset(ctx, repo.ID, d.path); err == nil {
		return a, nil
	} else if !errors.Is(err, core.ErrNotFound) {
		return nil, err
	}
	var (
		origin string
		meta   map[string]any
	)
	for _, dev := range []bool{devVersion(d.version), !devVersion(d.version)} {
		es, err := h.proxyEntries(ctx, repo, d.name, dev)
		if err != nil {
			if errors.Is(err, core.ErrNotFound) {
				continue
			}
			return nil, err
		}
		for _, e := range es {
			if e.path == d.path {
				origin, meta = e.origin, e.doc
			}
		}
		if origin != "" {
			break
		}
	}
	if origin == "" {
		return nil, fmt.Errorf("%s %s has no archive %s: %w", d.name, d.version, d.ref, core.ErrNotFound)
	}
	vendor, pkg := splitName(d.name)
	related := DefaultDistHosts
	if u, err := url.Parse(origin); err == nil && u.Host == "api.github.com" {
		origin = originURL(origin)
	}
	ct := contentTypeZip
	if d.typ == "tar" {
		ct = "application/x-tar"
	}
	// Packagist lists a sha1 for some archives (GitHub zipballs have
	// none): one that does not match is not stored.
	var shasum string
	if dist, ok := meta["dist"].(map[string]any); ok {
		shasum, _ = dist["shasum"].(string)
	}
	return h.ProxyGet(ctx, repo, repokit.Fetch{
		Path: d.path, URL: origin, RelatedHosts: related, Package: d.name,
		Kind: core.AssetContent, ContentType: ct, MaxBytes: maxArchiveBytes,
		Verify: func(ctx context.Context, bs core.BlobStore, a *core.Asset) error {
			if shasum == "" {
				return nil
			}
			rc, err := bs.Get(ctx, a.BlobDigest)
			if err != nil {
				return err
			}
			defer func() { _ = rc.Close() }()
			sum := sha1.New() //nolint:gosec // Composer's shasum
			if _, err := io.Copy(sum, rc); err != nil {
				return err
			}
			if got := hex.EncodeToString(sum.Sum(nil)); !strings.EqualFold(got, shasum) {
				return fmt.Errorf("sha1 %s, the metadata lists %s", got, shasum)
			}
			return nil
		},
		Attributes: map[string]any{repokit.AttrRemoteURL: origin},
		Describe: func(_ context.Context, _ core.BlobStore, _ *core.Asset) (*core.Component, map[string]any) {
			attrs := map[string]any{attrRef: d.ref, attrDistType: d.typ}
			if l := licenses(meta["license"]); len(l) > 0 {
				attrs["license"] = l // license policies read it
			}
			if desc, _ := meta["description"].(string); desc != "" {
				attrs["description"] = desc
			}
			return &core.Component{Namespace: vendor, Name: pkg, Version: d.version, Attributes: attrs}, nil
		},
	})
}

// manifestKeys are the composer.json fields kept in a version's metadata.
var manifestKeys = []string{
	"description", "type", "keywords", "homepage", "readme", "license", "authors", "support", "funding",
	"require", "require-dev", "conflict", "replace", "provide", "suggest",
	"autoload", "autoload-dev", "include-path", "target-dir", "bin", "extra", "archive", "abandoned",
	"non-feature-branches", "minimum-stability", "prefer-stable",
}

// upload serves PUT packages/upload/{vendor}/{package}/{version}: a zip
// archive with composer.json at its root or in its single top directory.
func (h *handler) upload(w http.ResponseWriter, r *http.Request) {
	repo := core.RepositoryFrom(r.Context())
	r, target, ok := h.AuthorizeWrite(w, r, repo)
	if !ok {
		return
	}
	ctx := r.Context()
	vendor, pkg := strings.ToLower(chi.URLParam(r, "vendor")), strings.ToLower(chi.URLParam(r, "package"))
	name := vendor + "/" + pkg
	version, err := url.PathUnescape(chi.URLParam(r, "version"))
	if err != nil || !packageRE.MatchString(name) || !versionRE.MatchString(version) {
		h.fail(w, r, fmt.Errorf("upload to packages/upload/{vendor}/{package}/{version} with a valid package name and version: %w", core.ErrInvalid))
		return
	}
	tmp, err := os.CreateTemp("", "hangar-composer-*.zip")
	if err != nil {
		h.fail(w, r, err)
		return
	}
	defer func() { _ = tmp.Close(); _ = os.Remove(tmp.Name()) }()
	sum := sha1.New() //nolint:gosec // Composer's shasum
	n, err := io.Copy(io.MultiWriter(tmp, sum), archive.Limit(r.Body, maxArchiveBytes, "package archive"))
	if err != nil {
		h.fail(w, r, fmt.Errorf("read the archive: %w", err))
		return
	}
	manifest, err := readManifest(tmp, n)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if mn, _ := manifest["name"].(string); mn != "" && strings.ToLower(mn) != name {
		h.fail(w, r, fmt.Errorf("composer.json names %q, the upload path %q: %w", mn, name, core.ErrInvalid))
		return
	}
	if mv, _ := manifest["version"].(string); mv != "" && mv != version && "v"+mv != version && mv != "v"+version {
		h.fail(w, r, fmt.Errorf("composer.json has version %q, the upload path %q: %w", mv, version, core.ErrInvalid))
		return
	}
	keep := map[string]any{}
	for _, k := range manifestKeys {
		if v, ok := manifest[k]; ok {
			keep[k] = v
		}
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		h.fail(w, r, err)
		return
	}
	// The quota is checked before the archive is stored, not only when the
	// version is published.
	if st, err := tmp.Stat(); err == nil {
		if err := core.CheckQuota(ctx, h.Deps.Components, target, st.Size()); err != nil {
			h.fail(w, r, err)
			return
		}
	}
	bs, err := h.Deps.Blobs.ForRepository(ctx, target)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	d, size, err := bs.Put(ctx, tmp)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	shasum := hex.EncodeToString(sum.Sum(nil))
	attrs := map[string]any{attrManifest: keep, attrShasum: shasum, attrRef: shasum, attrDistType: "zip",
		"uploaded": time.Now().UTC().Format(time.RFC3339)}
	if l := licenses(manifest["license"]); len(l) > 0 {
		attrs["license"] = l
	}
	if desc, _ := manifest["description"].(string); desc != "" {
		attrs["description"] = desc
	}
	// One path per version, so the write policy decides whether an upload
	// of other bytes for a released version replaces it (allow) or is
	// refused (allow_once, deny); the dist reference is the content's sha1.
	p := distPath(name, version, hostedFile, "zip")
	if _, _, err := h.Deps.Components.Publish(ctx, target, core.PublishRequest{
		Component: &core.Component{Namespace: vendor, Name: pkg, Version: version, Attributes: attrs},
		Assets: []*core.Asset{{Path: p, Kind: core.AssetContent, BlobDigest: d, Size: size, ContentType: contentTypeZip,
			Checksums: map[string]string{"sha1": shasum, "sha256": d.Hex()}}},
	}); err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"status": "success", "name": name, "version": version, "url": h.repoURL(repo) + "/" + p})
}

// readManifest returns composer.json of a zip archive: at its root, or in
// its only top-level directory (GitHub's zipballs, git archive --prefix).
func readManifest(f *os.File, size int64) (map[string]any, error) {
	zr, err := zip.NewReader(f, size)
	if err != nil {
		return nil, fmt.Errorf("the upload is not a zip archive: %w: %w", err, core.ErrInvalid)
	}
	var found *zip.File
	tops := map[string]bool{}
	for _, zf := range zr.File {
		name := strings.TrimPrefix(path.Clean("/"+zf.Name), "/")
		if top, _, ok := strings.Cut(name, "/"); ok {
			tops[top] = true
		} else {
			tops[name] = true
		}
		switch {
		case name == "composer.json":
			found = zf
		case found == nil && strings.Count(name, "/") == 1 && strings.HasSuffix(name, "/composer.json"):
			found = zf
		}
	}
	if found == nil || (found.Name != "composer.json" && len(tops) != 1) {
		return nil, fmt.Errorf("the archive has no composer.json at its root or in its only top-level directory: %w", core.ErrInvalid)
	}
	rc, err := found.Open()
	if err != nil {
		return nil, fmt.Errorf("composer.json: %w: %w", err, core.ErrInvalid)
	}
	defer rc.Close()
	var m map[string]any
	if err := json.NewDecoder(archive.Limit(rc, maxManifestBytes, "composer.json")).Decode(&m); err != nil {
		return nil, fmt.Errorf("composer.json: %w: %w", err, core.ErrInvalid)
	}
	return m, nil
}

// licenses reads composer.json's license: one SPDX identifier or a list.
func licenses(v any) []string {
	switch l := v.(type) {
	case string:
		if l != "" {
			return []string{l}
		}
	case []any:
		var out []string
		for _, x := range l {
			if s, ok := x.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}
