package terraform

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/ismoilovdevml/hangar/internal/archive"
	"github.com/ismoilovdevml/hangar/internal/core"
)

const (
	// maxModuleArchive bounds one uploaded module archive.
	maxModuleArchive = 256 << 20
	// maxModuleUnpacked bounds the uncompressed size checked on upload.
	maxModuleUnpacked = 1 << 30
	maxModuleEntries  = 100000
)

// errNoModuleProxy answers module requests to a proxy repository.
var errNoModuleProxy = fmt.Errorf("module proxying is not supported yet; publish modules to a hosted repository: %w", core.ErrNotFound)

// moduleVersions answers GET v1/modules/{namespace}/{name}/{system}/versions.
func (h *handler) moduleVersions(w http.ResponseWriter, r *http.Request) {
	repo := core.RepositoryFrom(r.Context())
	ctx, ok := h.authorize(w, r, repo, core.ActionRead)
	if !ok {
		return
	}
	m, err := moduleParams(r)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	versions, err := h.moduleVersionList(ctx, repo, m, 0)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	if len(versions) == 0 {
		h.writeError(w, r, fmt.Errorf("module %s: %w", m, core.ErrNotFound))
		return
	}
	type version struct {
		Version string `json:"version"`
	}
	list := make([]version, 0, len(versions))
	for _, v := range versions {
		list = append(list, version{Version: v})
	}
	writeJSON(w, http.StatusOK, map[string]any{"modules": []map[string]any{{"versions": list}}})
}

// moduleDownload answers GET .../{version}/download: 204 with the archive
// URL in X-Terraform-Get.
func (h *handler) moduleDownload(w http.ResponseWriter, r *http.Request) {
	repo := core.RepositoryFrom(r.Context())
	ctx, ok := h.authorize(w, r, repo, core.ActionRead)
	if !ok {
		return
	}
	m, err := moduleParams(r)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	version := chi.URLParam(r, "version")
	if !validVersion(version) {
		h.writeError(w, r, fmt.Errorf("module %s: no version %q: %w", m, version, core.ErrNotFound))
		return
	}
	if _, _, err := h.openModule(ctx, repo, m, version, 0); err != nil {
		h.writeError(w, r, err)
		return
	}
	u, err := h.archiveURL(ctx, repo, m.archivePath(version))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	// go-getter takes the archive type from "archive" and drops the parameter.
	sep := "?"
	if strings.Contains(u, "?") {
		sep = "&"
	}
	w.Header().Set("X-Terraform-Get", u+sep+"archive=tar.gz")
	w.WriteHeader(http.StatusNoContent)
}

// moduleArchive answers GET/HEAD .../{version}.tar.gz.
func (h *handler) moduleArchive(w http.ResponseWriter, r *http.Request) {
	repo := core.RepositoryFrom(r.Context())
	ctx, ok := h.authorizeDownload(w, r, repo)
	if !ok {
		return
	}
	m, err := moduleParams(r)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	version, ok := strings.CutSuffix(chi.URLParam(r, "file"), moduleArchiveSuffix)
	if !ok || !validVersion(version) {
		h.writeError(w, r, fmt.Errorf("no such module archive: %w", core.ErrNotFound))
		return
	}
	asset, owner, err := h.openModule(ctx, repo, m, version, 0)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	h.serveAsset(w, r.WithContext(ctx), asset, owner, m.Name+"-"+m.System+"-"+version+moduleArchiveSuffix)
}

func moduleParams(r *http.Request) (module, error) {
	ns, e1 := url.PathUnescape(chi.URLParam(r, "namespace"))
	name, e2 := url.PathUnescape(chi.URLParam(r, "name"))
	system, e3 := url.PathUnescape(chi.URLParam(r, "system"))
	if e1 != nil || e2 != nil || e3 != nil {
		return module{}, fmt.Errorf("not a module address: %w", core.ErrNotFound)
	}
	return parseModule(ns, name, system)
}

// moduleVersionList lists the versions repo can serve of m.
func (h *handler) moduleVersionList(ctx context.Context, repo *core.Repository, m module, depth int) ([]string, error) {
	switch repo.Type {
	case core.RepoGroup:
		var all []string
		err := h.eachMember(ctx, repo, depth, m.routingName(), func(mem *core.Repository) error {
			vs, err := h.moduleVersionList(ctx, mem, m, depth+1)
			if err != nil && !errors.Is(err, core.ErrNotFound) {
				h.log.WarnContext(ctx, "group member module versions failed", "group", repo.Name, "member", mem.Name, "module", m.String(), "err", err)
			}
			all = append(all, vs...)
			return nil
		})
		return sortVersions(all), err
	case core.RepoProxy:
		return nil, errNoModuleProxy
	default:
		comps, err := h.components(ctx, repo, m.Namespace, m.componentName())
		if err != nil {
			return nil, err
		}
		vs := make([]string, 0, len(comps))
		for _, c := range comps {
			if !c.Quarantined {
				vs = append(vs, c.Version)
			}
		}
		return sortVersions(vs), nil
	}
}

