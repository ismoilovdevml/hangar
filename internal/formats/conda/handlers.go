package conda

import (
	"context"
	"crypto/md5" //nolint:gosec // repodata lists each package's md5
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/ismoilovdevml/hangar/internal/archive"
	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats/internal/repokit"
)

const contentTypeJSON = "application/json"

// metadataFiles are the subdir documents a proxy passes through, with the
// content type they are stored with. Sharded repodata
// (repodata_shards.msgpack.zst) and JLAP are left out on purpose: a client
// that gets 404 for them reads repodata.json, and shard files live one
// directory deeper than the routes serve.
var metadataFiles = map[string]string{
	"repodata.json":         contentTypeJSON,
	"repodata.json.zst":     "application/zstd",
	"repodata.json.bz2":     "application/x-bzip2",
	"current_repodata.json": contentTypeJSON,
}

func contentType(ext string) string {
	if ext == ".tar.bz2" {
		return "application/x-bzip2"
	}
	return "application/octet-stream"
}

// read resolves and authorizes a read of the request's repository.
func (h *handler) read(w http.ResponseWriter, r *http.Request) (*core.Repository, *http.Request, bool) {
	repo := core.RepositoryFrom(r.Context())
	if repo == nil {
		h.Fail(w, r, fmt.Errorf("no repository: %w", core.ErrNotFound))
		return nil, r, false
	}
	r, ok := h.Authorize(w, r, repo, core.ActionRead)
	return repo, r, ok
}

// channeldata serves a proxy's channeldata.json; hosted channels have none
// (conda only shows it in `conda search --info` and navigator).
func (h *handler) channeldata(w http.ResponseWriter, r *http.Request) {
	repo, r, ok := h.read(w, r)
	if !ok {
		return
	}
	if repo.Type != core.RepoProxy {
		h.Fail(w, r, fmt.Errorf("hosted channels have no channeldata.json: %w", core.ErrNotFound))
		return
	}
	a, err := h.ProxyGet(r.Context(), repo, repokit.Fetch{
		Path: "channeldata.json", TTL: repokit.MetadataTTL(repo, DefaultMetadataTTL),
		Kind: core.AssetMetadata, MaxBytes: maxRepodataBytes, ContentType: contentTypeJSON,
	})
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	h.ServeAsset(w, r, repo, a)
}

