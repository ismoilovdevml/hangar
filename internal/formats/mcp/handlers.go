package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/mod/semver"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats/internal/repokit"
	"github.com/ismoilovdevml/hangar/internal/routing"
)

// Listing bounds.
const (
	defaultLimit = 30
	maxLimit     = 100
	// maxStored bounds the versions a hosted repository lists from.
	maxStored = 10000
	// maxRemote bounds a registry answer a proxy reads.
	maxRemote = 8 << 20
	// defaultTTL is how long a proxy serves a cached answer before asking
	// the registry again, when the repository sets no metadata TTL.
	defaultTTL = 10 * time.Minute
)

// query is a list request.
type query struct {
	cursor, search, version string
	limit                   int
	since                   time.Time
	raw                     url.Values
}

func parseQuery(r *http.Request) (query, error) {
	v := r.URL.Query()
	q := query{cursor: v.Get("cursor"), search: v.Get("search"), version: v.Get("version"), limit: defaultLimit, raw: v}
	if s := v.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			return q, fmt.Errorf("limit %q: want a positive number: %w", s, core.ErrInvalid)
		}
		q.limit = min(n, maxLimit)
	}
	if s := v.Get("updated_since"); s != "" {
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return q, fmt.Errorf("updated_since %q: want an RFC 3339 time: %w", s, core.ErrInvalid)
		}
		q.since = t
	}
	return q, nil
}

// list serves GET v0.1/servers.
func (h *handler) list(w http.ResponseWriter, r *http.Request) {
	repo, r, ok := h.begin(w, r, core.ActionRead)
	if !ok {
		return
	}
	q, err := parseQuery(r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	ctx := r.Context()
	leaves, err := h.sources(ctx, repo)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	// The cursor of a group names the member and that member's own cursor.
	start, inner := 0, q.cursor
	if repo.Type == core.RepoGroup && q.cursor != "" {
		if start, inner, ok = decodeCursor(q.cursor); !ok || start >= len(leaves) {
			h.fail(w, r, fmt.Errorf("cursor %q: %w", q.cursor, core.ErrInvalid))
			return
		}
	}
	out := []entry{}
	next := ""
	for i := start; i < len(leaves) && len(out) < q.limit; i++ {
		lq := q
		lq.cursor, lq.limit = inner, q.limit-len(out)
		page, more, err := h.listLeaf(ctx, repo, leaves[i], lq)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		out = append(out, page...)
		inner = ""
		switch {
		case more != "" && repo.Type == core.RepoGroup:
			next = encodeCursor(i, more)
		case more != "":
			next = more
		case len(out) >= q.limit && i+1 < len(leaves):
			next = encodeCursor(i+1, "")
		}
		if next != "" {
			break
		}
	}
	meta := map[string]any{"count": len(out)}
	if next != "" {
		meta["nextCursor"] = next
	}
	writeJSON(w, http.StatusOK, map[string]any{"servers": out, "metadata": meta})
}

func encodeCursor(member int, inner string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(member) + "\x00" + inner))
}

func decodeCursor(c string) (int, string, bool) {
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return 0, "", false
	}
	m, inner, ok := strings.Cut(string(b), "\x00")
	n, err := strconv.Atoi(m)
	return n, inner, ok && err == nil && n >= 0
}

// listLeaf lists one page of a hosted or proxy repository.
func (h *handler) listLeaf(ctx context.Context, group *core.Repository, l repokit.Leaf, q query) ([]entry, string, error) {
	allowed := func(full string) bool {
		if l.Repo.RoutingBlock(full) != nil {
			return false
		}
		return group.Type != core.RepoGroup || !l.Excludes(full)
	}
	if l.Proxy() {
		page, next, err := h.remoteList(ctx, l.Repo, q, allowed)
		if err == nil || (!errors.Is(err, core.ErrUpstream) && !errors.Is(err, core.ErrRateLimited)) {
			return page, next, err
		}
		h.log.WarnContext(ctx, "mcp: registry unreachable; listing the cached servers", "repository", l.Repo.Name, "error", err)
	}
	vs, _, err := h.stored(ctx, l.Repo, "", "")
	if err != nil {
		return nil, "", err
	}
	var sel []*version
	for _, v := range vs {
		if !allowed(v.full) || !q.matches(v) {
			continue
		}
		sel = append(sel, v)
	}
	i := 0
	if q.cursor != "" {
		i = sort.Search(len(sel), func(k int) bool { return sel[k].key() > q.cursor })
	}
	end := min(i+q.limit, len(sel))
	out := make([]entry, 0, end-i)
	for _, v := range sel[i:end] {
		out = append(out, v.entry())
	}
	next := ""
	if end < len(sel) && end > i {
		next = sel[end-1].key()
	}
	return out, next, nil
}

