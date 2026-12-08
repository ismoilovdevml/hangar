package ansible

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats/internal/repokit"
)

const (
	maxFormFields = 16
	maxFieldBytes = 4 << 10
)

// writeTargetOf is the repository a write to repo is stored in: repo when
// hosted, a group's write member, or nil (read-only).
func (h *handler) writeTargetOf(ctx context.Context, repo *core.Repository) (*core.Repository, error) {
	return repokit.WriteTarget(ctx, h.deps.Repos, Name, repo)
}

// authorizeWrite resolves and authorizes the write target of the request.
// A write through a group needs write access to the group and to its write
// member. On failure it has answered.
func (h *handler) authorizeWrite(w http.ResponseWriter, r *http.Request) (context.Context, *core.Repository, bool) {
	repo := core.RepositoryFrom(r.Context())
	target, err := h.writeTargetOf(r.Context(), repo)
	if err != nil {
		h.writeError(w, r, err)
		return nil, nil, false
	}
	if target == nil {
		w.Header().Set("Allow", "GET, HEAD")
		h.writeError(w, r, fmt.Errorf("%s repository %s does not accept publishes: %w", repo.Type, repo.Name, errMethod))
		return nil, nil, false
	}
	ctx, ok := h.authorize(w, r, target, core.ActionWrite)
	if !ok {
		return nil, nil, false
	}
	if target != repo {
		if err := h.deps.AuthZ.Authorize(ctx, core.PrincipalFrom(ctx), core.ActionWrite, core.RepoResource(repo.Name)); err != nil {
			h.writeError(w, r, err)
			return nil, nil, false
		}
	}
	return ctx, target, true
}

// lock serialises publishes of one collection of a hosted repository:
// across the cluster through Deps.Locks, or within this process.
func (h *handler) lock(ctx context.Context, repo *core.Repository, ns, name string) (func(), error) {
	key := "ansible/" + repo.ID + "/" + FQCN(ns, name)
	if h.deps.Locks != nil {
		return h.deps.Locks.Lock(ctx, key)
	}
	sum := fnv.New32a()
	_, _ = sum.Write([]byte(key))
	m := &h.locks[sum.Sum32()%uint32(len(h.locks))]
	m.Lock()
	return m.Unlock, nil
}

// upload is a received collection artifact, already in the blob store.
type upload struct {
	filename string
	sha256   string // as the client declared it, may be empty
	digest   core.Digest
	size     int64
}

// receiveUpload streams the "file" part of a multipart/form-data publish
// to bs and reads the "sha256" field; other fields are ignored.
func receiveUpload(ctx context.Context, r *http.Request, bs core.BlobStore) (*upload, error) {
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "multipart/form-data" {
		return nil, fmt.Errorf("publish body must be multipart/form-data with a file part: %w", core.ErrInvalid)
	}
	mr, err := r.MultipartReader()
	if err != nil {
		return nil, fmt.Errorf("multipart body: %w: %w", err, core.ErrInvalid)
	}
	up := &upload{}
	stored := false
	for n := 0; ; n++ {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			var mbe *http.MaxBytesError
			if errors.As(err, &mbe) {
				return nil, err
			}
			return nil, fmt.Errorf("read multipart body: %w: %w", err, core.ErrInvalid)
		}
		if n >= maxFormFields {
			return nil, fmt.Errorf("too many form parts: %w", core.ErrInvalid)
		}
		switch {
		case part.FormName() == "file":
			if stored {
				return nil, fmt.Errorf("publish one collection artifact per request: %w", core.ErrInvalid)
			}
			up.filename = path.Base(strings.ReplaceAll(part.FileName(), "\\", "/"))
			if up.digest, up.size, err = bs.Put(ctx, part); err != nil {
				return nil, fmt.Errorf("store collection artifact: %w", err)
			}
			stored = true
		default:
			b, err := io.ReadAll(io.LimitReader(part, maxFieldBytes+1))
			if err != nil || len(b) > maxFieldBytes {
				return nil, fmt.Errorf("form field %q is too large or unreadable: %w", part.FormName(), core.ErrInvalid)
			}
			if part.FormName() == "sha256" {
				up.sha256 = strings.TrimSpace(string(b))
			}
		}
	}
	if !stored {
		return nil, fmt.Errorf("the publish has no file part: %w", core.ErrInvalid)
	}
	return up, nil
}

