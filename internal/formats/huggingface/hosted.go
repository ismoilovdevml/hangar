package huggingface

// Hosted repositories: your own models and datasets, uploaded with
// huggingface_hub (hf upload, upload_folder, push_to_hub) the way the Hub
// takes them, and served to every client the proxy serves.
//
// Routes, relative to /repository/{repo}/ (writes need write on it):
//
//	GET  api/whoami-v2                                   the caller
//	POST api/repos/create                                a model or dataset (first commit)
//	POST api/validate-yaml                               model card check (accepted as is)
//	POST api/{models|datasets}/{repo_id}/preupload/{rev} upload modes, oids of unchanged files
//	POST [datasets/]{repo_id}.git/info/lfs/objects/batch LFS upload URLs (signed)
//	PUT  _lfs/{oid}?sig=...                              one file's content
//	POST api/{models|datasets}/{repo_id}/commit/{rev}    a commit (NDJSON operations)
//
// Every file goes through LFS (preupload answers "lfs" for all but empty
// files), so every file is stored once by its sha256. A commit is a version
// of the model (namespace the org, name the repository name, version the
// commit sha) holding all its files; unchanged files share their blobs with
// the commit before. The revision documents of the commit and of the branch
// it moved are stored like a proxy's, so reads take the same path.
//
// A commit may only name content uploaded to this repository (the upload
// leaves a small marker) or already in the parent commit: knowing a
// sha256 does not copy a file from another repository.
//
// Clients with hf_xet installed upload through Xet instead of LFS (xet.go):
// the files they describe are rebuilt, checked and recorded as uploaded,
// and the commit is the same.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // git blob ids are sha1 by definition
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/ismoilovdevml/hangar/internal/core"
)

const (
	// maxCommitBytes bounds a commit request (regular files travel inline,
	// base64; huggingface_hub sends only empty ones so).
	maxCommitBytes = 64 << 20
	// maxCommitFiles bounds the files of one commit's tree.
	maxCommitFiles = 100000
	// uploadPrefix holds the markers of uploaded LFS objects.
	uploadPrefix = "_uploads/"
	// signatureParam carries a signed upload URL's claims and HMAC.
	signatureParam = "sig"
)

var oidRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// gitattributes is the first commit's file, as the Hub writes one.
const gitattributes = `*.bin filter=lfs diff=lfs merge=lfs -text
*.gguf filter=lfs diff=lfs merge=lfs -text
*.h5 filter=lfs diff=lfs merge=lfs -text
*.onnx filter=lfs diff=lfs merge=lfs -text
*.parquet filter=lfs diff=lfs merge=lfs -text
*.pt filter=lfs diff=lfs merge=lfs -text
*.safetensors filter=lfs diff=lfs merge=lfs -text
`

// commitLocks serialise commits per model on this node (striped: a fixed
// set, whatever the number of models); a commit names its parent, so one
// that lost a race between nodes is refused with 409.
var commitLocks [64]sync.Mutex

func lockModel(key string) func() {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	mu := &commitLocks[h.Sum32()%uint32(len(commitLocks))]
	mu.Lock()
	return mu.Unlock
}

// hostedRevision returns the revision document of t in a hosted
// repository, or ErrNotFound.
func (h *handler) hostedRevision(ctx context.Context, repo *core.Repository, t target) (*revisionInfo, error) {
	b, _ := h.readCached(ctx, repo, metaPath(t))
	if b == nil {
		return nil, fmt.Errorf("%s %s at %s: %w", strings.TrimSuffix(t.kind, "s"), t.id(), t.revision, core.ErrNotFound)
	}
	return parseInfo(b)
}