func (q query) matches(v *version) bool {
	switch {
	case q.search != "" && !strings.Contains(strings.ToLower(v.full), strings.ToLower(q.search)):
		return false
	case q.version == "latest" && !v.latest:
		return false
	case q.version != "" && q.version != "latest" && q.version != v.ver:
		return false
	case !q.since.IsZero() && v.updated.Before(q.since):
		return false
	}
	return true
}

// key orders versions as the official registry does: by name, then by
// version as text. It is also the cursor of a stored list.
func (v *version) key() string { return v.full + ":" + v.ver }

// server serves v0.1/servers/{serverName}/versions[/{version}].
func (h *handler) server(w http.ResponseWriter, r *http.Request) {
	repo, r, ok := h.begin(w, r, core.ActionRead)
	if !ok {
		return
	}
	full, ver, list, ok := parseServerPath(serverRest(r, repo.Name))
	if !ok {
		h.fail(w, r, fmt.Errorf("unknown registry path %q: %w", r.URL.Path, core.ErrNotFound))
		return
	}
	ctx := r.Context()
	leaves, err := h.sources(ctx, repo)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if list {
		out, err := h.versions(ctx, repo, leaves, full)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"servers": out, "metadata": map[string]any{"count": len(out)}})
		return
	}
	var firstErr error
	for _, l := range leaves {
		e, err := h.versionOf(ctx, repo, l, full, ver)
		if err == nil {
			writeJSON(w, http.StatusOK, e)
			return
		}
		if firstErr == nil || errors.Is(firstErr, core.ErrNotFound) {
			firstErr = err
		}
	}
	if firstErr == nil {
		firstErr = fmt.Errorf("server %s: %w", full, core.ErrNotFound)
	}
	h.fail(w, r, firstErr)
}

// serverRest is the request path after v0.1/servers/ (or v0/servers/),
// decoded once from the path as the client sent it: a name may arrive
// URL-encoded (io.github.acme%2Fweather) or not, and "%252F" stays "%2F".
func serverRest(r *http.Request, repo string) string {
	esc := r.URL.EscapedPath()
	for _, p := range []string{"/repository/" + repo + "/v0.1/servers/", "/repository/" + repo + "/v0/servers/"} {
		if rest, ok := strings.CutPrefix(esc, p); ok {
			if u, err := url.PathUnescape(rest); err == nil {
				return u
			}
			return ""
		}
	}
	return ""
}

// parseServerPath splits {serverName}/versions[/{version}].
func parseServerPath(rest string) (full, ver string, list, ok bool) {
	parts := strings.SplitN(rest, "/", 4)
	if len(parts) < 3 || parts[2] != "versions" {
		return "", "", false, false
	}
	full = parts[0] + "/" + parts[1]
	if !validName(full) {
		return "", "", false, false
	}
	if len(parts) == 3 {
		return full, "", true, true
	}
	ver = parts[3]
	if ver == "" || strings.Contains(ver, "/") || ver == "." || ver == ".." || strings.HasPrefix(ver, "_") {
		return "", "", false, false
	}
	return full, ver, false, true
}

