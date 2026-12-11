package composer

import (
	"bytes"
	"context"
	"crypto/sha1" //nolint:gosec // a stand-in dist reference for archives the remote gives none
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats/internal/quarantine"
	"github.com/ismoilovdevml/hangar/internal/formats/internal/repokit"
)

// entry is one version of a package as Composer reads it, plus where its
// archive comes from.
type entry struct {
	version string
	doc     map[string]any // the version document, dist.url still unset
	path    string         // the archive's repository path
	origin  string         // a proxy's remote URL of the archive
}

// versionsOf lists name's versions in repo (tagged or dev ones) with dist
// URLs on repo, for p2/{name}.json.
func (h *handler) versionsOf(ctx context.Context, repo *core.Repository, name string, dev bool) ([]map[string]any, error) {
	entries, err := h.entries(ctx, repo, name, dev)
	if err != nil {
		return nil, err
	}
	base := h.repoURL(repo)
	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		doc := make(map[string]any, len(e.doc)+2)
		for k, v := range e.doc {
			doc[k] = v
		}
		dist, _ := doc["dist"].(map[string]any)
		d := make(map[string]any, len(dist)+1)
		for k, v := range dist {
			d[k] = v
		}
		d["url"] = base + "/" + e.path
		doc["dist"] = d
		out = append(out, doc)
	}
	return out, nil
}

// entries lists name's versions in repo: a hosted repository's uploads, a
// proxy's remote metadata, a group's members merged (first member wins per
// version). Quarantined versions are left out. ErrNotFound when no
// repository knows the package.
func (h *handler) entries(ctx context.Context, repo *core.Repository, name string, dev bool) ([]entry, error) {
	switch repo.Type {
	case core.RepoHosted:
		return h.hostedEntries(ctx, repo, name, dev)
	case core.RepoProxy:
		return h.proxyEntries(ctx, repo, name, dev)
	}
	leaves, err := h.Leaves(ctx, repo)
	if err != nil {
		return nil, err
	}
	var (
		out     []entry
		seen    = map[string]bool{}
		found   bool
		lastErr error
	)
	for _, l := range leaves {
		if !l.Allows(ctx, name) {
			continue
		}
		var es []entry
		if l.Proxy() {
			es, err = h.proxyEntries(ctx, l.Repo, name, dev)
		} else {
			es, err = h.hostedEntries(ctx, l.Repo, name, dev)
		}
		switch {
		case errors.Is(err, core.ErrNotFound), errors.Is(err, core.ErrRoutingBlocked):
			continue
		case err != nil:
			lastErr = err // a remote that is down does not hide the others
			continue
		}
		found = true
		for _, e := range es {
			if !seen[e.version] {
				seen[e.version] = true
				out = append(out, e)
			}
		}
	}
	if !found {
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, fmt.Errorf("package %s: %w", name, core.ErrNotFound)
	}
	return out, nil
}

func splitName(name string) (vendor, pkg string) {
	vendor, pkg, _ = strings.Cut(name, "/")
	return vendor, pkg
}

