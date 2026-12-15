// Package huggingface implements a Hugging Face Hub proxy: models and
// datasets fetched once from huggingface.co (or another Hub) and served
// from the cache to huggingface_hub, transformers, datasets and the
// huggingface-cli, with HF_ENDPOINT pointing at the repository.
//
// Routes, relative to /repository/{repo}/:
//
//	GET  api/models/{repo_id}[/revision/{rev}]          model info (siblings, commit sha)
//	GET  api/models/{repo_id}/tree/{rev}[/{path}]       files and directories
//	GET  api/models/{repo_id}/refs                      branches (main), as llama.cpp's -hf reads them
//	GET  api/datasets/{repo_id}[/revision/{rev}]        dataset info
//	HEAD {repo_id}/resolve/{rev}/{file}                 file metadata (X-Repo-Commit, ETag, size)
//	GET  {repo_id}/resolve/{rev}/{file}                 file content
//	HEAD/GET datasets/{repo_id}/resolve/{rev}/{file}    dataset files
//
// {repo_id} is "org/name" (or a legacy "name"). A revision (branch, tag or
// commit) is resolved to its commit with the Hub's revision API, cached for
// the repository's metadata TTL (a commit sha forever); files are stored
// once per commit, so they never change. LFS files are checked against the
// sha256 the Hub lists, every file against its size.
//
// Storage: a commit of a model or dataset is one component (namespace the
// org, name the repo name, version the commit) with one asset per file at
// <kind>/<repo_id>/<commit>/<file>. Revision documents are metadata under
// _meta/.
package huggingface

import (
	"bytes"
	"context"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/sync/singleflight"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats/internal/quarantine"
	"github.com/ismoilovdevml/hangar/internal/formats/internal/redirect"
	"github.com/ismoilovdevml/hangar/internal/modelscan"
	"github.com/ismoilovdevml/hangar/internal/proxy"
	"github.com/ismoilovdevml/hangar/internal/routing"
)

// Name is the format identifier stored in repositories.format.
const Name = "huggingface"

// DefaultRemoteURL is the Hub a proxy uses.
const DefaultRemoteURL = "https://huggingface.co"

// DefaultMetadataTTL applies when ProxyConfig.MetadataTTL is zero: how long
// a branch or tag is trusted to point at the same commit.
const DefaultMetadataTTL = 10 * time.Minute

// DefaultDownloadHosts are the hosts the Hub redirects file downloads to
// (its LFS and Xet CDNs).
var DefaultDownloadHosts = []string{".huggingface.co", ".hf.co"}

const (
	maxInfoBytes = 32 << 20
	// maxFileBytes bounds one file (the largest safetensors shards are a few
	// tens of GiB).
	maxFileBytes = 200 << 30
)