// publish answers POST v3/artifacts/collections/ (ansible-galaxy collection
// publish). The import is synchronous: the answer's task is already
// completed, or the publish failed with the reason.
func (h *handler) publish(w http.ResponseWriter, r *http.Request, mount string) {
	repo := core.RepositoryFrom(r.Context())
	ctx, target, ok := h.authorizeWrite(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxCollectionBytes+1<<20)
	bs, err := h.deps.Blobs.ForRepository(ctx, target)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	up, err := receiveUpload(ctx, r, bs)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	m, err := h.checkUpload(ctx, bs, up)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	unlock, err := h.lock(ctx, target, m.Namespace, m.Name)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	defer unlock()
	existing, err := h.collectionComponents(ctx, target.ID, m.Namespace, m.Name)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	for _, c := range existing {
		if withoutBuild(c.Version) == withoutBuild(m.Version) {
			h.writeError(w, r, fmt.Errorf("collection %s version %s is already published; versions are immutable, publish a new version: %w",
				FQCN(m.Namespace, m.Name), c.Version, core.ErrAlreadyExists))
			return
		}
	}
	file := ArtifactFile(m.Namespace, m.Name, m.Version)
	comp := &core.Component{Namespace: m.Namespace, Name: m.Name, Version: m.Version, Attributes: m.attributes()}
	asset := &core.Asset{
		Path: CollectionPath(m.Namespace, m.Name, m.Version), Kind: core.AssetContent, BlobDigest: up.digest, Size: up.size,
		ContentType: artifactContentType, Attributes: map[string]any{"filename": file},
	}
	stored, _, err := h.deps.Components.Publish(ctx, target, core.PublishRequest{Component: comp, Assets: []*core.Asset{asset}})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	h.log.InfoContext(ctx, "ansible publish", "repo", target.Name, "collection", FQCN(m.Namespace, m.Name), "version", m.Version, "size", up.size)
	writeJSON(w, http.StatusAccepted, map[string]string{"task": h.v3Path(repo, mount) + "imports/collections/" + stored.ID + "/"})
}

// checkUpload verifies an upload against what ansible-galaxy declared (the
// sha256 field, the file name) and reads its MANIFEST.json, which must name
// the same collection version as the file name.
func (h *handler) checkUpload(ctx context.Context, bs core.BlobStore, up *upload) (*Manifest, error) {
	if up.sha256 != "" && !strings.EqualFold(up.sha256, up.digest.Hex()) {
		return nil, fmt.Errorf("the uploaded file's sha256 is %s, the publish declared %s: %w", up.digest.Hex(), up.sha256, core.ErrDigestMismatch)
	}
	ns, name, version, ok := parseArtifactFile(up.filename)
	if !ok {
		return nil, fmt.Errorf("file name %q is not {namespace}-{name}-{version}.tar.gz with a valid namespace, name and semantic version: %w",
			up.filename, core.ErrInvalid)
	}
	if up.size > maxCollectionBytes {
		return nil, fmt.Errorf("collection artifact of %d bytes exceeds the %d byte limit: %w", up.size, maxCollectionBytes, core.ErrInvalid)
	}
	rc, err := bs.Get(ctx, up.digest)
	if err != nil {
		return nil, fmt.Errorf("open stored collection artifact: %w", err)
	}
	defer rc.Close()
	m, err := ReadCollection(rc)
	if err != nil {
		return nil, err
	}
	if m.Namespace != ns || m.Name != name || m.Version != version {
		return nil, fmt.Errorf("file name %q does not match MANIFEST.json, which describes %s version %s: %w",
			up.filename, FQCN(m.Namespace, m.Name), m.Version, core.ErrInvalid)
	}
	return m, nil
}

// attributes are the component attributes of a published version.
func (m *Manifest) attributes() map[string]any {
	list := func(s []string) []string {
		if s == nil {
			return []string{}
		}
		return s
	}
	a := map[string]any{
		"description":   m.Description,
		"authors":       list(m.Authors),
		"license":       list(m.License),
		"license_file":  m.LicenseFile,
		"tags":          list(m.Tags),
		"dependencies":  m.Dependencies,
		"repository":    m.Repository,
		"documentation": m.Documentation,
		"homepage":      m.Homepage,
		"issues":        m.Issues,
		"readme":        m.Readme,
	}
	if m.RequiresAnsible != nil {
		a["requires_ansible"] = *m.RequiresAnsible
	}
	return a
}