// versions lists every version of server full across leaves.
func (h *handler) versions(ctx context.Context, group *core.Repository, leaves []repokit.Leaf, full string) ([]entry, error) {
	out := []entry{}
	seen := map[string]bool{}
	var firstErr error
	for _, l := range leaves {
		if group.Type == core.RepoGroup && !l.Allows(ctx, full) {
			continue
		}
		var es []entry
		var err error
		if l.Proxy() {
			es, err = h.remoteVersions(ctx, l.Repo, full)
		} else {
			var vs []*version
			ns, name, _ := splitName(full)
			if vs, _, err = h.stored(ctx, l.Repo, ns, name); err == nil {
				for _, v := range vs {
					es = append(es, v.entry())
				}
			}
		}
		if err != nil {
			if firstErr == nil && !errors.Is(err, core.ErrNotFound) {
				firstErr = err
			}
			continue
		}
		for _, e := range es {
			var s struct{ Version string }
			_ = json.Unmarshal(e.Server, &s)
			if !seen[s.Version] {
				seen[s.Version] = true
				out = append(out, e)
			}
		}
	}
	if len(out) == 0 {
		if firstErr != nil {
			return nil, firstErr
		}
		return nil, fmt.Errorf("server %s: %w", full, core.ErrNotFound)
	}
	return out, nil
}

// versionOf returns version ver ("latest" allowed) of server full in leaf l.
func (h *handler) versionOf(ctx context.Context, group *core.Repository, l repokit.Leaf, full, ver string) (entry, error) {
	if group.Type == core.RepoGroup && !l.Allows(ctx, full) {
		return entry{}, fmt.Errorf("server %s: %w", full, core.ErrNotFound)
	}
	if l.Proxy() {
		return h.remoteVersion(ctx, l.Repo, full, ver)
	}
	ns, name, _ := splitName(full)
	vs, quarantined, err := h.stored(ctx, l.Repo, ns, name)
	if err != nil {
		return entry{}, err
	}
	for _, v := range vs {
		if v.ver == ver || ver == "latest" && v.latest {
			return v.entry(), nil
		}
	}
	if quarantined[full+":"+ver] {
		return entry{}, fmt.Errorf("server %s version %s: %w", full, ver, core.ErrQuarantined)
	}
	return entry{}, fmt.Errorf("server %s version %s: %w", full, ver, core.ErrNotFound)
}

// docs caches parsed documents by blob digest: a stored document never
// changes.
var docs = struct {
	sync.Mutex
	m map[core.Digest]*version
}{m: map[core.Digest]*version{}}

const maxDocs = 8192

// stored reads the server versions repo holds (of server ns/name, or all
// when ns is empty), sorted by name and version, with isLatest set.
// Quarantined versions are left out and returned as "name:version" keys.
func (h *handler) stored(ctx context.Context, repo *core.Repository, ns, name string) ([]*version, map[string]bool, error) {
	q := core.ComponentQuery{RepositoryID: repo.ID, Limit: core.MaxPageSize}
	prefix := "servers/"
	if ns != "" {
		q.Namespace, q.Name = &ns, name
		prefix += ns + "/" + name + "/"
	}
	file := fileHosted
	if repo.Type == core.RepoProxy {
		file = fileProxy
	}
	assets, err := h.assetsUnder(ctx, repo, prefix)
	if err != nil {
		return nil, nil, err
	}
	var out []*version
	quarantined := map[string]bool{}
	for {
		page, err := h.Deps.Components.ListComponents(ctx, q)
		if err != nil {
			return nil, nil, err
		}
		for _, c := range page.Items {
			if c.Quarantined {
				quarantined[c.Namespace+"/"+c.Name+":"+c.Version] = true
				continue
			}
			a := assets[assetPath(c.Namespace, c.Name, c.Version, file)]
			if a == nil {
				continue
			}
			v, err := h.load(ctx, repo, c, a)
			if err != nil {
				if errors.Is(err, core.ErrNotFound) {
					continue
				}
				return nil, nil, err
			}
			out = append(out, v)
		}
		if page.NextCursor == "" || len(out) >= maxStored {
			break
		}
		q.Cursor = page.NextCursor
	}
	sort.Slice(out, func(i, j int) bool { return out[i].key() < out[j].key() })
	markLatest(out)
	return out, quarantined, nil
}

// assetsUnder lists repo's assets below prefix by path, in pages rather
// than one lookup per version.
func (h *handler) assetsUnder(ctx context.Context, repo *core.Repository, prefix string) (map[string]*core.Asset, error) {
	out := map[string]*core.Asset{}
	q := core.AssetQuery{RepositoryID: repo.ID, PathPrefix: prefix, Limit: core.MaxPageSize}
	for {
		page, err := h.Deps.Components.ListAssets(ctx, q)
		if err != nil {
			return nil, err
		}
		for _, a := range page.Items {
			out[a.Path] = a
		}
		if page.NextCursor == "" || len(out) >= 2*maxStored {
			return out, nil
		}
		q.Cursor = page.NextCursor
	}
}

