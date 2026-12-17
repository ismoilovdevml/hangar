package mlflow

import (
	"crypto/md5" //nolint:gosec // a checksum clients and tools compare, not security
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/ismoilovdevml/hangar/internal/archive"
	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats/internal/repokit"
)

// fileInfo is MLflow's FileInfo in a list response.
type fileInfo struct {
	Path     string `json:"path"`
	IsDir    bool   `json:"is_dir"`
	FileSize *int64 `json:"file_size,omitempty"`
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

// list answers the directory listing MLflow's list_artifacts asks for: the
// entries directly under ?path=, named relative to it. A path that is a file
// (or nothing) lists nothing, as MLflow's own server answers.
func (h *handler) list(w http.ResponseWriter, r *http.Request) {
	repo, r, ok := h.read(w, r)
	if !ok {
		return
	}
	dir := strings.Trim(r.URL.Query().Get("path"), "/")
	if dir != "" {
		clean, err := repokit.CleanPath(dir)
		if err != nil {
			h.Fail(w, r, err)
			return
		}
		dir = clean
	}
	prefix := ""
	if dir != "" {
		prefix = dir + "/"
	}
	assets, err := h.AllAssets(r.Context(), repo.ID, prefix)
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	entries := map[string]fileInfo{}
	for _, a := range assets {
		rel := strings.TrimPrefix(a.Path, prefix)
		if rel == "" || a.Kind != core.AssetContent {
			continue
		}
		if name, _, isDir := strings.Cut(rel, "/"); isDir {
			entries[name] = fileInfo{Path: name, IsDir: true}
		} else {
			size := a.Size
			entries[name] = fileInfo{Path: name, FileSize: &size}
		}
	}
	files := make([]fileInfo, 0, len(entries))
	for _, e := range entries {
		files = append(files, e)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"files": files})
}

// get downloads a file.
func (h *handler) get(w http.ResponseWriter, r *http.Request) {
	repo, r, ok := h.read(w, r)
	if !ok {
		return
	}
	p, err := repokit.RequestPath(r, "")
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	a, err := h.Deps.Components.GetAsset(r.Context(), repo.ID, p)
	if err == nil {
		err = h.CheckQuarantine(r.Context(), a)
	}
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	h.ServeAsset(w, r, repo, a)
}

