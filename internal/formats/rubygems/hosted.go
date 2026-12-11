package rubygems

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/ismoilovdevml/hangar/internal/archive"
	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats/internal/quarantine"
	"github.com/ismoilovdevml/hangar/internal/formats/internal/repokit"
)

// ---- push and yank ----

// push serves POST api/v1/gems: gem push sends the .gem as the body.
func (h *handler) push(w http.ResponseWriter, r *http.Request) {
	repo := core.RepositoryFrom(r.Context())
	if repo == nil {
		h.fail(w, r, fmt.Errorf("no repository: %w", core.ErrNotFound))
		return
	}
	// AuthorizeWrite reads Basic or Bearer credentials; gem push sends the
	// token alone, so authenticate first with it.
	if p, err := h.Deps.Auth.Authenticate(r.Context(), credentials(r)); err == nil {
		r = r.WithContext(core.WithPrincipal(r.Context(), p))
	}
	r, target, ok := h.authorizeWrite(w, r, repo)
	if !ok {
		return
	}
	ctx := r.Context()
	tmp, err := os.CreateTemp("", "hangar-gem-*.gem")
	if err != nil {
		h.fail(w, r, err)
		return
	}
	defer func() { _ = tmp.Close(); _ = os.Remove(tmp.Name()) }()
	sum := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, sum), archive.Limit(r.Body, maxGemBytes, "gem")); err != nil {
		h.fail(w, r, fmt.Errorf("read the gem: %w", err))
		return
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		h.fail(w, r, err)
		return
	}
	s, err := readSpec(tmp)
	if err != nil {
		h.fail(w, r, err)
		return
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
	d, n, err := bs.Put(ctx, tmp)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	checksum := hex.EncodeToString(sum.Sum(nil))
	attrs := map[string]any{
		attrDeps: s.Deps, attrRuby: s.RequiredRuby, attrRubyGems: s.RequiredGems, attrChecksum: checksum,
		attrPlatform: s.Platform, attrDevDeps: s.DevDependencies,
	}
	if len(s.Licenses) > 0 {
		attrs["license"] = s.Licenses
	}
	if s.Summary != "" {
		attrs["description"] = s.Summary
	}
	if s.Homepage != "" {
		attrs["homepage"] = s.Homepage
	}
	if len(s.Authors) > 0 {
		attrs["authors"] = s.Authors
	}
	if _, _, err := h.Deps.Components.Publish(ctx, target, core.PublishRequest{
		Component: &core.Component{Name: s.Name, Version: s.fullVersion(), Attributes: attrs},
		Assets: []*core.Asset{{Path: "gems/" + s.fileName(), Kind: core.AssetContent, BlobDigest: d, Size: n,
			ContentType: contentTypeGem, Checksums: map[string]string{"sha256": checksum}}},
	}); err != nil {
		h.fail(w, r, err)
		return
	}
	h.invalidate(target)
	w.Header().Set("Content-Type", contentTypeText)
	_, _ = fmt.Fprintf(w, "Successfully registered gem: %s (%s)\n", s.Name, s.fullVersion())
}

// authorizeWrite resolves the write target (a group's write member) and
// checks write on it, with the principal already authenticated.
func (h *handler) authorizeWrite(w http.ResponseWriter, r *http.Request, repo *core.Repository) (*http.Request, *core.Repository, bool) {
	ctx := r.Context()
	target, err := h.WriteTarget(ctx, repo)
	if err == nil && target == nil {
		err = fmt.Errorf("%s repository %s does not accept gems: %w", repo.Type, repo.Name, core.ErrInvalid)
	}
	if err != nil {
		h.fail(w, r, err)
		return r, nil, false
	}
	p := core.PrincipalFrom(ctx)
	if p.IsAnonymous() {
		h.fail(w, r, fmt.Errorf("push: %w", core.ErrUnauthenticated))
		return r, nil, false
	}
	for _, res := range []*core.Repository{target, repo} {
		if err := h.Deps.AuthZ.Authorize(ctx, p, core.ActionWrite, core.RepoResource(res.Name)); err != nil {
			h.fail(w, r, err)
			return r, nil, false
		}
	}
	return r, target, true
}