// load reads the stored document a of version c.
func (h *handler) load(ctx context.Context, repo *core.Repository, c *core.Component, a *core.Asset) (*version, error) {
	docs.Lock()
	cached := docs.m[a.BlobDigest]
	docs.Unlock()
	if cached == nil {
		b, err := h.ReadAsset(ctx, repo, a, maxRemote)
		if err != nil {
			return nil, err
		}
		doc, meta, _, err := readEntry(b)
		if err != nil {
			h.log.WarnContext(ctx, "mcp: stored document unreadable", "repository", repo.Name, "path", a.Path, "error", err)
			return nil, fmt.Errorf("%s: %w", a.Path, core.ErrNotFound)
		}
		cached = &version{doc: doc, meta: meta}
		docs.Lock()
		if len(docs.m) >= maxDocs {
			docs.m = map[core.Digest]*version{}
		}
		docs.m[a.BlobDigest] = cached
		docs.Unlock()
	}
	v := *cached
	v.full, v.ver = c.Namespace+"/"+c.Name, c.Version
	v.published, v.updated = c.CreatedAt, a.UpdatedAt
	return &v, nil
}

// markLatest sets isLatest on the newest version of each server: the
// highest semantic version, else the last published.
func markLatest(vs []*version) {
	best := map[string]*version{}
	for _, v := range vs {
		b := best[v.full]
		if b == nil || newer(v, b) {
			best[v.full] = v
		}
	}
	for _, v := range best {
		v.latest = true
	}
}

func newer(a, b *version) bool {
	sa, sb := "v"+a.ver, "v"+b.ver
	switch va, vb := semver.IsValid(sa), semver.IsValid(sb); {
	case va && vb:
		if c := semver.Compare(sa, sb); c != 0 {
			return c > 0
		}
	case va != vb:
		return va
	}
	return a.published.After(b.published)
}

// publish serves POST v0.1/publish: a server.json into a hosted
// repository (or a group's write member).
func (h *handler) publish(w http.ResponseWriter, r *http.Request) {
	repo := core.RepositoryFrom(r.Context())
	if repo == nil {
		h.fail(w, r, fmt.Errorf("no repository: %w", core.ErrNotFound))
		return
	}
	// Write access to the repository addressed comes first: a caller
	// without it learns nothing of where writes would go.
	r, ok := h.authorize(w, r, repo, core.ActionWrite)
	if !ok {
		return
	}
	ctx := r.Context()
	target, err := h.WriteTarget(ctx, repo)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if target == nil {
		w.Header().Set("Allow", "GET")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": fmt.Sprintf("%s repository %s does not take publishing; publish to a hosted MCP repository", repo.Type, repo.Name)})
		return
	}
	if target != repo {
		if err := h.Deps.AuthZ.Authorize(ctx, core.PrincipalFrom(ctx), core.ActionWrite, core.RepoResource(target.Name)); err != nil {
			h.fail(w, r, err)
			return
		}
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxServerJSON+1))
	if err != nil {
		h.fail(w, r, fmt.Errorf("read server.json: %w: %w", err, core.ErrInvalid))
		return
	}
	s, err := parseServer(body)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": core.Message(err)})
		return
	}
	ns, name, _ := splitName(s.Name)
	if err := core.CheckQuota(ctx, h.Deps.Components, target, int64(len(body))); err != nil {
		h.fail(w, r, err)
		return
	}
	bs, err := h.Deps.Blobs.ForRepository(ctx, target)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	d, n, err := bs.Put(ctx, bytes.NewReader(body))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	c, _, err := h.Deps.Components.Publish(ctx, target, core.PublishRequest{
		Component: &core.Component{Namespace: ns, Name: name, Version: s.Version, Attributes: attributes(s)},
		Assets: []*core.Asset{{Path: assetPath(ns, name, s.Version, fileHosted), BlobDigest: d, Size: n,
			Kind: core.AssetContent, ContentType: "application/json"}},
	})
	if err != nil {
		h.fail(w, r, err)
		return
	}
	vs, _, err := h.stored(ctx, target, ns, name)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	for _, v := range vs {
		if v.ver == c.Version {
			writeJSON(w, http.StatusOK, v.entry())
			return
		}
	}
	h.fail(w, r, fmt.Errorf("published %s %s is not listed: %w", s.Name, s.Version, core.ErrNotFound))
}