// write authorizes a write to the request's hosted repository.
func (h *handler) write(w http.ResponseWriter, r *http.Request) (*core.Repository, context.Context, *core.Principal, bool) {
	ctx := r.Context()
	repo := core.RepositoryFrom(ctx)
	if repo == nil {
		h.writeError(w, r, fmt.Errorf("no repository: %w", core.ErrNotFound))
		return nil, ctx, nil, false
	}
	p, err := h.deps.Auth.Authenticate(ctx, core.CredentialsFromRequest(r))
	if err != nil {
		h.writeError(w, r, err)
		return nil, ctx, nil, false
	}
	ctx = core.WithPrincipal(ctx, p)
	if repo.Type != core.RepoHosted {
		h.writeError(w, r, fmt.Errorf("repository %q is a proxy of a Hub: upload to a hosted huggingface repository: %w", repo.Name, core.ErrInvalid))
		return nil, ctx, nil, false
	}
	if err := h.deps.AuthZ.Authorize(ctx, p, core.ActionWrite, core.RepoResource(repo.Name)); err != nil {
		h.writeError(w, r, err)
		return nil, ctx, nil, false
	}
	return repo, ctx, p, true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// whoami serves api/whoami-v2: huggingface_hub asks it for the namespace of
// a repo_id without one.
func (h *handler) whoami(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, err := h.deps.Auth.Authenticate(ctx, core.CredentialsFromRequest(r))
	if err == nil && p.IsAnonymous() {
		err = fmt.Errorf("whoami: %w", core.ErrUnauthenticated)
	}
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"type": "user", "name": p.Name, "fullname": p.Name, "orgs": []any{},
		"auth": map[string]any{"type": "access_token", "accessToken": map[string]any{"displayName": "hangar", "role": "write"}},
	})
}

// validateYAML serves api/validate-yaml, which huggingface_hub calls before
// it commits a README.md: the model card is taken as it is.
func (h *handler) validateYAML(w http.ResponseWriter, r *http.Request) {
	if _, _, _, ok := h.write(w, r); !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"errors": []any{}, "warnings": []any{}})
}

