package ansible

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats/internal/quarantine"
	"github.com/ismoilovdevml/hangar/internal/proxy"
	"github.com/ismoilovdevml/hangar/internal/routing"
)

// Version list paging: ansible-galaxy asks for 100 per page.
const (
	defaultLimit = 100
	maxLimit     = 100
)

const artifactContentType = "application/gzip"

// versionItem is one version of a collection's version list. Proxy
// repositories cache the remote's items in this shape.
type versionItem struct {
	Version   string `json:"version"`
	Href      string `json:"href,omitempty"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
	// RequiresAnsible is the collection's requires_ansible as published
	// (a JSON string) or null. ansible-galaxy skips the versions whose
	// range excludes the running ansible-core, so the value is passed on
	// exactly as the owner of the version states it.
	RequiresAnsible json.RawMessage `json:"requires_ansible"`
	Marks           json.RawMessage `json:"marks"`
}

// collectionParams reads {ns} and {name} from the route; anything that is
// not a valid collection name is a collection that does not exist.
func collectionParams(r *http.Request) (ns, name string, err error) {
	ns, name = chi.URLParam(r, "ns"), chi.URLParam(r, "name")
	if !ValidName(ns) || !ValidName(name) {
		return "", "", fmt.Errorf("collection %s.%s: %w", ns, name, core.ErrNotFound)
	}
	return ns, name, nil
}

// discovery answers GET on the repository root and on api/: ansible-galaxy
// reads available_versions there and joins the v3 path to the URL that
// answered.
func (h *handler) discovery(w http.ResponseWriter, r *http.Request) {
	repo := core.RepositoryFrom(r.Context())
	if _, ok := h.authorize(w, r, repo, core.ActionRead); !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	writeJSON(w, http.StatusOK, map[string]any{"available_versions": map[string]string{"v3": "v3/"}})
}

// published answers GET v3/, which galaxy servers answer with the time of
// their last change. Hangar answers the current time: the value only tells
// a client that cached the server's content to look again, and computing
// the newest version of every collection would cost a scan per request.
func (h *handler) published(w http.ResponseWriter, r *http.Request) {
	repo := core.RepositoryFrom(r.Context())
	if _, ok := h.authorize(w, r, repo, core.ActionRead); !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	writeJSON(w, http.StatusOK, map[string]string{"published": time.Now().UTC().Format(time.RFC3339Nano)})
}

// readVersions authorizes a read of a collection and returns its visible
// versions, newest first. On failure it has answered; a collection without
// versions is a 404.
func (h *handler) readVersions(w http.ResponseWriter, r *http.Request) (context.Context, *core.Repository, string, string, []versionItem, bool) {
	repo := core.RepositoryFrom(r.Context())
	ctx, ok := h.authorize(w, r, repo, core.ActionRead)
	if !ok {
		return nil, nil, "", "", nil, false
	}
	ns, name, err := collectionParams(r)
	if err != nil {
		h.writeError(w, r, err)
		return nil, nil, "", "", nil, false
	}
	ctx, tally := proxy.WithCacheTally(ctx)
	defer tally.Record(Name, r.Method)
	items, err := h.versionsOf(ctx, repo, ns, name, 0)
	if err == nil && len(items) == 0 {
		err = fmt.Errorf("collection %s: %w", FQCN(ns, name), core.ErrNotFound)
	}
	if err != nil {
		h.writeError(w, r, err)
		return nil, nil, "", "", nil, false
	}
	sort.SliceStable(items, func(i, j int) bool { return compareVersions(items[i].Version, items[j].Version) > 0 })
	return ctx, repo, ns, name, items, true
}

// collection answers GET v3/collections/{ns}/{name}/: ansible-galaxy reads
// updated_at to decide whether its cached answers are still good.
func (h *handler) collection(w http.ResponseWriter, r *http.Request, mount string) {
	_, repo, ns, name, items, ok := h.readVersions(w, r)
	if !ok {
		return
	}
	href := h.collectionHref(repo, mount, ns, name)
	var created, updated time.Time
	for _, it := range items {
		if t, err := time.Parse(time.RFC3339Nano, it.CreatedAt); err == nil && (created.IsZero() || t.Before(created)) {
			created = t
		}
		if t, err := time.Parse(time.RFC3339Nano, it.UpdatedAt); err == nil && t.After(updated) {
			updated = t
		}
	}
	if updated.Before(created) {
		updated = created
	}
	w.Header().Set("Cache-Control", "no-cache")
	writeJSON(w, http.StatusOK, map[string]any{
		"namespace":       ns,
		"name":            name,
		"href":            href,
		"versions_url":    href + "versions/",
		"highest_version": map[string]string{"href": href + "versions/" + items[0].Version + "/", "version": items[0].Version},
		"created_at":      timeString(created),
		"updated_at":      timeString(updated),
		"deprecated":      false,
	})
}

func timeString(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// versionList answers GET v3/collections/{ns}/{name}/versions/?limit=&offset=,
// newest SemVer first. Links are absolute paths: ansible-galaxy refuses
// relative ones.
func (h *handler) versionList(w http.ResponseWriter, r *http.Request, mount string) {
	_, repo, ns, name, items, ok := h.readVersions(w, r)
	if !ok {
		return
	}
	limit, offset, err := pageParams(r)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	versionsURL := h.collectionHref(repo, mount, ns, name) + "versions/"
	n := len(items)
	page := items[min(offset, n):min(offset+limit, n)]
	data := make([]versionItem, 0, len(page))
	for _, it := range page {
		it.Href = versionsURL + it.Version + "/"
		if len(it.Marks) == 0 {
			it.Marks = json.RawMessage("[]")
		}
		data = append(data, it)
	}
	link := func(off int) string {
		return versionsURL + "?limit=" + strconv.Itoa(limit) + "&offset=" + strconv.Itoa(off)
	}
	links := map[string]any{"first": link(0), "previous": nil, "next": nil, "last": link((n - 1) / limit * limit)}
	if offset > 0 {
		links["previous"] = link(max(0, min(offset, n)-limit))
	}
	if offset+limit < n {
		links["next"] = link(offset + limit)
	}
	w.Header().Set("Cache-Control", "no-cache")
	writeJSON(w, http.StatusOK, map[string]any{"meta": map[string]int{"count": n}, "links": links, "data": data})
}

func pageParams(r *http.Request) (limit, offset int, err error) {
	limit = defaultLimit
	q := r.URL.Query()
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			return 0, 0, fmt.Errorf("limit must be a positive number: %w", core.ErrInvalid)
		}
		limit = min(n, maxLimit)
	}
	if s := q.Get("offset"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			return 0, 0, fmt.Errorf("offset must be a number of at least 0: %w", core.ErrInvalid)
		}
		offset = n
	}
	return limit, offset, nil
}

// version answers GET v3/collections/{ns}/{name}/versions/{version}/: the
// document ansible-galaxy installs from (download_url, artifact.sha256,
// metadata.dependencies).
func (h *handler) version(w http.ResponseWriter, r *http.Request, mount string) {
	repo := core.RepositoryFrom(r.Context())
	ctx, ok := h.authorize(w, r, repo, core.ActionRead)
	if !ok {
		return
	}
	ns, name, err := collectionParams(r)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	version := chi.URLParam(r, "version")
	if !ValidVersion(version) {
		h.writeError(w, r, fmt.Errorf("collection %s version %q: %w", FQCN(ns, name), version, core.ErrNotFound))
		return
	}
	ctx, tally := proxy.WithCacheTally(ctx)
	defer tally.Record(Name, r.Method)
	doc, err := h.versionDoc(ctx, repo, ns, name, version, 0)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	h.rewriteDoc(doc, repo, mount, ns, name, version)
	w.Header().Set("Cache-Control", "no-cache")
	writeJSON(w, http.StatusOK, doc)
}

// rewriteDoc points a version document at repo, whichever repository it
// came from, and fills the fields ansible-galaxy requires.
func (h *handler) rewriteDoc(doc map[string]any, repo *core.Repository, mount, ns, name, version string) {
	href := h.collectionHref(repo, mount, ns, name)
	doc["version"] = version
	doc["href"] = href + "versions/" + version + "/"
	doc["name"] = name
	doc["download_url"] = h.downloadURL(repo, ns, name, version)
	nsDoc, _ := doc["namespace"].(map[string]any)
	if nsDoc == nil {
		nsDoc = map[string]any{}
	}
	nsDoc["name"] = ns
	doc["namespace"] = nsDoc
	coll, _ := doc["collection"].(map[string]any)
	if coll == nil {
		coll = map[string]any{}
	}
	coll["name"], coll["href"] = name, href
	doc["collection"] = coll
	if _, ok := doc["requires_ansible"]; !ok {
		doc["requires_ansible"] = nil
	}
	if _, ok := doc["signatures"].([]any); !ok {
		doc["signatures"] = []any{}
	}
	if _, ok := doc["marks"].([]any); !ok {
		doc["marks"] = []any{}
	}
	meta, _ := doc["metadata"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
	}
	if _, ok := meta["dependencies"].(map[string]any); !ok {
		meta["dependencies"] = map[string]any{}
	}
	doc["metadata"] = meta
}

// download answers GET download/{ns}-{name}-{version}.tar.gz, the
// download_url of every version document.
func (h *handler) download(w http.ResponseWriter, r *http.Request) {
	repo := core.RepositoryFrom(r.Context())
	ctx, ok := h.authorize(w, r, repo, core.ActionRead)
	if !ok {
		return
	}
	file := chi.URLParam(r, "file")
	ns, name, version, ok := parseArtifactFile(file)
	if !ok {
		h.writeError(w, r, fmt.Errorf("no such collection artifact %q: %w", file, core.ErrNotFound))
		return
	}
	ctx, tally := proxy.WithCacheTally(ctx)
	defer tally.Record(Name, r.Method)
	asset, owner, err := h.openArtifact(ctx, repo, ns, name, version, 0)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	if c, err := quarantine.Blocked(ctx, h.deps.Components, asset); err != nil || c != nil {
		if err == nil {
			err = fmt.Errorf("collection %s version %s is quarantined: %w", FQCN(ns, name), c.Version, core.ErrQuarantined)
		}
		h.writeError(w, r, err)
		return
	}
	bs, err := h.deps.Blobs.ForRepository(ctx, owner)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	rc, err := bs.Get(ctx, asset.BlobDigest)
	if err != nil {
		h.writeError(w, r, fmt.Errorf("blob of %s: %w", asset.Path, err))
		return
	}
	defer rc.Close()
	w.Header().Set("Content-Type", artifactContentType)
	w.Header().Set("ETag", `"`+asset.BlobDigest.Hex()+`"`)
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Header().Set("Content-Disposition", `attachment; filename="`+file+`"`)
	http.ServeContent(w, r, file, asset.CreatedAt, rc)
	if r.Method == http.MethodGet {
		h.deps.Components.RecordDownload(ctx, asset)
	}
}

// versionsOf returns the visible versions of ns.name in repo, unordered:
// from the components of a hosted repository, the remote's list for a
// proxy, the members' lists merged for a group.
func (h *handler) versionsOf(ctx context.Context, repo *core.Repository, ns, name string, depth int) ([]versionItem, error) {
	switch repo.Type {
	case core.RepoGroup:
		return h.groupVersions(ctx, repo, ns, name, depth)
	case core.RepoProxy:
		return h.proxyVersions(ctx, repo, ns, name)
	default:
		return h.hostedVersions(ctx, repo, ns, name)
	}
}

// versionDoc returns the version document of ns.name@version in repo, not
// yet pointed at the repository the client asked (see rewriteDoc).
func (h *handler) versionDoc(ctx context.Context, repo *core.Repository, ns, name, version string, depth int) (map[string]any, error) {
	switch repo.Type {
	case core.RepoGroup:
		var doc map[string]any
		err := h.firstMember(ctx, repo, depth, ns, name, func(m *core.Repository) error {
			d, err := h.versionDoc(ctx, m, ns, name, version, depth+1)
			doc = d
			return err
		})
		return doc, err
	case core.RepoProxy:
		return h.proxyVersionDoc(ctx, repo, ns, name, version)
	default:
		return h.hostedVersionDoc(ctx, repo, ns, name, version)
	}
}

// openArtifact finds the tarball of ns.name@version in repo, fetching it
// from the remote for proxies and from the members, in order, for groups.
// It returns the asset and the repository that stores it.
func (h *handler) openArtifact(ctx context.Context, repo *core.Repository, ns, name, version string, depth int) (*core.Asset, *core.Repository, error) {
	switch repo.Type {
	case core.RepoGroup:
		var (
			asset *core.Asset
			owner *core.Repository
		)
		err := h.firstMember(ctx, repo, depth, ns, name, func(m *core.Repository) error {
			a, o, err := h.openArtifact(ctx, m, ns, name, version, depth+1)
			asset, owner = a, o
			return err
		})
		return asset, owner, err
	case core.RepoProxy:
		if err := routing.Check(ctx, repo, FQCN(ns, name)); err != nil {
			return nil, nil, err
		}
		a, err := h.deps.Components.GetAsset(ctx, repo.ID, CollectionPath(ns, name, version))
		if err == nil {
			proxy.NoteCacheHit(ctx, a.Size)
			return a, repo, nil
		}
		if !errors.Is(err, core.ErrNotFound) {
			return nil, nil, err
		}
		a, err = h.cacheArtifact(ctx, repo, ns, name, version)
		proxy.NoteCacheMiss(ctx, err)
		if err != nil {
			return nil, nil, err
		}
		return a, repo, nil
	default:
		a, err := h.deps.Components.GetAsset(ctx, repo.ID, CollectionPath(ns, name, version))
		if err != nil {
			return nil, nil, fmt.Errorf("collection %s version %s: %w", FQCN(ns, name), version, err)
		}
		return a, repo, nil
	}
}

// firstMember calls fn for the members of group, in order, until one
// succeeds or fails with anything but core.ErrNotFound (a quarantined
// version is found, and refused). A member that fails otherwise does not
// hide the members after it; its error is returned when none has the item.
func (h *handler) firstMember(ctx context.Context, group *core.Repository, depth int, ns, name string, fn func(*core.Repository) error) error {
	var lastErr error
	found := false
	err := h.eachMember(ctx, group, depth, FQCN(ns, name), func(m *core.Repository) error {
		if found {
			return nil
		}
		err := fn(m)
		switch {
		case err == nil, errors.Is(err, core.ErrQuarantined):
			found = true
			return err
		case errors.Is(err, core.ErrNotFound):
		default:
			h.log.WarnContext(ctx, "group member lookup failed", "group", group.Name, "member", m.Name, "collection", FQCN(ns, name), "err", err)
			lastErr = err
		}
		return nil
	})
	switch {
	case err != nil, found:
		return err
	case lastErr != nil:
		return lastErr
	}
	return fmt.Errorf("collection %s: %w", FQCN(ns, name), core.ErrNotFound)
}

// groupVersions merges the members' version lists in order: the first
// member that has a version wins (build metadata ignored), with its
// requires_ansible.
func (h *handler) groupVersions(ctx context.Context, group *core.Repository, ns, name string, depth int) ([]versionItem, error) {
	var (
		out     []versionItem
		lastErr error
	)
	seen := map[string]bool{}
	err := h.eachMember(ctx, group, depth, FQCN(ns, name), func(m *core.Repository) error {
		items, err := h.versionsOf(ctx, m, ns, name, depth+1)
		if errors.Is(err, core.ErrNotFound) {
			return nil
		}
		if err != nil {
			h.log.WarnContext(ctx, "group member version list failed", "group", group.Name, "member", m.Name, "collection", FQCN(ns, name), "err", err)
			lastErr = err
			return nil
		}
		for _, it := range items {
			if k := withoutBuild(it.Version); !seen[k] {
				seen[k] = true
				out = append(out, it)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(out) == 0 && lastErr != nil {
		return nil, lastErr
	}
	return out, nil
}

// eachMember calls fn for every online ansible member of group, in order,
// that the group's routing rules let serve the collection fqcn. When the
// rules exclude every member the error is the *core.RoutingBlock.
func (h *handler) eachMember(ctx context.Context, group *core.Repository, depth int, fqcn string, fn func(*core.Repository) error) error {
	if depth >= maxGroupDepth {
		return fmt.Errorf("group %q nests deeper than %d levels: %w", group.Name, maxGroupDepth, core.ErrInvalid)
	}
	members, err := routing.Members(ctx, h.deps.Repos, group, fqcn)
	if err != nil {
		return err
	}
	for _, m := range members {
		if m.Format != Name || !m.Online {
			continue
		}
		if err := fn(m); err != nil {
			return err
		}
	}
	return nil
}

// importTask answers GET v3/imports/collections/{id}/, the task URL a
// publish returned. Imports are synchronous, so the task of a stored
// version is always completed; ansible-galaxy polls a 404 forever, so only
// ids Hangar never issued for this repository answer it.
func (h *handler) importTask(w http.ResponseWriter, r *http.Request, mount string) {
	repo := core.RepositoryFrom(r.Context())
	ctx, ok := h.authorize(w, r, repo, core.ActionRead)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	notFound := fmt.Errorf("import task %q: %w", id, core.ErrNotFound)
	if !core.IsUUID(id) {
		h.writeError(w, r, notFound)
		return
	}
	c, err := h.deps.Components.GetComponentByID(ctx, id)
	if err != nil {
		if errors.Is(err, core.ErrNotFound) {
			err = notFound
		}
		h.writeError(w, r, err)
		return
	}
	owner := repo
	if repo.Type == core.RepoGroup {
		if owner, err = h.writeTargetOf(ctx, repo); err != nil {
			h.writeError(w, r, err)
			return
		}
	}
	if owner == nil || c.RepositoryID != owner.ID {
		h.writeError(w, r, notFound)
		return
	}
	at := c.CreatedAt.UTC().Format(time.RFC3339Nano)
	writeJSON(w, http.StatusOK, map[string]any{
		"id":          c.ID,
		"href":        h.v3Path(repo, mount) + "imports/collections/" + c.ID + "/",
		"state":       "completed",
		"created_at":  at,
		"updated_at":  at,
		"started_at":  at,
		"finished_at": at,
		"namespace":   c.Namespace,
		"name":        c.Name,
		"version":     c.Version,
		"error":       nil,
		"messages":    []any{},
	})
}

// requestedURL is the absolute form of a link a remote returned, resolved
// against base.
func requestedURL(base *url.URL, link string) (*url.URL, error) {
	u, err := base.Parse(link)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("remote link %q: %w", link, core.ErrUpstream)
	}
	return u, nil
}