// validationIssue and validationResult are the registry's answer to
// v0/validate, which mcp-publisher prints.
type validationIssue struct {
	Type      string `json:"type"`
	Path      string `json:"path"`
	Message   string `json:"message"`
	Severity  string `json:"severity"`
	Reference string `json:"reference"`
}

type validationResult struct {
	Valid  bool              `json:"valid"`
	Issues []validationIssue `json:"issues"`
}

// validate serves POST v0.1/validate: the checks publishing makes, without
// storing anything. mcp-publisher sends no token here, and the answer
// reveals nothing of the repository, so it needs no authorization.
func (h *handler) validate(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxServerJSON+1))
	if err != nil {
		h.fail(w, r, fmt.Errorf("read server.json: %w: %w", err, core.ErrInvalid))
		return
	}
	res := validationResult{Valid: true, Issues: []validationIssue{}}
	if _, err := parseServer(body); err != nil {
		var fe *fieldError
		path := ""
		if errors.As(err, &fe) {
			path = fe.path
		}
		res.Valid = false
		res.Issues = append(res.Issues, validationIssue{Type: "semantic", Path: path, Message: err.Error(), Severity: "error", Reference: "hangar"})
	}
	writeJSON(w, http.StatusOK, res)
}

// ---- proxy ----

func (h *handler) remoteBase(repo *core.Repository) (string, error) {
	if repo.Config.Proxy == nil || repo.Config.Proxy.RemoteURL == "" {
		return "", fmt.Errorf("proxy repository %q has no remote: %w", repo.Name, core.ErrInvalid)
	}
	return strings.TrimSuffix(repo.Config.Proxy.RemoteURL, "/") + "/v0.1/", nil
}

// remoteJSON gets a registry document: about server pkg, or a list (pkg
// empty) that routing rules filter afterwards.
func (h *handler) remoteJSON(ctx context.Context, repo *core.Repository, u, pkg string, v any) error {
	up, err := h.Deps.Upstreams.ForRepository(ctx, repo)
	if err != nil {
		return err
	}
	resp, err := up.Fetch(ctx, core.UpstreamRequest{URL: u, Package: pkg, Index: pkg == ""})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return fmt.Errorf("%s: %w", u, core.ErrNotFound)
	case resp.StatusCode == http.StatusTooManyRequests:
		return fmt.Errorf("the registry is rate limiting: %w", core.ErrRateLimited)
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("the registry answered %d: %w", resp.StatusCode, core.ErrUpstream)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxRemote+1))
	if err != nil || len(b) > maxRemote {
		return fmt.Errorf("read the registry's answer: %w", core.ErrUpstream)
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("the registry's answer: %s: %w", err.Error(), core.ErrUpstream)
	}
	return nil
}

type remotePage struct {
	Servers  []entry `json:"servers"`
	Metadata struct {
		NextCursor string `json:"nextCursor"`
	} `json:"metadata"`
}

// maxScan bounds the registry pages one list request reads when routing
// rules leave out much of what the registry lists.
const maxScan = 20