// createRepo serves api/repos/create.
func (h *handler) createRepo(w http.ResponseWriter, r *http.Request) {
	repo, ctx, p, ok := h.write(w, r)
	if !ok {
		return
	}
	var in struct {
		Name         string `json:"name"`
		Organization string `json:"organization"`
		Type         string `json:"type"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		h.writeError(w, r, fmt.Errorf("create repo: %w: %w", err, core.ErrInvalid))
		return
	}
	t := target{kind: "models", org: in.Organization, name: in.Name, revision: "main"}
	switch in.Type {
	case "", "model":
	case "dataset":
		t.kind = "datasets"
	default:
		h.writeError(w, r, fmt.Errorf("repository type %q: Hangar keeps models and datasets: %w", in.Type, core.ErrInvalid))
		return
	}
	if t.org == "" {
		t.org = p.Name
	}
	if !partRE.MatchString(t.org) || !partRE.MatchString(t.name) {
		h.writeError(w, r, fmt.Errorf("repository id %q: want org/name of letters, digits, '.', '_' and '-': %w", t.id(), core.ErrInvalid))
		return
	}
	u := h.repoURL(repo, t)
	unlock := lockModel(repo.ID + "\x00" + t.kind + "/" + t.id())
	defer unlock()
	if _, err := h.hostedRevision(ctx, repo, t); err == nil {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "You already created this " + strings.TrimSuffix(t.kind, "s") + " repo", "url": u})
		return
	}
	if _, err := h.commit(ctx, repo, t, nil, commitHeader{Summary: "initial commit"},
		[]commitOp{{key: "file", path: ".gitattributes", content: []byte(gitattributes)}}); err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"url": u, "name": t.id()})
}

// repoURL is the Hub-style URL of t in repo.
func (h *handler) repoURL(repo *core.Repository, t target) string {
	u := strings.TrimSuffix(h.deps.BaseURL, "/") + "/repository/" + repo.Name + "/"
	if t.kind == "datasets" {
		u += "datasets/"
	}
	return u + t.id()
}

// apiPost serves api/{models|datasets}/{repo_id}/{preupload|commit}/{rev}.
func (h *handler) apiPost(w http.ResponseWriter, r *http.Request) {
	repo, ctx, _, ok := h.write(w, r)
	if !ok {
		return
	}
	kind, rest := chi.URLParam(r, "kind"), chi.URLParam(r, "*")
	op := ""
	idPart := ""
	for _, o := range []string{"/preupload/", "/commit/"} {
		if i := strings.Index(rest, o); i >= 0 {
			op, idPart = strings.Trim(o, "/"), rest[:i]
			rest = rest[i+len(o):]
			break
		}
	}
	rev, err := url.PathUnescape(rest)
	org, name, okID := parseID(strings.Split(strings.Trim(idPart, "/"), "/"))
	if op == "" || err != nil || (kind != "models" && kind != "datasets") || !okID || !validRevision(rev) {
		h.writeError(w, r, fmt.Errorf("unknown Hub API path %q: %w", r.URL.Path, core.ErrNotFound))
		return
	}
	if op == "commit" && commitRE.MatchString(rev) {
		h.writeError(w, r, fmt.Errorf("commit to a branch such as main; %s is a commit, and commits do not change: %w", rev, core.ErrInvalid))
		return
	}
	if r.URL.Query().Get("create_pr") == "1" {
		h.writeError(w, r, fmt.Errorf("pull requests: %w", core.ErrNotImplemented))
		return
	}
	t := target{kind: kind, org: org, name: name, revision: rev}
	if op == "preupload" {
		h.preupload(w, r, ctx, repo, t)
		return
	}
	h.commitRequest(w, r, ctx, repo, t)
}

func (h *handler) preupload(w http.ResponseWriter, r *http.Request, ctx context.Context, repo *core.Repository, t target) {
	head, err := h.hostedRevision(ctx, repo, t)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	var in struct {
		Files []struct {
			Path string `json:"path"`
			Size int64  `json:"size"`
		} `json:"files"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<20)).Decode(&in); err != nil {
		h.writeError(w, r, fmt.Errorf("preupload: %w: %w", err, core.ErrInvalid))
		return
	}
	byPath := make(map[string]sibling, len(head.Siblings))
	for _, sb := range head.Siblings {
		byPath[sb.RFilename] = sb
	}
	out := make([]map[string]any, 0, len(in.Files))
	for _, f := range in.Files {
		e := map[string]any{"path": f.Path, "uploadMode": "lfs", "shouldIgnore": false}
		if f.Size == 0 {
			e["uploadMode"] = "regular"
		}
		if s, ok := byPath[f.Path]; ok && s.LFS != nil {
			e["oid"] = s.LFS.SHA256 // unchanged files are left out of the commit
		}
		out = append(out, e)
	}
	writeJSON(w, http.StatusOK, map[string]any{"files": out, "commitOid": head.Sha})
}

// ---- LFS ----