// get serves a subdir's repodata or one of its packages.
func (h *handler) get(w http.ResponseWriter, r *http.Request) {
	repo, r, ok := h.read(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	subdir, file := chi.URLParam(r, "subdir"), chi.URLParam(r, "file")
	if !subdirRE.MatchString(subdir) {
		h.Fail(w, r, fmt.Errorf("%s is no conda subdir: %w", subdir, core.ErrNotFound))
		return
	}
	if ct, ok := metadataFiles[file]; ok {
		switch {
		case repo.Type == core.RepoHosted && (file == "repodata.json" || file == "current_repodata.json"):
			h.serveRepodata(w, r, repo, subdir)
		case repo.Type == core.RepoHosted:
			h.Fail(w, r, fmt.Errorf("hosted channels serve repodata.json uncompressed: %w", core.ErrNotFound))
		default:
			a, err := h.ProxyGet(ctx, repo, repokit.Fetch{
				Path: subdir + "/" + file, TTL: repokit.MetadataTTL(repo, DefaultMetadataTTL),
				Kind: core.AssetMetadata, MaxBytes: maxRepodataBytes, ContentType: ct,
			})
			if err != nil {
				h.Fail(w, r, err)
				return
			}
			h.ServeAsset(w, r, repo, a)
		}
		return
	}
	p, ok := parseFile(file)
	if !ok {
		h.Fail(w, r, fmt.Errorf("%s/%s is no conda package path: %w", subdir, file, core.ErrNotFound))
		return
	}
	var (
		a   *core.Asset
		err error
	)
	if repo.Type == core.RepoProxy {
		a, err = h.proxyPackage(ctx, repo, subdir, file, p)
	} else {
		a, err = h.Deps.Components.GetAsset(ctx, repo.ID, subdir+"/"+file)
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

// proxyPackage returns repo's cached copy of a package, downloading it on
// first use. A download whose info/index.json does not match its file name
// and subdir is refused.
func (h *handler) proxyPackage(ctx context.Context, repo *core.Repository, subdir, file string, p pkgFile) (*core.Asset, error) {
	// Describe runs first and reads info/index.json; Verify refuses the
	// download when it is missing or does not match the path.
	var (
		idx     map[string]any
		readErr error
	)
	return h.ProxyGet(ctx, repo, repokit.Fetch{
		Path: subdir + "/" + file, Package: p.name, Kind: core.AssetContent,
		MaxBytes: maxPackageBytes, ContentType: contentType(p.ext),
		Describe: func(ctx context.Context, bs core.BlobStore, a *core.Asset) (*core.Component, map[string]any) {
			rc, err := bs.Get(ctx, a.BlobDigest)
			if err != nil {
				readErr = err
				return nil, nil
			}
			defer rc.Close()
			if idx, readErr = readIndex(rc, a.Size, p.ext); readErr != nil {
				return nil, nil
			}
			comp := map[string]any{}
			if l := licenses(idx); l != nil {
				comp["license"] = l // license policies read it
			}
			return &core.Component{Name: p.name, Version: p.version, Attributes: comp},
				map[string]any{attrIndex: idx, attrSubdir: subdir, attrBuild: p.build}
		},
		// The remote's bytes are at fault, not the request: the errors
		// lose core.ErrInvalid so the client gets 502, not 400.
		Verify: func(context.Context, core.BlobStore, *core.Asset) error {
			err := readErr
			if err == nil {
				err = checkIndex(idx, p, subdir)
			}
			if err != nil {
				return errors.New(err.Error())
			}
			return nil
		},
	})
}

// serveRepodata generates a hosted subdir's repodata.json from the stored
// packages' index.json, without quarantined packages. A subdir without
// packages answers an empty document: conda reads noarch next to the
// platform subdir and fails on a 404.
func (h *handler) serveRepodata(w http.ResponseWriter, r *http.Request, repo *core.Repository, subdir string) {
	ctx := r.Context()
	assets, err := h.AllAssets(ctx, repo.ID, subdir+"/")
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	blocked, err := h.QuarantinedPaths(ctx, repo.ID)
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	tarballs, condas := map[string]any{}, map[string]any{}
	var mod time.Time
	for _, a := range assets {
		dir, file := path.Split(a.Path)
		p, ok := parseFile(file)
		if !ok || dir != subdir+"/" || a.Kind != core.AssetContent || blocked[a.Path] {
			continue
		}
		idx, ok := a.Attributes[attrIndex].(map[string]any)
		if !ok {
			continue
		}
		rec := make(map[string]any, len(idx)+4)
		for k, v := range idx {
			rec[k] = v
		}
		rec["md5"], rec["sha256"], rec["size"] = a.Checksums["md5"], a.BlobDigest.Hex(), a.Size
		if _, ok := rec["subdir"]; !ok {
			rec["subdir"] = subdir
		}
		if p.ext == ".conda" {
			condas[file] = rec
		} else {
			tarballs[file] = rec
		}
		if a.UpdatedAt.After(mod) {
			mod = a.UpdatedAt
		}
	}
	data, err := json.Marshal(map[string]any{
		"info":             map[string]any{"subdir": subdir},
		"packages":         tarballs,
		"packages.conda":   condas,
		"removed":          []string{},
		"repodata_version": 1,
	})
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	h.ServeBytes(w, r, data, contentTypeJSON, mod)
}

// put stores an uploaded package under {subdir}/{file}: the path rattler-build
// upload artifactory and `curl -T` use.
func (h *handler) put(w http.ResponseWriter, r *http.Request) {
	repo := core.RepositoryFrom(r.Context())
	r, target, ok := h.AuthorizeWrite(w, r, repo)
	if !ok {
		return
	}
	ctx := r.Context()
	subdir, file := chi.URLParam(r, "subdir"), chi.URLParam(r, "file")
	p, ok := parseFile(file)
	if !ok || !subdirRE.MatchString(subdir) {
		h.Fail(w, r, fmt.Errorf("upload to {subdir}/{name}-{version}-{build}.conda or .tar.bz2: %w", core.ErrInvalid))
		return
	}
	tmp, err := os.CreateTemp("", "hangar-conda-*")
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	defer func() { _ = tmp.Close(); _ = os.Remove(tmp.Name()) }()
	sum := md5.New() //nolint:gosec // repodata's md5
	n, err := io.Copy(io.MultiWriter(tmp, sum), archive.Limit(r.Body, maxPackageBytes, "conda package"))
	if err != nil {
		h.Fail(w, r, fmt.Errorf("read the package: %w", err))
		return
	}
	idx, err := readIndex(tmp, n, p.ext)
	if err == nil {
		err = checkIndex(idx, p, subdir)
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
	if l := licenses(idx); l != nil {
		comp["license"] = l
	}
	md5sum := hex.EncodeToString(sum.Sum(nil))
	if _, _, err := h.Deps.Components.Publish(ctx, target, core.PublishRequest{
		Component: &core.Component{Name: p.name, Version: p.version, Attributes: comp},
		Assets: []*core.Asset{{
			Path: subdir + "/" + file, Kind: core.AssetContent, BlobDigest: d, Size: size, ContentType: contentType(p.ext),
			Checksums:  map[string]string{"md5": md5sum, "sha256": d.Hex()},
			Attributes: map[string]any{attrIndex: idx, attrSubdir: subdir, attrBuild: p.build},
		}},
	}); err != nil {
		h.Fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", contentTypeJSON)
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"name": p.name, "version": p.version, "build": p.build, "subdir": subdir,
		"md5": md5sum, "sha256": d.Hex(), "url": h.RepoURL(repo) + subdir + "/" + file,
	})
}