// openModule finds a module archive in repo and the repository storing it.
func (h *handler) openModule(ctx context.Context, repo *core.Repository, m module, version string, depth int) (*core.Asset, *core.Repository, error) {
	switch repo.Type {
	case core.RepoGroup:
		var (
			found *core.Asset
			owner *core.Repository
		)
		err := h.eachMember(ctx, repo, depth, m.routingName(), func(mem *core.Repository) error {
			if found != nil {
				return nil
			}
			a, o, err := h.openModule(ctx, mem, m, version, depth+1)
			if err == nil {
				found, owner = a, o
			}
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
		if found == nil {
			return nil, nil, fmt.Errorf("module %s %s: %w", m, version, core.ErrNotFound)
		}
		return found, owner, nil
	case core.RepoProxy:
		return nil, nil, errNoModuleProxy
	default:
		a, err := h.deps.Components.GetAsset(ctx, repo.ID, m.archivePath(version))
		if err != nil {
			return nil, nil, err
		}
		return a, repo, nil
	}
}

// moduleUpload answers PUT v1/modules/{namespace}/{name}/{system}/{version}:
// a gzip-compressed tar archive of the module's files, into a hosted
// repository.
func (h *handler) moduleUpload(w http.ResponseWriter, r *http.Request) {
	repo := core.RepositoryFrom(r.Context())
	if repo.Type != core.RepoHosted {
		h.writeError(w, r, fmt.Errorf("uploads go to a hosted repository, %s is a %s: %w", repo.Name, repo.Type, errMethod))
		return
	}
	ctx, ok := h.authorize(w, r, repo, core.ActionWrite)
	if !ok {
		return
	}
	m, err := moduleParams(r)
	if err != nil {
		h.writeError(w, r, fmt.Errorf("%s: %w", core.Message(err), core.ErrInvalid))
		return
	}
	version := chi.URLParam(r, "file")
	if !validVersion(version) {
		h.writeError(w, r, fmt.Errorf("version %q is not a semantic version (MAJOR.MINOR.PATCH): %w", version, core.ErrInvalid))
		return
	}
	bs, err := h.deps.Blobs.ForRepository(ctx, repo)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	body := bufio.NewReader(http.MaxBytesReader(w, r.Body, maxModuleArchive))
	if magic, err := body.Peek(2); err != nil || magic[0] != 0x1f || magic[1] != 0x8b {
		h.writeError(w, r, fmt.Errorf("the module must be a gzip-compressed tar archive (tar -czf): %w", core.ErrInvalid))
		return
	}
	digest, size, err := bs.Put(ctx, body)
	if err != nil {
		h.writeError(w, r, fmt.Errorf("store module: %w", err))
		return
	}
	if want := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Checksum-Sha256"))); want != "" && want != digest.Hex() {
		h.writeError(w, r, fmt.Errorf("module archive sha256 is %s, client declared %s: %w", digest.Hex(), want, core.ErrDigestMismatch))
		return
	}
	files, err := checkModuleArchive(ctx, bs, digest)
	if err != nil {
		h.writeError(w, r, err) // the blob is unreferenced; GC reclaims it
		return
	}
	_, assets, err := h.deps.Components.Publish(ctx, repo, core.PublishRequest{
		Component: &core.Component{Namespace: m.Namespace, Name: m.componentName(), Version: version,
			Attributes: map[string]any{"kind": kindModule, "source": m.String(), "files": files}},
		Assets: []*core.Asset{{
			Path: m.archivePath(version), Kind: core.AssetContent, BlobDigest: digest, Size: size,
			ContentType: "application/gzip", Checksums: map[string]string{"sha256": digest.Hex()},
		}},
	})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"module": m.String(), "version": version, "path": assets[0].Path, "sha256": digest.Hex(), "size": size,
	})
}

// maxListedFiles bounds the file names kept on a module component.
const maxListedFiles = 200

// checkModuleArchive reads a stored module archive: a valid gzip tar whose
// entries stay inside the module directory (no absolute paths, "..",
// devices or links leading out) and that holds at least one .tf or
// .tf.json file. It returns the first file names, for the UI.
func checkModuleArchive(ctx context.Context, bs core.BlobStore, digest core.Digest) ([]string, error) {
	rc, err := bs.Get(ctx, digest)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	gz, err := gzip.NewReader(rc)
	if err != nil {
		return nil, fmt.Errorf("module archive is not gzip-compressed: %w", core.ErrInvalid)
	}
	defer gz.Close()
	tr := tar.NewReader(archive.Limit(gz, maxModuleUnpacked, "module archive"))
	var files []string
	hasTF := false
	for i := 0; ; i++ {
		if i >= maxModuleEntries {
			return nil, fmt.Errorf("module archive has more than %d entries: %w", maxModuleEntries, core.ErrInvalid)
		}
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if errors.Is(err, archive.ErrTooLarge) {
			return nil, err
		}
		if err != nil {
			return nil, fmt.Errorf("module archive is not a valid tar archive: %w", core.ErrInvalid)
		}
		name := strings.TrimPrefix(hdr.Name, "./")
		if strings.HasPrefix(name, "/") || slices.Contains(strings.Split(name, "/"), "..") {
			return nil, fmt.Errorf("module archive entry %q leaves the module directory: %w", hdr.Name, core.ErrInvalid)
		}
		switch hdr.Typeflag {
		case tar.TypeReg, tar.TypeDir, tar.TypeXHeader, tar.TypeXGlobalHeader:
		case tar.TypeSymlink:
			target := path.Clean(path.Dir(name) + "/" + hdr.Linkname)
			if path.IsAbs(hdr.Linkname) || target == ".." || strings.HasPrefix(target, "../") {
				return nil, fmt.Errorf("module archive entry %q links outside the module: %w", hdr.Name, core.ErrInvalid)
			}
		default:
			return nil, fmt.Errorf("module archive entry %q is not a file, directory or link: %w", hdr.Name, core.ErrInvalid)
		}
		if hdr.Typeflag == tar.TypeReg {
			if strings.HasSuffix(name, ".tf") || strings.HasSuffix(name, ".tf.json") {
				hasTF = true
			}
			if len(files) < maxListedFiles {
				files = append(files, path.Clean(name))
			}
		}
	}
	if !hasTF {
		return nil, fmt.Errorf("module archive holds no .tf or .tf.json file: %w", core.ErrInvalid)
	}
	return files, nil
}