// lfsBatch serves [datasets/]{repo_id}.git/info/lfs/objects/batch: a signed
// URL to PUT each object to.
func (h *handler) lfsBatch(w http.ResponseWriter, r *http.Request) {
	p := strings.TrimPrefix(chi.URLParam(r, "*"), "/")
	idPart, ok := strings.CutSuffix(p, ".git/info/lfs/objects/batch")
	if !ok {
		h.writeError(w, r, fmt.Errorf("unknown path %q: %w", r.URL.Path, core.ErrNotFound))
		return
	}
	repo, ctx, principal, ok := h.write(w, r)
	if !ok {
		return
	}
	idPart = strings.TrimPrefix(idPart, "datasets/")
	if _, _, okID := parseID(strings.Split(idPart, "/")); !okID {
		h.writeError(w, r, fmt.Errorf("unknown path %q: %w", r.URL.Path, core.ErrNotFound))
		return
	}
	var in struct {
		Operation string `json:"operation"`
		Objects   []struct {
			OID  string `json:"oid"`
			Size int64  `json:"size"`
		} `json:"objects"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<20)).Decode(&in); err != nil {
		h.writeError(w, r, fmt.Errorf("lfs batch: %w: %w", err, core.ErrInvalid))
		return
	}
	if in.Operation != "upload" {
		h.writeError(w, r, fmt.Errorf("lfs %q: files are downloaded from resolve/: %w", in.Operation, core.ErrNotImplemented))
		return
	}
	objects := make([]map[string]any, 0, len(in.Objects))
	for _, o := range in.Objects {
		obj := map[string]any{"oid": o.OID, "size": o.Size}
		if !oidRE.MatchString(o.OID) || o.Size < 0 || o.Size > maxFileBytes {
			obj["error"] = map[string]any{"code": 422, "message": "want a sha256 oid and a size up to 200 GiB"}
			objects = append(objects, obj)
			continue
		}
		href, err := h.uploadURL(ctx, repo, principal, o.OID, o.Size)
		if err != nil {
			h.writeError(w, r, err)
			return
		}
		obj["authenticated"] = true
		obj["actions"] = map[string]any{"upload": map[string]any{"href": href, "expires_in": int(h.opts.URLTTL.Seconds())}}
		objects = append(objects, obj)
	}
	w.Header().Set("Content-Type", "application/vnd.git-lfs+json")
	_ = json.NewEncoder(w).Encode(map[string]any{"transfer": "basic", "objects": objects})
}

// uploadClaims are what a signed upload URL asserts.
type uploadClaims struct {
	Repo      string             `json:"r"`
	OID       string             `json:"o"`
	Size      int64              `json:"z"`
	ExpiresAt int64              `json:"e"`
	ID        string             `json:"i,omitempty"`
	Name      string             `json:"n"`
	Kind      core.PrincipalKind `json:"k"`
	Source    string             `json:"s,omitempty"`
	Roles     []string           `json:"l,omitempty"`
	TokenID   string             `json:"t,omitempty"`
	Scopes    []core.Privilege   `json:"c,omitempty"`
}

func (h *handler) mac(payload string) string {
	m := hmac.New(sha256.New, h.opts.Key)
	m.Write([]byte("hangar huggingface lfs upload v1\x00" + payload))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// uploadURL is where the LFS client PUTs object oid: it sends no
// credentials there, so the URL carries the uploader's identity, signed.
func (h *handler) uploadURL(_ context.Context, repo *core.Repository, p *core.Principal, oid string, size int64) (string, error) {
	c := uploadClaims{Repo: repo.Name, OID: oid, Size: size, ExpiresAt: h.opts.Now().Add(h.opts.URLTTL).Unix(),
		ID: p.ID, Name: p.Name, Kind: p.Kind, Source: p.Source, Roles: p.Roles, TokenID: p.TokenID, Scopes: p.Scopes}
	body, err := json.Marshal(c)
	if err != nil {
		return "", fmt.Errorf("sign upload URL: %w", err)
	}
	payload := base64.RawURLEncoding.EncodeToString(body)
	return strings.TrimSuffix(h.deps.BaseURL, "/") + "/repository/" + repo.Name + "/_lfs/" + oid + "?" + signatureParam + "=" + payload + "." + h.mac(payload), nil
}

var errBadUpload = fmt.Errorf("upload link is invalid or expired; run the upload again: %w", core.ErrUnauthenticated)

// lfsPut serves PUT _lfs/{oid}: one object's content, checked against its
// sha256 and size.
func (h *handler) lfsPut(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	repo := core.RepositoryFrom(ctx)
	oid := chi.URLParam(r, "oid")
	payload, mac, ok := strings.Cut(r.URL.Query().Get(signatureParam), ".")
	var c uploadClaims
	if ok && hmac.Equal([]byte(mac), []byte(h.mac(payload))) {
		if body, err := base64.RawURLEncoding.DecodeString(payload); err != nil || json.Unmarshal(body, &c) != nil {
			ok = false
		}
	} else {
		ok = false
	}
	if repo == nil || !ok || c.Repo != repo.Name || c.OID != oid || h.opts.Now().Unix() > c.ExpiresAt {
		h.writeError(w, r, errBadUpload)
		return
	}
	p := &core.Principal{ID: c.ID, Name: c.Name, Kind: c.Kind, Source: c.Source, Roles: c.Roles, TokenID: c.TokenID, Scopes: c.Scopes}
	if h.opts.Reload != nil {
		var err error
		if p, err = h.opts.Reload(ctx, p); err != nil {
			h.writeError(w, r, err)
			return
		}
	}
	ctx = core.WithPrincipal(ctx, p)
	if err := h.deps.AuthZ.Authorize(ctx, p, core.ActionWrite, core.RepoResource(repo.Name)); err != nil {
		h.writeError(w, r, err)
		return
	}
	bs, err := h.deps.Blobs.ForRepository(ctx, repo)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	if err := core.CheckQuota(ctx, h.deps.Components, repo, c.Size); err != nil {
		h.writeError(w, r, err)
		return
	}
	d, n, err := bs.Put(ctx, io.LimitReader(r.Body, c.Size+1))
	if err != nil {
		h.writeError(w, r, fmt.Errorf("store %s: %w", oid, err))
		return
	}
	if n != c.Size || d.Hex() != oid {
		h.writeError(w, r, fmt.Errorf("object %s: got %d bytes with sha256 %s, want %d bytes: %w", oid, n, d.Hex(), c.Size, core.ErrInvalid))
		return
	}
	marker, _ := json.Marshal(map[string]any{"oid": oid, "size": n, "by": p.Name})
	if err := h.storeJSON(ctx, repo, uploadPrefix+oid+".json", marker); err != nil {
		h.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// uploaded reports the size of object oid if it was uploaded to repo.
func (h *handler) uploaded(ctx context.Context, repo *core.Repository, oid string) (int64, bool) {
	b, _ := h.readCached(ctx, repo, uploadPrefix+oid+".json")
	if b == nil {
		return 0, false
	}
	var m struct {
		Size int64 `json:"size"`
	}
	if json.Unmarshal(b, &m) != nil {
		return 0, false
	}
	return m.Size, true
}

// ---- commits ----

type commitHeader struct {
	Summary      string `json:"summary"`
	Description  string `json:"description"`
	ParentCommit string `json:"parentCommit"`
}

// commitOp is one operation of a commit.
type commitOp struct {
	key     string // file, lfsFile, deletedFile, deletedFolder
	path    string
	content []byte // file
	oid     string // lfsFile
	size    int64  // lfsFile; -1 when the client left it out (a copy)
}

func (h *handler) commitRequest(w http.ResponseWriter, r *http.Request, ctx context.Context, repo *core.Repository, t target) {
	var hdr commitHeader
	var ops []commitOp
	sc := bufio.NewScanner(io.LimitReader(r.Body, maxCommitBytes+1))
	sc.Buffer(make([]byte, 64<<10), maxCommitBytes)
	first := true
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var item struct {
			Key   string          `json:"key"`
			Value json.RawMessage `json:"value"`
		}
		if err := json.Unmarshal(line, &item); err != nil {
			h.writeError(w, r, fmt.Errorf("commit: %w: %w", err, core.ErrInvalid))
			return
		}
		if first {
			first = false
			if item.Key != "header" || json.Unmarshal(item.Value, &hdr) != nil {
				h.writeError(w, r, fmt.Errorf("commit: the first line must be the header: %w", core.ErrInvalid))
				return
			}
			continue
		}
		var v struct {
			Path     string `json:"path"`
			Content  string `json:"content"`
			Encoding string `json:"encoding"`
			Algo     string `json:"algo"`
			OID      string `json:"oid"`
			Size     *int64 `json:"size"`
		}
		if err := json.Unmarshal(item.Value, &v); err != nil {
			h.writeError(w, r, fmt.Errorf("commit: %w: %w", err, core.ErrInvalid))
			return
		}
		op := commitOp{key: item.Key, path: v.Path, oid: v.OID, size: -1}
		switch item.Key {
		case "file":
			b := []byte(v.Content)
			if v.Encoding == "base64" {
				var err error
				if b, err = base64.StdEncoding.DecodeString(v.Content); err != nil {
					h.writeError(w, r, fmt.Errorf("commit: %s: %w: %w", v.Path, err, core.ErrInvalid))
					return
				}
			}
			op.content = b
		case "lfsFile":
			if v.Algo != "" && v.Algo != "sha256" {
				h.writeError(w, r, fmt.Errorf("commit: %s: LFS algorithm %q: %w", v.Path, v.Algo, core.ErrInvalid))
				return
			}
			if v.Size != nil {
				op.size = *v.Size
			}
		case "deletedFile", "deletedFolder":
		default:
			h.writeError(w, r, fmt.Errorf("commit: operation %q: %w", item.Key, core.ErrNotImplemented))
			return
		}
		ops = append(ops, op)
	}
	if err := sc.Err(); err != nil || first {
		h.writeError(w, r, fmt.Errorf("commit: unreadable or empty request: %w", core.ErrInvalid))
		return
	}
	unlock := lockModel(repo.ID + "\x00" + t.kind + "/" + t.id())
	defer unlock()
	head, err := h.hostedRevision(ctx, repo, t)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	if hdr.ParentCommit != "" && hdr.ParentCommit != head.Sha {
		h.writeError(w, r, fmt.Errorf("%s moved to %s since %s: %w", t.revision, head.Sha, hdr.ParentCommit, core.ErrAlreadyExists))
		return
	}
	sha, err := h.commit(ctx, repo, t, head, hdr, ops)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"commitUrl": h.repoURL(repo, t) + "/commit/" + sha, "commitOid": sha, "pullRequestUrl": nil})
}

// commit applies ops to head (nil: the first commit) and moves t.revision
// to the new commit, which it returns.
func (h *handler) commit(ctx context.Context, repo *core.Repository, t target, head *revisionInfo, hdr commitHeader, ops []commitOp) (string, error) {
	files := map[string]sibling{}
	parent := ""
	// card is what the model card says (task, license, base models), kept
	// from the parent until a commit changes README.md.
	var card revisionInfo
	if head != nil {
		card.PipelineTag, card.LibraryName, card.CardData, card.Tags = head.PipelineTag, head.LibraryName, head.CardData, head.Tags
		parent = head.Sha
		for _, s := range head.Siblings {
			files[s.RFilename] = s
		}
	}
	known := map[string]int64{} // sha256 -> size of content the parent holds
	for _, s := range files {
		if s.LFS != nil {
			known[s.LFS.SHA256] = s.LFS.Size
		}
	}
	bs, err := h.deps.Blobs.ForRepository(ctx, repo)
	if err != nil {
		return "", err
	}
	digest := sha1.New() //nolint:gosec // commit ids are git-style sha1
	fmt.Fprintf(digest, "parent %s\nrevision %s\ntime %d\nsummary %s\n", parent, t.revision, h.now().UnixNano(), hdr.Summary)
	for _, op := range ops {
		p := path.Clean(strings.TrimPrefix(op.path, "/"))
		if op.key != "deletedFolder" && (p == "." || p == ".." || strings.HasPrefix(p, "../") || strings.HasPrefix(p, uploadPrefix)) {
			return "", fmt.Errorf("commit: path %q: %w", op.path, core.ErrInvalid)
		}
		fmt.Fprintf(digest, "%s %s %s\n", op.key, p, op.oid)
		switch op.key {
		case "file":
			d, n, err := bs.Put(ctx, bytes.NewReader(op.content))
			if err != nil {
				return "", fmt.Errorf("store %s: %w", p, err)
			}
			if err := h.checkPickle(ctx, repo, p, d, n); err != nil {
				return "", err
			}
			if strings.EqualFold(p, "README.md") {
				card = cardOf(op.content)
			}
			files[p] = lfsSibling(p, d.Hex(), n)
		case "lfsFile":
			if !oidRE.MatchString(op.oid) {
				return "", fmt.Errorf("commit: %s: oid %q: %w", p, op.oid, core.ErrInvalid)
			}
			size, ok := known[op.oid]
			if !ok {
				if size, ok = h.uploaded(ctx, repo, op.oid); !ok {
					return "", fmt.Errorf("commit: %s: object %s was not uploaded to %s: %w", p, op.oid, repo.Name, core.ErrInvalid)
				}
			}
			if op.size >= 0 && op.size != size {
				return "", fmt.Errorf("commit: %s: size %d, the object has %d: %w", p, op.size, size, core.ErrInvalid)
			}
			// A pickle the repository's policy refuses is not committed.
			if err := h.checkPickle(ctx, repo, p, core.Digest("sha256:"+op.oid), size); err != nil {
				return "", err
			}
			files[p] = lfsSibling(p, op.oid, size)
			known[op.oid] = size
			if strings.EqualFold(p, "README.md") {
				card = revisionInfo{}
				if size <= maxCardFile {
					if rc, err := bs.Get(ctx, core.Digest("sha256:"+op.oid)); err == nil {
						b, _ := io.ReadAll(io.LimitReader(rc, maxCardFile))
						_ = rc.Close()
						card = cardOf(b)
					}
				}
			}
		case "deletedFile":
			delete(files, p)
			if strings.EqualFold(p, "README.md") {
				card = revisionInfo{}
			}
		case "deletedFolder":
			prefix := strings.TrimSuffix(p, "/") + "/"
			for f := range files {
				if p == "." || strings.HasPrefix(f, prefix) {
					delete(files, f)
				}
			}
		}
	}
	if len(files) > maxCommitFiles {
		return "", fmt.Errorf("commit: %d files, at most %d: %w", len(files), maxCommitFiles, core.ErrInvalid)
	}
	sha := hex.EncodeToString(digest.Sum(nil))
	names := make([]string, 0, len(files))
	for f := range files {
		names = append(names, f)
	}
	sort.Strings(names)
	siblings := make([]sibling, 0, len(names))
	assets := make([]*core.Asset, 0, len(names))
	ct := target{kind: t.kind, org: t.org, name: t.name, revision: sha}
	for _, f := range names {
		s := files[f]
		siblings = append(siblings, s)
		assets = append(assets, &core.Asset{Path: filePath(ct, sha, f), Kind: core.AssetContent,
			BlobDigest: core.Digest("sha256:" + s.LFS.SHA256), Size: s.Size, ContentType: "application/octet-stream",
			Checksums: map[string]string{"sha256": s.LFS.SHA256}, Attributes: map[string]any{"kind": t.kind, "file": f, "blob_id": s.BlobID}})
	}
	card.Siblings = siblings
	attrs := card.attributes(t.kind)
	attrs["summary"] = hdr.Summary
	if parent != "" {
		attrs["parent"] = parent
	}
	if _, _, err := h.deps.Components.Publish(ctx, repo, core.PublishRequest{
		Component: &core.Component{Namespace: t.org, Name: t.name, Version: sha, Attributes: attrs},
		Assets:    assets,
	}); err != nil {
		return "", err
	}
	doc, err := json.Marshal(map[string]any{
		"_id": sha, "id": t.id(), "modelId": t.id(), "author": t.org, "sha": sha,
		"lastModified": h.now().UTC().Format(time.RFC3339), "createdAt": h.now().UTC().Format(time.RFC3339),
		"private": false, "disabled": false, "gated": false, "downloads": 0, "likes": 0, "tags": append([]string{}, card.Tags...),
		"pipeline_tag": card.PipelineTag, "library_name": card.LibraryName, "cardData": card.CardData,
		"siblings": siblings,
	})
	if err != nil {
		return "", err
	}
	for _, rev := range []string{sha, t.revision} {
		rt := t
		rt.revision = rev
		if err := h.storeJSON(ctx, repo, metaPath(rt), doc); err != nil {
			return "", err
		}
	}
	return sha, nil
}

// lfsSibling lists a file stored by its sha256, with the git blob id of
// its LFS pointer as the Hub reports it.
func lfsSibling(name, oid string, size int64) sibling {
	pointer := "version https://git-lfs.github.com/spec/v1\noid sha256:" + oid + "\nsize " + strconv.FormatInt(size, 10) + "\n"
	g := sha1.New() //nolint:gosec // git blob ids are sha1 by definition
	fmt.Fprintf(g, "blob %d\x00%s", len(pointer), pointer)
	return sibling{RFilename: name, BlobID: hex.EncodeToString(g.Sum(nil)), Size: size,
		LFS: &lfsInfo{SHA256: oid, Size: size, PointerSize: len(pointer)}}
}