// put stores an uploaded file under its artifact path. A path that is a
// directory already, or lies under a file, is refused: the store stays a
// tree, as MLflow's file-system stores are.
func (h *handler) put(w http.ResponseWriter, r *http.Request) {
	repo := core.RepositoryFrom(r.Context())
	r, target, ok := h.AuthorizeWrite(w, r, repo)
	if !ok {
		return
	}
	ctx := r.Context()
	p, err := repokit.RequestPath(r, "")
	if err == nil && (p == "" || strings.HasSuffix(r.URL.Path, "/")) {
		err = fmt.Errorf("upload a file to %s/{path}, not a directory: %w", artifactsRoot, core.ErrInvalid)
	}
	if err == nil {
		err = h.checkTree(r, target, p)
	}
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	if r.ContentLength > 0 {
		// Fail before the upload when the size is declared.
		if err := core.CheckQuota(ctx, h.Deps.Components, target, r.ContentLength); err != nil {
			h.Fail(w, r, err)
			return
		}
	}
	bs, err := h.Deps.Blobs.ForRepository(ctx, target)
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	sum := md5.New() //nolint:gosec // see the import
	d, size, err := bs.Put(ctx, io.TeeReader(archive.Limit(r.Body, maxArtifactBytes, "MLflow artifact"), sum))
	if err != nil {
		h.Fail(w, r, fmt.Errorf("store %s: %w", p, err))
		return
	}
	// The blob is unreferenced if the quota refuses it; GC reclaims it.
	if err := core.CheckQuota(ctx, h.Deps.Components, target, size); err != nil {
		h.Fail(w, r, err)
		return
	}
	// Model files are scanned and environment files read before the file
	// is published: a file the pickle policy refuses is never served.
	found, err := h.inspect(ctx, target, bs, p, d, size)
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	ct := r.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/octet-stream"
	}
	asset := &core.Asset{
		Path: p, Kind: core.AssetContent, BlobDigest: d, Size: size, ContentType: ct,
		Checksums: map[string]string{"md5": hex.EncodeToString(sum.Sum(nil)), "sha256": d.Hex()},
	}
	if found.scan != nil {
		asset.Attributes = map[string]any{attrModelScan: scanAttr(found.scan)}
	}
	req := core.PublishRequest{Assets: []*core.Asset{asset}}
	if o, ok := ownerOf(p); ok {
		attrs := map[string]any{attrKind: o.kind, attrExperiment: o.experiment}
		if len(found.requirements) > 0 || unsafe(found.scan) {
			// Attributes merge by key: union the lists with what the run's
			// other files contributed.
			var have map[string]any
			if c, err := h.Deps.Components.GetComponent(ctx, target.ID, o.experiment, o.id, ""); err == nil {
				have = c.Attributes
			}
			if len(found.requirements) > 0 {
				attrs[attrRequirements] = merged(have[attrRequirements], found.requirements)
			}
			if unsafe(found.scan) {
				attrs[attrUnsafeFiles] = merged(have[attrUnsafeFiles], []string{p})
			}
		}
		req.Component = &core.Component{Namespace: o.experiment, Name: o.id, Attributes: attrs}
	}
	if _, _, err := h.Deps.Components.Publish(ctx, target, req); err != nil {
		h.Fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// checkTree refuses a file where a directory is, or under a file.
func (h *handler) checkTree(r *http.Request, repo *core.Repository, p string) error {
	ctx := r.Context()
	page, err := h.Deps.Components.ListAssets(ctx, core.AssetQuery{RepositoryID: repo.ID, PathPrefix: p + "/", Limit: 1})
	if err != nil {
		return err
	}
	if len(page.Items) > 0 {
		return fmt.Errorf("%s is a directory: %w", p, core.ErrAlreadyExists)
	}
	for dir := p; strings.Contains(dir, "/"); {
		dir = dir[:strings.LastIndexByte(dir, '/')]
		if _, err := h.Deps.Components.GetAsset(ctx, repo.ID, dir); err == nil {
			return fmt.Errorf("%s is a file, not a directory: %w", dir, core.ErrAlreadyExists)
		} else if !errors.Is(err, core.ErrNotFound) {
			return err
		}
	}
	return nil
}

// remove deletes a file, or every file under a directory (MLflow's
// delete_artifacts, mlflow gc). Components left without files go too. The
// repository root is never deleted at once.
func (h *handler) remove(w http.ResponseWriter, r *http.Request) {
	repo := core.RepositoryFrom(r.Context())
	if repo == nil {
		h.Fail(w, r, fmt.Errorf("no repository: %w", core.ErrNotFound))
		return
	}
	r, ok := h.Authorize(w, r, repo, core.ActionDelete)
	if !ok {
		return
	}
	ctx := r.Context()
	p, err := repokit.RequestPath(r, "")
	if err == nil && p == "" {
		err = fmt.Errorf("name the file or directory to delete; the artifact root is not deleted at once: %w", core.ErrInvalid)
	}
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	var targets []*core.Asset
	if a, err := h.Deps.Components.GetAsset(ctx, repo.ID, p); err == nil {
		targets = append(targets, a)
	} else if !errors.Is(err, core.ErrNotFound) {
		h.Fail(w, r, err)
		return
	}
	under, err := h.AllAssets(ctx, repo.ID, p+"/")
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	targets = append(targets, under...)
	if len(targets) == 0 {
		h.Fail(w, r, fmt.Errorf("%s: %w", p, core.ErrNotFound))
		return
	}
	touched := map[string]bool{}
	for _, a := range targets {
		if err := h.Deps.Components.DeleteAsset(ctx, repo, a.Path); err != nil && !errors.Is(err, core.ErrNotFound) {
			h.Fail(w, r, err)
			return
		}
		if a.ComponentID != "" {
			touched[a.ComponentID] = true
		}
	}
	for id := range touched {
		page, err := h.Deps.Components.ListAssets(ctx, core.AssetQuery{RepositoryID: repo.ID, ComponentID: id, Limit: 1})
		if err == nil && len(page.Items) == 0 {
			err = h.Deps.Components.DeleteComponent(ctx, repo, id)
		}
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			h.Fail(w, r, err)
			return
		}
	}
	w.WriteHeader(http.StatusOK)
}