// collectionComponents lists every version of ns.name in a repository.
func (h *handler) collectionComponents(ctx context.Context, repoID, ns, name string) ([]*core.Component, error) {
	var out []*core.Component
	cursor := ""
	for {
		page, err := h.deps.Components.ListComponents(ctx, core.ComponentQuery{RepositoryID: repoID, Namespace: &ns, Name: name, Limit: core.MaxPageSize, Cursor: cursor})
		if err != nil {
			return nil, err
		}
		for _, c := range page.Items {
			if c.Namespace == ns && c.Name == name {
				out = append(out, c)
			}
		}
		if page.NextCursor == "" {
			return out, nil
		}
		cursor = page.NextCursor
	}
}

// hostedVersions lists the versions of a hosted collection, quarantined
// ones left out.
func (h *handler) hostedVersions(ctx context.Context, repo *core.Repository, ns, name string) ([]versionItem, error) {
	comps, err := h.collectionComponents(ctx, repo.ID, ns, name)
	if err != nil {
		return nil, err
	}
	out := make([]versionItem, 0, len(comps))
	for _, c := range comps {
		if c.Quarantined {
			continue
		}
		at := c.CreatedAt.UTC().Format(time.RFC3339Nano)
		out = append(out, versionItem{Version: c.Version, CreatedAt: at, UpdatedAt: at, RequiresAnsible: requiresAnsible(c.Attributes)})
	}
	return out, nil
}

// requiresAnsible renders a component's requires_ansible: the published
// string, or null when the collection states none.
func requiresAnsible(attrs map[string]any) json.RawMessage {
	s, ok := attrs["requires_ansible"].(string)
	if !ok {
		return json.RawMessage("null")
	}
	b, _ := marshal(s)
	return b
}

// marshal encodes v as JSON without HTML escaping, so a range such as
// ">=2.15.0" is stored and served as written.
func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// hostedVersionDoc builds the version document of a hosted version from its
// component and tarball.
func (h *handler) hostedVersionDoc(ctx context.Context, repo *core.Repository, ns, name, version string) (map[string]any, error) {
	c, err := h.deps.Components.GetComponent(ctx, repo.ID, ns, name, version)
	if err != nil {
		return nil, fmt.Errorf("collection %s version %s: %w", FQCN(ns, name), version, err)
	}
	if c.Quarantined {
		return nil, fmt.Errorf("collection %s version %s is quarantined: %w", FQCN(ns, name), version, core.ErrQuarantined)
	}
	a, err := h.deps.Components.GetAsset(ctx, repo.ID, CollectionPath(ns, name, version))
	if err != nil {
		return nil, fmt.Errorf("collection %s version %s artifact: %w", FQCN(ns, name), version, err)
	}
	// Attributes read back from the database are JSON values; those a
	// service keeps in memory may still be Go types. One shape for both:
	var attrs map[string]any
	if b, err := json.Marshal(c.Attributes); err == nil {
		_ = json.Unmarshal(b, &attrs)
	}
	str := func(k string) string { s, _ := attrs[k].(string); return s }
	orNull := func(k string) any {
		if s := str(k); s != "" {
			return s
		}
		return nil
	}
	list := func(k string) []any {
		if v, ok := attrs[k].([]any); ok {
			return v
		}
		return []any{}
	}
	deps, ok := attrs["dependencies"].(map[string]any)
	if !ok {
		deps = map[string]any{}
	}
	at := c.CreatedAt.UTC().Format(time.RFC3339Nano)
	var ra any
	if s, ok := attrs["requires_ansible"].(string); ok {
		ra = s
	}
	return map[string]any{
		"created_at":       at,
		"updated_at":       at,
		"requires_ansible": ra,
		"marks":            []any{},
		"artifact": map[string]any{
			"filename": ArtifactFile(ns, name, version), "sha256": a.BlobDigest.Hex(), "size": a.Size,
		},
		"signatures": []any{},
		"metadata": map[string]any{
			"dependencies":  deps,
			"authors":       list("authors"),
			"description":   str("description"),
			"license":       list("license"),
			"tags":          list("tags"),
			"homepage":      orNull("homepage"),
			"repository":    orNull("repository"),
			"documentation": orNull("documentation"),
			"issues":        orNull("issues"),
		},
	}, nil
}