// remoteList lists a page of the registry, leaving out what routing rules
// keep from the repository.
//
// A proxy whose allow patterns all start with a fixed prefix
// ("io.github.acme/*") asks the registry, whose search matches a
// substring, for each prefix in turn: the cursor names the prefix and the
// registry's cursor within it, and the client's own search filters here.
// Otherwise the registry is read in order, on while rules leave the page
// short. Either way the registry is asked for no more than is missing, so
// no listed server is skipped.
func (h *handler) remoteList(ctx context.Context, repo *core.Repository, q query, allowed func(string) bool) ([]entry, string, error) {
	quarantined, err := h.quarantinedKeys(ctx, repo)
	if err != nil {
		return nil, "", err
	}
	keep := func(e entry) bool {
		var s struct{ Name, Version string }
		return json.Unmarshal(e.Server, &s) == nil && allowed(s.Name) && !quarantined[s.Name+":"+s.Version]
	}
	budget := maxScan
	prefixes := allowPrefixes(repo)
	if prefixes == nil {
		return h.remoteScan(ctx, repo, q, q.raw.Get("search"), keep, &budget)
	}
	start, inner := 0, ""
	if q.cursor != "" {
		var ok bool
		if start, inner, ok = decodeCursor(q.cursor); !ok || start >= len(prefixes) {
			return nil, "", fmt.Errorf("cursor %q: %w", q.cursor, core.ErrInvalid)
		}
	}
	search := strings.ToLower(q.raw.Get("search"))
	match := func(e entry) bool {
		var s struct{ Name string }
		return keep(e) && json.Unmarshal(e.Server, &s) == nil && strings.Contains(strings.ToLower(s.Name), search)
	}
	out := []entry{}
	for i := start; i < len(prefixes); i++ {
		if budget <= 0 {
			return out, encodeCursor(i, inner), nil
		}
		pq := q
		pq.cursor, pq.limit = inner, q.limit-len(out)
		page, next, err := h.remoteScan(ctx, repo, pq, prefixes[i], match, &budget)
		if err != nil {
			if len(out) > 0 {
				return out, encodeCursor(i, inner), nil
			}
			return nil, "", err
		}
		out = append(out, page...)
		inner = ""
		switch {
		case next != "":
			return out, encodeCursor(i, next), nil
		case len(out) >= q.limit && i+1 < len(prefixes):
			return out, encodeCursor(i+1, ""), nil
		}
	}
	return out, "", nil
}

// remoteScan reads the registry from q.cursor with search, keeping what
// keep accepts, until the page is full, the registry has no more, or the
// request's budget of registry pages (maxScan, shared by every prefix) is
// spent.
func (h *handler) remoteScan(ctx context.Context, repo *core.Repository, q query, search string, keep func(entry) bool, budget *int) ([]entry, string, error) {
	base, err := h.remoteBase(repo)
	if err != nil {
		return nil, "", err
	}
	v := url.Values{}
	for _, k := range []string{"version", "updated_since", "include_deleted"} {
		if s := q.raw.Get(k); s != "" {
			v.Set(k, s)
		}
	}
	if search != "" {
		v.Set("search", search)
	}
	out := []entry{}
	cursor := q.cursor
	for *budget > 0 {
		*budget--
		if cursor != "" {
			v.Set("cursor", cursor)
		}
		v.Set("limit", strconv.Itoa(q.limit-len(out)))
		var page remotePage
		if err := h.remoteJSON(ctx, repo, base+"servers?"+v.Encode(), "", &page); err != nil {
			if len(out) > 0 {
				return out, cursor, nil // what was read so far; the client goes on from here
			}
			return nil, "", err
		}
		for _, e := range page.Servers {
			if keep(e) {
				out = append(out, e)
			}
		}
		cursor = page.Metadata.NextCursor
		if cursor == "" || len(out) >= q.limit {
			break
		}
	}
	return out, cursor, nil
}

// allowPrefixes are the fixed starts of a proxy's allow patterns
// ("io.github.acme/" of "io.github.acme/*"), those that start with
// another left out; nil when the proxy has no allow patterns or one has no
// prefix of three characters or more to search for.
func allowPrefixes(repo *core.Repository) []string {
	rr := repo.Config.Routing
	if rr == nil || len(rr.Allow) == 0 {
		return nil
	}
	var ps []string
	for _, p := range rr.Allow {
		if i := strings.IndexAny(p, "*?"); i >= 0 {
			p = p[:i]
		}
		if len(p) < 3 {
			return nil
		}
		ps = append(ps, p)
	}
	sort.Strings(ps)
	var out []string
	for _, p := range ps {
		if len(out) == 0 || !strings.HasPrefix(p, out[len(out)-1]) {
			out = append(out, p)
		}
	}
	return out
}