// yank serves DELETE api/v1/gems/yank: the version leaves the index and
// its gem is deleted (needs delete on the repository).
func (h *handler) yank(w http.ResponseWriter, r *http.Request) {
	repo := core.RepositoryFrom(r.Context())
	if repo == nil {
		h.fail(w, r, fmt.Errorf("no repository: %w", core.ErrNotFound))
		return
	}
	ctx := r.Context()
	p, err := h.Deps.Auth.Authenticate(ctx, credentials(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	ctx = core.WithPrincipal(ctx, p)
	r = r.WithContext(ctx)
	target, err := h.WriteTarget(ctx, repo)
	if err == nil && target == nil {
		err = fmt.Errorf("%s repository %s has no gems to yank: %w", repo.Type, repo.Name, core.ErrInvalid)
	}
	if err == nil {
		err = h.Deps.AuthZ.Authorize(ctx, p, core.ActionDelete, core.RepoResource(target.Name))
	}
	if err == nil && target != repo {
		// Through a group: delete on the group too, as a push needs write on both.
		err = h.Deps.AuthZ.Authorize(ctx, p, core.ActionDelete, core.RepoResource(repo.Name))
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	// gem yank sends the form in the body of a DELETE, which ParseForm
	// leaves alone; the query works too.
	form := r.URL.Query()
	if body, err := io.ReadAll(io.LimitReader(r.Body, 64<<10)); err == nil && len(body) > 0 {
		if f, err := url.ParseQuery(string(body)); err == nil {
			for k, v := range f {
				form[k] = v
			}
		}
	}
	name, version, platform := form.Get("gem_name"), form.Get("version"), form.Get("platform")
	if !nameRE.MatchString(name) || !versionRE.MatchString(version) || (platform != "" && !platformRE.MatchString(platform)) {
		h.fail(w, r, fmt.Errorf("yank needs gem_name and version: %w", core.ErrInvalid))
		return
	}
	full := (&spec{Version: version, Platform: platform}).fullVersion()
	c, err := h.Deps.Components.GetComponent(ctx, target.ID, "", name, full)
	if err == nil {
		err = h.Deps.Components.DeleteComponent(ctx, target, c.ID)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.invalidate(target)
	w.Header().Set("Content-Type", contentTypeText)
	// text/plain, and name and full matched nameRE and versionRE above.
	_, _ = fmt.Fprintf(w, "Successfully deleted gem: %s (%s)\n", name, full) //nolint:gosec // see above
}

// ---- hosted index ----

// releasesOf lists the releases of a hosted repository by gem name, in
// version order, leaving quarantined versions out; name "" lists all.
func (h *handler) releasesOf(ctx context.Context, repo *core.Repository, name string) (map[string][]release, error) {
	blocked, err := quarantine.Components(ctx, h.Deps.Components, repo.ID)
	if err != nil {
		return nil, err
	}
	out := map[string][]release{}
	cursor := ""
	for {
		page, err := h.Deps.Components.ListComponents(ctx, core.ComponentQuery{RepositoryID: repo.ID, Name: name, Limit: 1000, Cursor: cursor})
		if err != nil {
			return nil, err
		}
		for _, c := range page.Items {
			if blocked[c.ID] != nil {
				continue
			}
			rel := release{Full: c.Version, Checksum: repokit.AttrString(c.Attributes, attrChecksum),
				Ruby: repokit.StringList(c.Attributes[attrRuby]), RubyGems: repokit.StringList(c.Attributes[attrRubyGems])}
			if rel.Checksum == "" {
				continue
			}
			if deps, ok := c.Attributes[attrDeps].([]any); ok {
				for _, d := range deps {
					m, _ := d.(map[string]any)
					dn, _ := m["name"].(string)
					if dn != "" {
						rel.Deps = append(rel.Deps, dependency{Name: dn, Requirements: repokit.StringList(m["requirements"])})
					}
				}
			} else if deps, ok := c.Attributes[attrDeps].([]dependency); ok {
				rel.Deps = deps
			}
			out[c.Name] = append(out[c.Name], rel)
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	for n := range out {
		sort.SliceStable(out[n], func(i, j int) bool { return versionLess(out[n][i].Full, out[n][j].Full) })
	}
	return out, nil
}

// versionLess orders versions numerically segment by segment.
func versionLess(a, b string) bool {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) && i < len(bs); i++ {
		if as[i] == bs[i] {
			continue
		}
		var ai, bi int
		_, ea := fmt.Sscan(as[i], &ai)
		_, eb := fmt.Sscan(bs[i], &bi)
		if ea == nil && eb == nil && ai != bi {
			return ai < bi
		}
		return as[i] < bs[i]
	}
	return len(as) < len(bs)
}

func (h *handler) hostedVersions(ctx context.Context, repo *core.Repository) ([]byte, error) {
	rels, err := h.releasesOf(ctx, repo, "")
	if err != nil {
		return nil, err
	}
	lines := make([]versionsLine, 0, len(rels))
	for name, rs := range rels {
		l := versionsLine{Name: name, MD5: infoMD5(infoFile(rs))}
		for _, r := range rs {
			l.Versions = append(l.Versions, r.Full)
		}
		lines = append(lines, l)
	}
	return versionsFile(h.created(repo), lines), nil
}

// created is the versions file's created_at: when the repository was made.
func (h *handler) created(repo *core.Repository) time.Time {
	if !repo.CreatedAt.IsZero() {
		return repo.CreatedAt
	}
	return time.Unix(0, 0)
}

// namesOf lists the gems of a hosted repository or a group's members.
func (h *handler) namesOf(ctx context.Context, repo *core.Repository) ([]string, error) {
	repos := []*core.Repository{repo}
	if repo.Type == core.RepoGroup {
		leaves, err := h.Leaves(ctx, repo)
		if err != nil {
			return nil, err
		}
		repos = repos[:0]
		for _, l := range leaves {
			repos = append(repos, l.Repo)
		}
	}
	seen := map[string]bool{}
	for _, r := range repos {
		if r.Type == core.RepoProxy {
			a, err := h.ProxyGet(ctx, r, repokit.Fetch{Path: "names", TTL: repokit.MetadataTTL(r, DefaultMetadataTTL), ContentType: contentTypeText})
			if err != nil {
				continue // a remote that is down does not hide the others
			}
			data, err := h.ReadAsset(ctx, r, a, maxIndexBytes)
			if err != nil {
				continue
			}
			for _, l := range strings.Split(string(data), "\n") {
				if l != "" && l != "---" {
					seen[l] = true
				}
			}
			continue
		}
		rels, err := h.releasesOf(ctx, r, "")
		if err != nil {
			return nil, err
		}
		for n := range rels {
			seen[n] = true
		}
	}
	out := make([]string, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	return out, nil
}

// infoOf is the info file of name in a hosted repository or a group.
func (h *handler) infoOf(ctx context.Context, repo *core.Repository, name string) ([]byte, error) {
	if repo.Type == core.RepoHosted {
		rels, err := h.releasesOf(ctx, repo, name)
		if err != nil {
			return nil, err
		}
		if len(rels[name]) == 0 {
			return nil, fmt.Errorf("no gem %s: %w", name, core.ErrNotFound)
		}
		return infoFile(rels[name]), nil
	}
	data, _, err := h.groupInfo(ctx, repo, name)
	return data, err
}

// ---- groups ----

// groupInfo merges the info files of name in a group's members, the first
// member winning per version. A gem only one member has is that member's
// file unchanged (so a proxy's stays byte for byte what its versions line
// names). It reports whether more than one member had it.
func (h *handler) groupInfo(ctx context.Context, repo *core.Repository, name string) ([]byte, bool, error) {
	leaves, err := h.Leaves(ctx, repo)
	if err != nil {
		return nil, false, err
	}
	var (
		files   [][]byte
		lastErr error
	)
	for _, l := range leaves {
		if !l.Allows(ctx, name) {
			continue
		}
		var data []byte
		if l.Proxy() {
			data, err = h.proxyInfo(ctx, l.Repo, name)
		} else {
			data, err = h.infoOf(ctx, l.Repo, name)
		}
		switch {
		case errors.Is(err, core.ErrNotFound), errors.Is(err, core.ErrRoutingBlocked):
			continue
		case err != nil:
			lastErr = err
			continue
		}
		files = append(files, data)
	}
	switch len(files) {
	case 0:
		if lastErr != nil {
			return nil, false, lastErr
		}
		return nil, false, fmt.Errorf("no gem %s: %w", name, core.ErrNotFound)
	case 1:
		return files[0], false, nil
	}
	var b bytes.Buffer
	b.WriteString("---\n")
	seen := map[string]bool{}
	for _, f := range files {
		for _, l := range parseInfo(f) {
			if !seen[l.Full] {
				seen[l.Full] = true
				b.WriteString(l.Text)
				b.WriteByte('\n')
			}
		}
	}
	return b.Bytes(), true, nil
}

// groupVersions is the versions file of a group: the first proxy member's
// file as the remote wrote it, with a line added for every gem of the
// hosted members (giving the merged info file's MD5 when the proxy has the
// gem too). Without a proxy member, the hosted members' gems.
func (h *handler) groupVersions(ctx context.Context, repo *core.Repository) ([]byte, error) {
	leaves, err := h.Leaves(ctx, repo)
	if err != nil {
		return nil, err
	}
	var (
		upstream []byte
		hosted   = map[string][]release{}
	)
	for _, l := range leaves {
		if l.Proxy() {
			if upstream != nil {
				continue // one remote's index: the first proxy member's
			}
			a, err := h.ProxyGet(ctx, l.Repo, repokit.Fetch{Path: "versions", TTL: repokit.MetadataTTL(l.Repo, DefaultMetadataTTL), ContentType: contentTypeText})
			if err != nil {
				return nil, err
			}
			if upstream, err = h.ReadAsset(ctx, l.Repo, a, maxIndexBytes); err != nil {
				return nil, err
			}
			continue
		}
		rels, err := h.releasesOf(ctx, l.Repo, "")
		if err != nil {
			return nil, err
		}
		for n, rs := range rels {
			if _, ok := hosted[n]; !ok && l.Allows(ctx, n) {
				hosted[n] = rs
			}
		}
	}
	if upstream == nil {
		lines := make([]versionsLine, 0, len(hosted))
		for n, rs := range hosted {
			l := versionsLine{Name: n, MD5: infoMD5(infoFile(rs))}
			for _, r := range rs {
				l.Versions = append(l.Versions, r.Full)
			}
			lines = append(lines, l)
		}
		return versionsFile(h.created(repo), lines), nil
	}
	var b bytes.Buffer
	b.Write(upstream)
	if len(upstream) > 0 && upstream[len(upstream)-1] != '\n' {
		b.WriteByte('\n')
	}
	names := make([]string, 0, len(hosted))
	for n := range hosted {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		// The MD5 of the info file this group serves for n: the hosted
		// releases, merged with the remote's when it has the gem too.
		info, _, err := h.groupInfo(ctx, repo, n)
		if err != nil {
			return nil, err
		}
		md5 := infoMD5(info)
		vs := make([]string, 0, len(hosted[n]))
		for _, r := range hosted[n] {
			vs = append(vs, r.Full)
		}
		fmt.Fprintf(&b, "%s %s %s\n", n, strings.Join(vs, ","), md5)
	}
	return b.Bytes(), nil
}

// invalidate is called after a hosted repository changed; generated files
// are built per request, so there is nothing to drop.
func (h *handler) invalidate(*core.Repository) {}