var (
	commitRE = regexp.MustCompile(`^[0-9a-f]{40}$`)
	partRE   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,95}$`)
)

// Options configures the format.
type Options struct {
	// Key signs the LFS upload URLs of hosted repositories. Every node of a
	// cluster must use the same key; the server derives it from
	// security.secret_key. Empty takes a random key, which only one node
	// can verify.
	Key []byte
	// Reload rebuilds the principal an upload URL was issued to from
	// current account data, so a disabled account or a revoked token ends
	// access before the URL expires. Nil trusts the URL until it expires.
	Reload func(ctx context.Context, p *core.Principal) (*core.Principal, error)
	// URLTTL is how long an upload URL is valid. Zero means one hour.
	URLTTL time.Duration
	// Now is the clock (tests).
	Now func() time.Time
}

// Format implements core.Format.
type Format struct {
	opts Options
}

var (
	_ core.Format     = (*Format)(nil)
	_ core.Challenger = (*Format)(nil)
)

// New returns the format with default options.
func New() *Format { return NewWithOptions(Options{}) }

// NewWithOptions returns the format configured by o.
func NewWithOptions(o Options) *Format {
	if len(o.Key) == 0 {
		o.Key = make([]byte, 32)
		_, _ = rand.Read(o.Key)
	}
	if o.URLTTL <= 0 {
		o.URLTTL = time.Hour
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Format{opts: o}
}

// DeriveKey derives the upload URL signing key from a server secret
// (security.secret_key, or docker.token_key without one).
func DeriveKey(secret []byte) ([]byte, error) {
	return hkdf.Key(sha256.New, secret, nil, "hangar huggingface lfs upload urls v1", 32)
}

// Name implements core.Format.
func (f *Format) Name() string { return Name }

type handler struct {
	deps   core.Deps
	log    *slog.Logger
	now    func() time.Time
	opts   Options
	flight singleflight.Group
	// pickles are the pickle scans of files served (pickle.go).
	pickles verdicts
	// xetCollected is when each repository's unused xorbs were last
	// looked for (repository id -> time.Time).
	xetCollected sync.Map
}

func (f *Format) handler(deps core.Deps) *handler {
	log := deps.Logger
	if log == nil {
		log = slog.Default()
	}
	return &handler{deps: deps, log: log, now: f.opts.Now, opts: f.opts}
}

// Mount implements core.Format.
func (f *Format) Mount(r chi.Router, deps core.Deps) {
	h := f.handler(deps)
	r.Get("/api/whoami-v2", h.whoami)
	r.Post("/api/repos/create", h.createRepo)
	r.Post("/api/validate-yaml", h.validateYAML)
	r.Get("/api/{kind}/*", h.apiInfo)
	r.Post("/api/{kind}/*", h.apiPost)
	r.Put("/_lfs/{oid}", h.lfsPut)
	r.Post("/_xet/v1/xorbs/{prefix}/{hash}", h.xetXorb)
	r.Head("/_xet/v1/xorbs/{prefix}/{hash}", h.xetHeadXorb)
	r.Post("/_xet/v1/shards", h.xetShard)
	r.Post("/_xet/v1/telemetry", h.xetTelemetry)
	r.Get("/_xet/*", h.xetNotFound)
	r.Post("/_xet/*", h.xetNotFound)
	r.Post("/*", h.lfsBatch)
	r.Get("/*", h.resolve)
	r.Head("/*", h.resolve)
}

// Challenge implements core.Challenger.
func (f *Format) Challenge(w http.ResponseWriter, r *http.Request, deps core.Deps, err error) {
	f.handler(deps).writeError(w, r, err)
}

// Validate implements core.Format.
func (f *Format) Validate(repo *core.Repository) error {
	if repo.Format != Name {
		return fmt.Errorf("repository %q has format %q, not %s: %w", repo.Name, repo.Format, Name, core.ErrInvalid)
	}
	if repo.Type == core.RepoGroup {
		return fmt.Errorf("repository %q: huggingface repositories are hosted or proxies of a Hub: %w", repo.Name, core.ErrInvalid)
	}
	for k, v := range repo.Config.Format {
		s, _ := v.(string)
		switch k {
		case settingPickle:
			if !modelscan.Policy(s).Valid() {
				return fmt.Errorf("repository %q: %s must be allow, scan or deny: %w", repo.Name, settingPickle, core.ErrInvalid)
			}
		case settingRemoteCode, settingGated:
			if s != "" && s != "allow" && s != "deny" {
				return fmt.Errorf("repository %q: %s must be allow or deny: %w", repo.Name, k, core.ErrInvalid)
			}
		default:
			return fmt.Errorf("repository %q: unknown huggingface setting %q (%s, %s, %s): %w", repo.Name, k, settingPickle, settingRemoteCode, settingGated, core.ErrInvalid)
		}
	}
	return nil
}

// Coordinates implements core.Format: <kind>/<org>/<name>/<commit>/<file>.
func (f *Format) Coordinates(a *core.Asset) core.Coordinates {
	c := core.Coordinates{Format: Name, Name: a.Path}
	parts := strings.SplitN(core.CleanPath(a.Path), "/", 5)
	if len(parts) == 5 && (parts[0] == "models" || parts[0] == "datasets") && commitRE.MatchString(parts[3]) {
		c.Namespace, c.Name, c.Version = parts[1], parts[2], parts[3]
		c.Extra = map[string]string{"kind": parts[0], "file": parts[4]}
	}
	return c
}

// ---- requests ----

// target is one model or dataset at a revision.
type target struct {
	kind     string // models or datasets
	org      string // "" for legacy single-segment ids
	name     string
	revision string
}

func (t target) id() string {
	if t.org == "" {
		return t.name
	}
	return t.org + "/" + t.name
}

func (t target) urlID() string {
	if t.org == "" {
		return url.PathEscape(t.name)
	}
	return url.PathEscape(t.org) + "/" + url.PathEscape(t.name)
}

func parseID(segs []string) (org, name string, ok bool) {
	switch len(segs) {
	case 1:
		return "", segs[0], partRE.MatchString(segs[0])
	case 2:
		return segs[0], segs[1], partRE.MatchString(segs[0]) && partRE.MatchString(segs[1])
	}
	return "", "", false
}

func validRevision(rev string) bool {
	return rev != "" && len(rev) <= 255 && !strings.Contains(rev, "..") && !strings.HasPrefix(rev, "/")
}

// apiInfo serves api/{models|datasets}/{repo_id}[/revision/{rev}].
func (h *handler) apiInfo(w http.ResponseWriter, r *http.Request) {
	repo, ctx, ok := h.begin(w, r)
	if !ok {
		return
	}
	kind := chi.URLParam(r, "kind")
	rest := chi.URLParam(r, "*")
	if strings.Contains(rest, "/xet-write-token/") {
		// huggingface_hub with hf_xet installed uploads through Xet only (xet.go).
		h.xetToken(w, r)
		return
	}
	if strings.Contains(rest, "/xet-read-token/") {
		// resolve/ never names a Xet hash, so downloads stay plain HTTP.
		h.writeError(w, r, fmt.Errorf("files are downloaded over HTTP here, not Xet: %w", core.ErrNotImplemented))
		return
	}
	t := target{kind: kind, revision: "main"}
	idPart, treePath, tree, refs := rest, "", false, false
	if before, ok := strings.CutSuffix(rest, "/refs"); ok && strings.Count(before, "/") == 1 {
		// org/name/refs; "org/refs" stays the info of a model named refs.
		idPart, refs = before, true
	} else if i := strings.Index(rest, "/revision/"); i >= 0 {
		idPart, t.revision = rest[:i], rest[i+len("/revision/"):]
		if u, err := url.PathUnescape(t.revision); err == nil {
			t.revision = u
		}
	} else if i := strings.Index(rest, "/tree/"); i >= 0 {
		// tree/{rev}[/{path}]: the revision is one segment (branches with
		// slashes come URL-encoded).
		idPart, tree = rest[:i], true
		rev, sub, _ := strings.Cut(rest[i+len("/tree/"):], "/")
		t.revision, treePath = rev, strings.Trim(sub, "/")
		if u, err := url.PathUnescape(t.revision); err == nil {
			t.revision = u
		}
	}
	org, name, okID := parseID(strings.Split(strings.Trim(idPart, "/"), "/"))
	if (kind != "models" && kind != "datasets") || !okID || !validRevision(t.revision) {
		h.writeError(w, r, fmt.Errorf("unknown Hub API path %q: %w", r.URL.Path, core.ErrNotFound))
		return
	}
	t.org, t.name = org, name
	info, err := h.revision(ctx, repo, t)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if refs {
		_ = json.NewEncoder(w).Encode(refsOf(info))
		return
	}
	if tree {
		_ = json.NewEncoder(w).Encode(info.tree(treePath, r.URL.Query().Get("recursive") == "true"))
		return
	}
	_, _ = w.Write(info.raw)
}

// hubRefs is the Hub's refs document. Hangar serves the default branch:
// the revision clients resolve when none is given.
type hubRefs struct {
	Branches []hubRef `json:"branches"`
	Converts []hubRef `json:"converts"`
	Tags     []hubRef `json:"tags"`
}

type hubRef struct {
	Name         string `json:"name"`
	Ref          string `json:"ref"`
	TargetCommit string `json:"targetCommit"`
}

func refsOf(info *revisionInfo) hubRefs {
	return hubRefs{
		Branches: []hubRef{{Name: "main", Ref: "refs/heads/main", TargetCommit: info.Sha}},
		Converts: []hubRef{},
		Tags:     []hubRef{},
	}
}

// treeEntry is one entry of the Hub's tree API. Xet hashes are left out, so
// clients download over plain HTTP from Hangar.
type treeEntry struct {
	Type string `json:"type"`
	OID  string `json:"oid"`
	Size int64  `json:"size"`
	Path string `json:"path"`
	LFS  *struct {
		OID         string `json:"oid"`
		Size        int64  `json:"size"`
		PointerSize int    `json:"pointerSize"`
	} `json:"lfs,omitempty"`
}

// tree lists the files and directories under dir (all levels when
// recursive), as the Hub's tree API does.
func (i *revisionInfo) tree(dir string, recursive bool) []treeEntry {
	out := []treeEntry{}
	dirs := map[string]bool{}
	prefix := ""
	if dir != "" {
		prefix = dir + "/"
	}
	for _, s := range i.Siblings {
		if !strings.HasPrefix(s.RFilename, prefix) {
			continue
		}
		rel := strings.TrimPrefix(s.RFilename, prefix)
		parts := strings.Split(rel, "/")
		for k := 1; k < len(parts); k++ {
			if !recursive && k > 1 {
				break
			}
			d := prefix + strings.Join(parts[:k], "/")
			if !dirs[d] {
				dirs[d] = true
				out = append(out, treeEntry{Type: "directory", Path: d})
			}
		}
		if !recursive && len(parts) > 1 {
			continue
		}
		e := treeEntry{Type: "file", OID: s.BlobID, Size: s.Size, Path: s.RFilename}
		if s.LFS != nil {
			e.LFS = &struct {
				OID         string `json:"oid"`
				Size        int64  `json:"size"`
				PointerSize int    `json:"pointerSize"`
			}{OID: s.LFS.SHA256, Size: s.LFS.Size}
		}
		out = append(out, e)
	}
	return out
}

// resolve serves {repo_id}/resolve/{rev}/{file} and datasets/{repo_id}/resolve/{rev}/{file}.
func (h *handler) resolve(w http.ResponseWriter, r *http.Request) {
	repo, ctx, ok := h.begin(w, r)
	if !ok {
		return
	}
	segs := strings.Split(strings.TrimPrefix(chi.URLParam(r, "*"), "/"), "/")
	kind := "models"
	if len(segs) > 0 && segs[0] == "datasets" {
		kind, segs = "datasets", segs[1:]
	}
	i := 0
	for i < len(segs) && segs[i] != "resolve" {
		i++
	}
	org, name, okID := parseID(segs[:min(i, len(segs))])
	if !okID || i+2 >= len(segs) {
		h.writeError(w, r, fmt.Errorf("path %q is no Hub file: %w", r.URL.Path, core.ErrNotFound))
		return
	}
	rev, _ := url.PathUnescape(segs[i+1])
	file := path.Clean(strings.Join(segs[i+2:], "/"))
	if !validRevision(rev) || file == "." || strings.HasPrefix(file, "../") || strings.HasPrefix(file, "/") {
		h.writeError(w, r, fmt.Errorf("path %q is no Hub file: %w", r.URL.Path, core.ErrNotFound))
		return
	}
	if denyRemoteCode(repo) && remoteCode(file) {
		// Refused before anything is fetched or stored, HEAD included.
		h.writeError(w, r, remoteCodeRefusal(file))
		return
	}
	t := target{kind: kind, org: org, name: name, revision: rev}
	info, err := h.revision(ctx, repo, t)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	sib, ok := info.file(file)
	if !ok {
		h.writeError(w, r, fmt.Errorf("%s has no file %s at %s: %w", t.id(), file, rev, core.ErrNotFound))
		return
	}
	etag := sib.BlobID
	if sib.LFS != nil {
		etag = sib.LFS.SHA256
	}
	hd := w.Header()
	hd.Set("X-Repo-Commit", info.Sha)
	hd.Set("ETag", `"`+etag+`"`)
	if sib.LFS != nil {
		hd.Set("X-Linked-Etag", `"`+etag+`"`)
		hd.Set("X-Linked-Size", strconv.FormatInt(sib.Size, 10))
	}
	if r.Method == http.MethodHead {
		hd.Set("Content-Length", strconv.FormatInt(sib.Size, 10))
		hd.Set("Content-Type", "application/octet-stream")
		hd.Set("Accept-Ranges", "bytes")
		w.WriteHeader(http.StatusOK)
		return
	}
	asset, err := h.file(ctx, repo, t, info, file, sib)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	if c, err := quarantine.Blocked(ctx, h.deps.Components, asset); err != nil || c != nil {
		if err == nil {
			err = fmt.Errorf("%s at %s: %w", t.id(), info.Sha, core.ErrQuarantined)
		}
		h.writeError(w, r, err)
		return
	}
	bs, err := h.deps.Blobs.ForRepository(ctx, repo)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	if redirect.Blob(w, r, h.log, bs, asset.BlobDigest, asset.Size, path.Base(file)) {
		h.deps.Components.RecordDownload(ctx, asset)
		return
	}
	rc, err := bs.Get(ctx, asset.BlobDigest)
	if err != nil {
		h.writeError(w, r, fmt.Errorf("blob of %s: %w", asset.Path, err))
		return
	}
	defer rc.Close()
	hd.Set("Content-Type", "application/octet-stream")
	hd.Set("Cache-Control", "private, max-age=31536000, immutable")
	hd.Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, path.Base(file), asset.CreatedAt, rc)
	h.deps.Components.RecordDownload(ctx, asset)
}

// begin authorizes a read of the request's repository.
func (h *handler) begin(w http.ResponseWriter, r *http.Request) (*core.Repository, context.Context, bool) {
	ctx := r.Context()
	repo := core.RepositoryFrom(ctx)
	if repo == nil {
		h.writeError(w, r, fmt.Errorf("no repository: %w", core.ErrNotFound))
		return nil, ctx, false
	}
	creds := core.CredentialsFromRequest(r)
	p, err := h.deps.Auth.Authenticate(ctx, creds)
	if err != nil {
		h.writeError(w, r, err)
		return nil, ctx, false
	}
	ctx = core.WithPrincipal(ctx, p)
	if err := h.deps.AuthZ.Authorize(ctx, p, core.ActionRead, core.RepoResource(repo.Name)); err != nil {
		h.writeError(w, r, err)
		return nil, ctx, false
	}
	if repo.Type == core.RepoGroup {
		h.writeError(w, r, fmt.Errorf("repository %q is not a huggingface repository: %w", repo.Name, core.ErrNotFound))
		return nil, ctx, false
	}
	return repo, ctx, true
}

// ---- revisions ----

type sibling struct {
	RFilename string   `json:"rfilename"`
	BlobID    string   `json:"blobId"`
	Size      int64    `json:"size"`
	LFS       *lfsInfo `json:"lfs"`
}

// lfsInfo is a file's LFS entry in a revision document.
type lfsInfo struct {
	SHA256      string `json:"sha256"`
	Size        int64  `json:"size"`
	PointerSize int    `json:"pointerSize"`
}

type revisionInfo struct {
	Sha         string    `json:"sha"`
	Siblings    []sibling `json:"siblings"`
	PipelineTag string    `json:"pipeline_tag"`
	LibraryName string    `json:"library_name"`
	Gated       any       `json:"gated"` // false, "auto" or "manual"
	Tags        []string  `json:"tags"`
	CardData    struct {
		License any `json:"license"` // an identifier or a list of them
	} `json:"cardData"`
	raw []byte
}

// maxTags bounds the Hub tags kept on a version.
const maxTags = 40

// attributes describes the model or dataset for its version: what the Hub
// says it is for, the library that loads it, whether it is gated, its
// tags, and its license (which license policies read).
// gated reports a model whose files the Hub serves only after its terms
// are accepted.
func (i *revisionInfo) gated() bool {
	switch g := i.Gated.(type) {
	case string:
		return g != "" && g != "false"
	case bool:
		return g
	}
	return false
}

// weightsBytes is the size of a model's weights: its safetensors files,
// else its PyTorch checkpoints; 0 when it has neither (a GGUF repository
// holds one file per quantization, any one of which is the model).
func (i *revisionInfo) weightsBytes() int64 {
	var st, pt int64
	for _, s := range i.Siblings {
		switch strings.ToLower(path.Ext(s.RFilename)) {
		case ".safetensors":
			st += s.Size
		case ".bin", ".pt", ".pth":
			if !strings.Contains(path.Base(s.RFilename), "training_args") {
				pt += s.Size
			}
		}
	}
	if st > 0 {
		return st
	}
	return pt
}

func (i *revisionInfo) attributes(kind string) map[string]any {
	out := map[string]any{"kind": strings.TrimSuffix(kind, "s")}
	if kind == "models" {
		if n := i.weightsBytes(); n > 0 {
			out["weights_bytes"] = n
		}
	}
	if i.PipelineTag != "" {
		out["pipeline_tag"] = i.PipelineTag
	}
	if i.LibraryName != "" {
		out["library_name"] = i.LibraryName
	}
	switch g := i.Gated.(type) {
	case string:
		if g != "" {
			out["gated"] = g
		}
	case bool:
		if g {
			out["gated"] = "true"
		}
	}
	licenses := i.licenses()
	var tags []string
	for _, t := range i.Tags {
		if len(tags) < maxTags {
			tags = append(tags, t)
		}
	}
	if len(tags) > 0 {
		out["tags"] = tags
	}
	switch len(licenses) {
	case 0:
	case 1:
		out["license"] = licenses[0]
	default:
		out["license"] = licenses
	}
	return out
}

// licenses are the licenses a model's card declares (one or a list), else
// all of its license: tags (the Hub derives them from the card), each once.
// The Hub's "other" (a custom license named elsewhere on the card) names no
// license: a policy treats it as unknown.
func (i *revisionInfo) licenses() []string {
	var out []string
	seen := map[string]bool{}
	add := func(l string) {
		l = strings.TrimSpace(l)
		if l == "" || strings.EqualFold(l, "other") || seen[strings.ToLower(l)] {
			return
		}
		seen[strings.ToLower(l)] = true
		out = append(out, l)
	}
	switch l := i.CardData.License.(type) {
	case string:
		add(l)
	case []any:
		for _, x := range l {
			if s, ok := x.(string); ok {
				add(s)
			}
		}
	}
	if len(out) > 0 {
		return out
	}
	for _, t := range i.Tags {
		if lic, ok := strings.CutPrefix(t, "license:"); ok {
			add(lic)
		}
	}
	return out
}

// licenseRefusal is why repo's license policy refuses the model of info,
// or nil. A proxy asks before serving a file, so a refused model is not
// downloadable until the policy's job quarantines it.
func licenseRefusal(repo *core.Repository, t target, info *revisionInfo) error {
	p := repo.Config.LicensePolicy
	if !p.Active() {
		return nil
	}
	if reason := p.Check(info.licenses()); reason != "" {
		return fmt.Errorf("%s: %s (license policy): %w", t.id(), reason, core.ErrQuarantined)
	}
	return nil
}

func (i *revisionInfo) file(name string) (sibling, bool) {
	for _, s := range i.Siblings {
		if s.RFilename == name {
			return s, true
		}
	}
	return sibling{}, false
}

func parseInfo(b []byte) (*revisionInfo, error) {
	var info revisionInfo
	if err := json.Unmarshal(b, &info); err != nil || !commitRE.MatchString(info.Sha) {
		return nil, fmt.Errorf("the Hub's revision document is unusable: %w", core.ErrUpstream)
	}
	info.raw = b
	return &info, nil
}

func metaPath(t target) string {
	return "_meta/" + t.kind + "/" + t.id() + "/revision/" + url.PathEscape(t.revision) + ".json"
}

func (h *handler) ttl(repo *core.Repository) time.Duration {
	if p := repo.Config.Proxy; p != nil && p.MetadataTTL > 0 {
		return time.Duration(p.MetadataTTL)
	}
	return DefaultMetadataTTL
}

// revision returns the Hub's revision document of t: cached while fresh (a
// commit forever), else asked again, the stale copy serving while the Hub
// cannot be reached.
func (h *handler) revision(ctx context.Context, repo *core.Repository, t target) (*revisionInfo, error) {
	if err := routing.Check(ctx, repo, t.id()); err != nil {
		return nil, err
	}
	if repo.Type == core.RepoHosted {
		return h.hostedRevision(ctx, repo, t)
	}
	mp := metaPath(t)
	cached, asset := h.readCached(ctx, repo, mp)
	if cached != nil && (commitRE.MatchString(t.revision) || h.now().Sub(asset.UpdatedAt) < h.ttl(repo)) {
		if info, err := parseInfo(cached); err == nil {
			proxy.NoteCacheHit(ctx, asset.Size)
			return info, nil
		}
	}
	v, err, _ := h.flight.Do(repo.ID+"\x00"+mp, func() (any, error) {
		up, err := h.deps.Upstreams.ForRepository(ctx, repo)
		if err != nil {
			return nil, err
		}
		resp, err := up.Fetch(ctx, core.UpstreamRequest{Path: "api/" + t.kind + "/" + t.urlID() + "/revision/" + url.PathEscape(t.revision) + "?blobs=true",
			Package: t.id(), Header: http.Header{"Accept": []string{"application/json"}}})
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		switch {
		case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusUnauthorized:
			// The Hub answers 401 for repositories that do not exist and for private ones.
			return nil, fmt.Errorf("%s %s at %s: %w", strings.TrimSuffix(t.kind, "s"), t.id(), t.revision, core.ErrNotFound)
		case resp.StatusCode == http.StatusForbidden:
			return nil, fmt.Errorf("%s is gated: give the proxy a Hub token that was granted access (proxy.auth bearer): %w", t.id(), core.ErrForbidden)
		case resp.StatusCode == http.StatusTooManyRequests:
			return nil, fmt.Errorf("the Hub is rate limiting: %w", core.ErrRateLimited)
		case resp.StatusCode != http.StatusOK:
			return nil, fmt.Errorf("the Hub answered %d for %s: %w", resp.StatusCode, t.id(), core.ErrUpstream)
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, maxInfoBytes+1))
		if err != nil || len(b) > maxInfoBytes {
			return nil, fmt.Errorf("read the revision of %s: %w", t.id(), core.ErrUpstream)
		}
		info, err := parseInfo(b)
		if err != nil {
			return nil, err
		}
		if err := h.storeJSON(ctx, repo, mp, b); err != nil {
			h.log.WarnContext(ctx, "huggingface: cache revision failed", "repository", repo.Name, "id", t.id(), "error", err)
		}
		proxy.NoteCacheMiss(ctx, nil)
		return info, nil
	})
	if err != nil {
		if cached != nil && (errors.Is(err, core.ErrUpstream) || errors.Is(err, core.ErrRateLimited)) {
			if info, perr := parseInfo(cached); perr == nil {
				h.log.WarnContext(ctx, "huggingface: serving a stale revision", "repository", repo.Name, "id", t.id(), "error", err)
				return info, nil
			}
		}
		return nil, err
	}
	return v.(*revisionInfo), nil
}

// ---- files ----

func filePath(t target, commit, file string) string {
	return t.kind + "/" + t.id() + "/" + commit + "/" + file
}

// file returns the cached asset of a file at commit, fetching it first.
func (h *handler) file(ctx context.Context, repo *core.Repository, t target, info *revisionInfo, file string, sib sibling) (*core.Asset, error) {
	if denyGated(repo) && info.gated() {
		return nil, fmt.Errorf("%s is gated: its terms must be accepted, and this repository serves no gated models (gated policy deny): %w", t.id(), core.ErrQuarantined)
	}
	if repo.Type == core.RepoProxy {
		if err := licenseRefusal(repo, t, info); err != nil {
			return nil, err
		}
	}
	p := filePath(t, info.Sha, file)
	if a, err := h.deps.Components.GetAsset(ctx, repo.ID, p); err == nil {
		if err := h.checkPickle(ctx, repo, file, a.BlobDigest, a.Size); err != nil {
			return nil, err
		}
		proxy.NoteCacheHit(ctx, a.Size)
		return a, nil
	} else if !errors.Is(err, core.ErrNotFound) {
		return nil, err
	}
	if repo.Type == core.RepoHosted {
		return nil, fmt.Errorf("%s has no content for %s at %s: %w", t.id(), file, info.Sha, core.ErrNotFound)
	}
	v, err, _ := h.flight.Do(repo.ID+"\x00"+p, func() (any, error) {
		if a, err := h.deps.Components.GetAsset(ctx, repo.ID, p); err == nil {
			return a, nil
		}
		return h.fetchFile(context.WithoutCancel(ctx), repo, t, info, file, sib, p)
	})
	if err != nil {
		return nil, err
	}
	a := v.(*core.Asset)
	if err := h.checkPickle(ctx, repo, file, a.BlobDigest, a.Size); err != nil {
		return nil, err
	}
	return a, nil
}

func (h *handler) fetchFile(ctx context.Context, repo *core.Repository, t target, info *revisionInfo, file string, sib sibling, p string) (*core.Asset, error) {
	commit := info.Sha
	if sib.Size > maxFileBytes {
		return nil, fmt.Errorf("%s is larger than %d GiB: %w", file, maxFileBytes>>30, core.ErrInvalid)
	}
	prefix := ""
	if t.kind == "datasets" {
		prefix = "datasets/"
	}
	var segs []string
	for _, s := range strings.Split(file, "/") {
		segs = append(segs, url.PathEscape(s))
	}
	up, err := h.deps.Upstreams.ForRepository(ctx, repo)
	if err != nil {
		return nil, err
	}
	resp, err := up.Fetch(ctx, core.UpstreamRequest{Path: prefix + t.urlID() + "/resolve/" + commit + "/" + strings.Join(segs, "/"),
		Package: t.id(), RelatedHosts: DefaultDownloadHosts})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, fmt.Errorf("%s: %w", file, core.ErrNotFound)
	case resp.StatusCode == http.StatusTooManyRequests:
		return nil, fmt.Errorf("the Hub is rate limiting: %w", core.ErrRateLimited)
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("the Hub answered %d for %s: %w", resp.StatusCode, file, core.ErrUpstream)
	}
	bs, err := h.deps.Blobs.ForRepository(ctx, repo)
	if err != nil {
		return nil, err
	}
	d, n, err := bs.Put(ctx, io.LimitReader(resp.Body, sib.Size+1))
	if err != nil {
		return nil, fmt.Errorf("store %s: %w", file, err)
	}
	if n != sib.Size {
		return nil, fmt.Errorf("%s: the Hub sent %d bytes, its listing says %d: %w", file, n, sib.Size, core.ErrUpstream)
	}
	if sib.LFS != nil && d.Hex() != sib.LFS.SHA256 {
		return nil, fmt.Errorf("%s does not match the sha256 the Hub lists: %w", file, core.ErrUpstream)
	}
	// The repository's model policies decide before the file is stored: a
	// refused file is not cached, so it is neither served later nor carried
	// out in a bundle (its unreferenced blob is collected).
	if err := h.checkPickle(ctx, repo, file, d, n); err != nil {
		return nil, err
	}
	attrs := map[string]any{"kind": t.kind, "file": file, "blob_id": sib.BlobID}
	_, assets, err := h.deps.Components.Publish(ctx, repo, core.PublishRequest{
		Component: &core.Component{Namespace: t.org, Name: t.name, Version: commit, Attributes: info.attributes(t.kind)},
		Assets: []*core.Asset{{Path: p, Kind: core.AssetContent, BlobDigest: d, Size: n, ContentType: "application/octet-stream",
			Checksums: map[string]string{"sha256": d.Hex()}, Attributes: attrs}},
	})
	if err != nil {
		return nil, err
	}
	proxy.NoteCacheMiss(ctx, nil)
	return assets[0], nil
}

// ---- cache helpers ----

func (h *handler) readCached(ctx context.Context, repo *core.Repository, p string) ([]byte, *core.Asset) {
	a, err := h.deps.Components.GetAsset(ctx, repo.ID, p)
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
	b, err := io.ReadAll(io.LimitReader(rc, maxInfoBytes))
	if err != nil {
		return nil, nil
	}
	return b, a
}

func (h *handler) storeJSON(ctx context.Context, repo *core.Repository, p string, body []byte) error {
	bs, err := h.deps.Blobs.ForRepository(ctx, repo)
	if err != nil {
		return err
	}
	d, n, err := bs.Put(ctx, bytes.NewReader(body))
	if err != nil {
		return err
	}
	_, _, err = h.deps.Components.Publish(ctx, repo, core.PublishRequest{Assets: []*core.Asset{{
		Path: p, Kind: core.AssetMetadata, BlobDigest: d, Size: n, ContentType: "application/json",
	}}, Replace: true})
	return err
}

// ---- errors ----

func (h *handler) writeError(w http.ResponseWriter, r *http.Request, err error) {
	if core.AnswerClientGone(w, r, h.log, err) {
		return
	}
	err = routing.Annotate(r.Context(), err)
	code := core.HTTPStatus(err)
	msg := core.Message(err)
	switch {
	case code == http.StatusUnauthorized:
		w.Header().Set("WWW-Authenticate", `Basic realm="Hangar"`)
		msg = "authentication required: set HF_TOKEN to a Hangar token"
	case code == http.StatusTooManyRequests:
		core.SetRetryAfter(w.Header(), err)
	case code >= http.StatusInternalServerError && code != http.StatusBadGateway && code != http.StatusServiceUnavailable && code != http.StatusNotImplemented:
		h.log.ErrorContext(r.Context(), "huggingface request failed", "path", r.URL.Path, "error", err)
		msg = "internal error"
	}
	// huggingface_hub reads the message from the X-Error-Message header.
	w.Header().Set("X-Error-Message", msg)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if r.Method != http.MethodHead {
		_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
	}
}