// remoteVersions lists the versions of server full in the registry.
func (h *handler) remoteVersions(ctx context.Context, repo *core.Repository, full string) ([]entry, error) {
	if err := routing.Check(ctx, repo, full); err != nil {
		return nil, err
	}
	base, err := h.remoteBase(repo)
	if err != nil {
		return nil, err
	}
	var page remotePage
	if err := h.remoteJSON(ctx, repo, base+"servers/"+url.PathEscape(full)+"/versions", full, &page); err != nil {
		return nil, err
	}
	quarantined, err := h.quarantinedKeys(ctx, repo)
	if err != nil {
		return nil, err
	}
	out := []entry{}
	for _, e := range page.Servers {
		var s struct{ Version string }
		if json.Unmarshal(e.Server, &s) == nil && !quarantined[full+":"+s.Version] {
			out = append(out, e)
		}
	}
	return out, nil
}

// quarantinedKeys are the "name:version" keys of repo's quarantined
// server versions, which lists leave out.
func (h *handler) quarantinedKeys(ctx context.Context, repo *core.Repository) (map[string]bool, error) {
	out := map[string]bool{}
	q := core.ComponentQuery{RepositoryID: repo.ID, QuarantinedOnly: true, Limit: core.MaxPageSize}
	for {
		page, err := h.Deps.Components.ListComponents(ctx, q)
		if err != nil {
			return nil, err
		}
		for _, c := range page.Items {
			out[c.Namespace+"/"+c.Name+":"+c.Version] = true
		}
		if page.NextCursor == "" {
			return out, nil
		}
		q.Cursor = page.NextCursor
	}
}

// remoteVersion returns version ver of server full, cached: each version
// is a component of the proxy, so the web UI lists what clients used.
func (h *handler) remoteVersion(ctx context.Context, repo *core.Repository, full, ver string) (entry, error) {
	ns, name, _ := splitName(full)
	base, err := h.remoteBase(repo)
	if err != nil {
		return entry{}, err
	}
	f := repokit.Fetch{
		Path:     assetPath(ns, name, ver, fileProxy),
		URL:      base + "servers/" + url.PathEscape(full) + "/versions/" + url.PathEscape(ver),
		Package:  full,
		TTL:      repokit.MetadataTTL(repo, defaultTTL),
		MaxBytes: maxRemote, Kind: core.AssetContent, ContentType: "application/json",
		Valid: func(a *core.Asset) bool { return a.Size > 0 },
	}
	if ver == "latest" {
		// "latest" moves: kept as metadata, not as a version.
		f.Path, f.Kind = "servers/"+ns+"/"+name+"/_latest/"+fileProxy, core.AssetMetadata
	} else {
		f.Describe = func(ctx context.Context, bs core.BlobStore, a *core.Asset) (*core.Component, map[string]any) {
			rc, err := bs.Get(ctx, a.BlobDigest)
			if err != nil {
				return nil, nil
			}
			defer rc.Close()
			b, _ := io.ReadAll(io.LimitReader(rc, maxRemote))
			_, _, s, err := readEntry(b)
			if err != nil || s.Name != full || s.Version != ver {
				return nil, nil
			}
			return &core.Component{Namespace: ns, Name: name, Version: ver, Attributes: attributes(s)}, nil
		}
	}
	a, err := h.ProxyGet(ctx, repo, f)
	if err != nil {
		return entry{}, err
	}
	if ver != "latest" {
		if err := h.CheckQuarantine(ctx, a); err != nil {
			return entry{}, err
		}
	}
	b, err := h.ReadAsset(ctx, repo, a, maxRemote)
	if err != nil {
		return entry{}, err
	}
	doc, meta, s, err := readEntry(b)
	if err != nil {
		return entry{}, fmt.Errorf("the registry's answer for %s %s: %s: %w", full, ver, err.Error(), core.ErrUpstream)
	}
	if s.Name != full || ver != "latest" && s.Version != ver {
		return entry{}, fmt.Errorf("the registry answered %s %s for %s %s: %w", s.Name, s.Version, full, ver, core.ErrUpstream)
	}
	if ver == "latest" {
		// Served as the version it names, which is cached and checked
		// against quarantine like any other.
		if s.Version == "latest" || strings.HasPrefix(s.Version, "_") {
			return entry{}, fmt.Errorf("the registry named %q the latest version of %s: %w", s.Version, full, core.ErrUpstream)
		}
		return h.remoteVersion(ctx, repo, full, s.Version)
	}
	return entry{Server: doc, Meta: meta}, nil
}