// hostedEntries lists the uploaded versions of name.
func (h *handler) hostedEntries(ctx context.Context, repo *core.Repository, name string, dev bool) ([]entry, error) {
	vendor, pkg := splitName(name)
	blocked, err := quarantine.Versions(ctx, h.Deps.Components, repo.ID, &vendor, pkg)
	if err != nil {
		return nil, err
	}
	var out []entry
	known := false
	cursor := ""
	for {
		page, err := h.Deps.Components.ListComponents(ctx, core.ComponentQuery{RepositoryID: repo.ID, Namespace: &vendor, Name: pkg, Limit: 500, Cursor: cursor})
		if err != nil {
			return nil, err
		}
		for _, c := range page.Items {
			known = true
			if blocked[c.Version] || devVersion(c.Version) != dev {
				continue
			}
			if e, ok := hostedEntry(name, c); ok {
				out = append(out, e)
			}
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	if !known {
		return nil, fmt.Errorf("package %s: %w", name, core.ErrNotFound)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version > out[j].version })
	return out, nil
}

// hostedEntry builds the version document of an uploaded version.
func hostedEntry(name string, c *core.Component) (entry, bool) {
	ref := repokit.AttrString(c.Attributes, attrRef)
	if ref == "" {
		return entry{}, false
	}
	doc := map[string]any{}
	if m, ok := c.Attributes[attrManifest].(map[string]any); ok {
		for k, v := range m {
			doc[k] = v
		}
	}
	typ := repokit.AttrString(c.Attributes, attrDistType)
	if typ == "" {
		typ = "zip"
	}
	doc["name"], doc["version"] = name, c.Version
	doc["dist"] = map[string]any{"type": typ, "reference": ref, "shasum": repokit.AttrString(c.Attributes, attrShasum)}
	if !c.CreatedAt.IsZero() {
		doc["time"] = c.CreatedAt.UTC().Format("2006-01-02T15:04:05-07:00")
	}
	return entry{version: c.Version, doc: doc, path: distPath(name, c.Version, hostedFile, typ)}, true
}

// proxyEntries lists name's versions from repo's remote: Composer 2
// metadata (p2/{name}.json, minified or not), cached for the metadata TTL.
func (h *handler) proxyEntries(ctx context.Context, repo *core.Repository, name string, dev bool) ([]entry, error) {
	file := "p2/" + name + ".json"
	if dev {
		file = "p2/" + name + "~dev.json"
	}
	a, err := h.ProxyGet(ctx, repo, repokit.Fetch{
		Path: file, Package: name, TTL: repokit.MetadataTTL(repo, DefaultMetadataTTL),
		ContentType: contentTypeJSON,
	})
	if err != nil {
		return nil, err
	}
	data, err := h.ReadAsset(ctx, repo, a, maxMetadataBytes)
	if err != nil {
		return nil, err
	}
	docs, err := parseMetadata(data, name)
	if err != nil {
		return nil, fmt.Errorf("%s from %s: %w: %w", file, repo.Name, err, core.ErrUpstream)
	}
	vendor, pkg := splitName(name)
	blocked, err := quarantine.Versions(ctx, h.Deps.Components, repo.ID, &vendor, pkg)
	if err != nil {
		return nil, err
	}
	out := make([]entry, 0, len(docs))
	for _, d := range docs {
		v, _ := d["version"].(string)
		if !versionRE.MatchString(v) || blocked[v] {
			continue
		}
		dist, _ := d["dist"].(map[string]any)
		origin, _ := dist["url"].(string)
		if origin == "" {
			continue // source only: nothing Hangar can cache
		}
		ref, _ := dist["reference"].(string)
		if !refRE.MatchString(ref) {
			sum := sha1.Sum([]byte(origin)) //nolint:gosec // a name, not a check
			ref = hex.EncodeToString(sum[:])
		}
		typ, _ := dist["type"].(string)
		if typ != "tar" {
			typ = "zip"
		}
		nd := make(map[string]any, len(dist))
		for k, val := range dist {
			if k != "url" && k != "mirrors" {
				nd[k] = val
			}
		}
		nd["type"], nd["reference"] = typ, ref
		d["dist"] = nd
		out = append(out, entry{version: v, doc: d, path: distPath(name, v, ref, typ), origin: origin})
	}
	return out, nil
}

// parseMetadata reads name's versions from a Composer 2 metadata document,
// expanding the minified form ("minified": "composer/2.0": each version
// lists only what changed from the one before, "__unset" removing a key).
func parseMetadata(data []byte, name string) ([]map[string]any, error) {
	var doc struct {
		Packages map[string][]map[string]any `json:"packages"`
		Minified string                      `json:"minified"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("unreadable metadata: %w", err)
	}
	list := doc.Packages[name]
	if doc.Minified == "" {
		return list, nil
	}
	if doc.Minified != "composer/2.0" {
		return nil, fmt.Errorf("unknown metadata minification %q", doc.Minified)
	}
	out := make([]map[string]any, 0, len(list))
	var prev map[string]any
	for _, v := range list {
		cur := map[string]any{}
		for k, val := range prev {
			cur[k] = val
		}
		for k, val := range v {
			if s, ok := val.(string); ok && s == "__unset" {
				delete(cur, k)
				continue
			}
			cur[k] = val
		}
		out = append(out, cur)
		prev = cur
	}
	return out, nil
}

// availablePackages lists the packages of a repository whose content is
// all its own (hosted, or a group of hosted repositories only); ok is false
// when a proxy is involved, whose packages cannot be listed.
func (h *handler) availablePackages(ctx context.Context, repo *core.Repository) ([]string, bool, error) {
	repos := []*core.Repository{repo}
	if repo.Type == core.RepoGroup {
		leaves, err := h.Leaves(ctx, repo)
		if err != nil {
			return nil, false, err
		}
		repos = repos[:0]
		for _, l := range leaves {
			repos = append(repos, l.Repo)
		}
	}
	names := map[string]bool{}
	for _, r := range repos {
		if r.Type != core.RepoHosted {
			return nil, false, nil
		}
		cursor := ""
		for {
			page, err := h.Deps.Components.ListComponents(ctx, core.ComponentQuery{RepositoryID: r.ID, Limit: 1000, Cursor: cursor})
			if err != nil {
				return nil, false, err
			}
			for _, c := range page.Items {
				names[c.Namespace+"/"+c.Name] = true
			}
			if page.NextCursor == "" || len(names) > 50000 {
				break
			}
			cursor = page.NextCursor
		}
	}
	out := make([]string, 0, len(names))
	for n := range names {
		out = append(out, n)
	}
	sort.Strings(out)
	return out, true, nil
}

// originURL is where a proxy downloads an archive from: GitHub API
// zipballs from codeload.github.com, whose downloads the API's rate limit
// for anonymous clients does not cover.
func originURL(u string) string {
	p, err := url.Parse(u)
	if err != nil || p.Host != "api.github.com" {
		return u
	}
	// /repos/{owner}/{repo}/zipball/{ref}
	parts := strings.Split(strings.Trim(p.Path, "/"), "/")
	if len(parts) == 5 && parts[0] == "repos" && (parts[3] == "zipball" || parts[3] == "tarball") {
		kind := "legacy.zip"
		if parts[3] == "tarball" {
			kind = "legacy.tar.gz"
		}
		return "https://codeload.github.com/" + parts[1] + "/" + parts[2] + "/" + kind + "/" + parts[4]
	}
	return u
}
