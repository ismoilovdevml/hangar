package pypi

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/proxy"
)

// The JSON API (pypi.org's /pypi/{project}/json and
// /pypi/{project}/{version}/json), which Poetry, Renovate, Dependabot and
// pip-audit read for releases, files and dependencies. It is built from the
// same files as the Simple API page, so hosted, proxy and group repositories
// answer alike; the info block comes from the release's core metadata
// (PEP 658 METADATA of a wheel), or from the upload form of a hosted release
// that has none. vulnerabilities is always empty: findings are in Hangar's
// own API.

// jsonInfo is the info block. Fields the metadata does not have are null,
// as on pypi.org.
type jsonInfo struct {
	Author                 *string           `json:"author"`
	AuthorEmail            *string           `json:"author_email"`
	Classifiers            []string          `json:"classifiers"`
	Description            *string           `json:"description"`
	DescriptionContentType *string           `json:"description_content_type"`
	HomePage               *string           `json:"home_page"`
	Keywords               *string           `json:"keywords"`
	License                *string           `json:"license"`
	LicenseExpression      *string           `json:"license_expression"`
	Maintainer             *string           `json:"maintainer"`
	MaintainerEmail        *string           `json:"maintainer_email"`
	Name                   string            `json:"name"`
	PackageURL             string            `json:"package_url"`
	ProjectURL             string            `json:"project_url"`
	ProjectURLs            map[string]string `json:"project_urls"`
	ProvidesExtra          []string          `json:"provides_extra"`
	ReleaseURL             string            `json:"release_url"`
	RequiresDist           []string          `json:"requires_dist"`
	RequiresPython         *string           `json:"requires_python"`
	Summary                *string           `json:"summary"`
	Version                string            `json:"version"`
	Yanked                 bool              `json:"yanked"`
	YankedReason           *string           `json:"yanked_reason"`
}

// jsonRelease is one file of a release.
type jsonRelease struct {
	CommentText       string            `json:"comment_text"`
	Digests           map[string]string `json:"digests"`
	Downloads         int               `json:"downloads"`
	Filename          string            `json:"filename"`
	HasSig            bool              `json:"has_sig"`
	MD5Digest         string            `json:"md5_digest"`
	PackageType       string            `json:"packagetype"`
	PythonVersion     string            `json:"python_version"`
	RequiresPython    *string           `json:"requires_python"`
	Size              int64             `json:"size"`
	UploadTime        string            `json:"upload_time,omitempty"`
	UploadTimeISO8601 string            `json:"upload_time_iso_8601,omitempty"`
	URL               string            `json:"url"`
	Yanked            bool              `json:"yanked"`
	YankedReason      *string           `json:"yanked_reason"`
}

type jsonDocument struct {
	Info            jsonInfo                 `json:"info"`
	LastSerial      int                      `json:"last_serial"`
	Releases        map[string][]jsonRelease `json:"releases,omitempty"`
	URLs            []jsonRelease            `json:"urls"`
	Vulnerabilities []any                    `json:"vulnerabilities"`
}

// serveJSON answers GET pypi/{project}/json and pypi/{project}/{version}/json.
func (h *handler) serveJSON(w http.ResponseWriter, r *http.Request) {
	repo := core.RepositoryFrom(r.Context())
	ctx, ok := h.authorize(w, r, repo, core.ActionRead)
	if !ok {
		return
	}
	raw, err := url.PathUnescape(chi.URLParam(r, "project"))
	if err != nil || !ValidProjectName(raw) {
		writeJSONError(w, http.StatusNotFound, "Not Found")
		return
	}
	version, err := url.PathUnescape(chi.URLParam(r, "version"))
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "Not Found")
		return
	}
	name := Normalize(raw)
	if name != raw {
		target := h.repoURL(repo) + "pypi/" + name + "/"
		if version != "" {
			target += url.PathEscape(version) + "/"
		}
		http.Redirect(w, r, target+"json", http.StatusMovedPermanently) //nolint:gosec // BaseURL + validated, normalised project name
		return
	}
	ctx, tally := proxy.WithCacheTally(ctx)
	defer tally.Record(Name, r.Method)
	p, err := h.projectFiles(ctx, repo, name, 0)
	if err != nil {
		if errors.Is(err, core.ErrNotFound) {
			writeJSONError(w, http.StatusNotFound, "Not Found")
			return
		}
		h.writeError(w, r, err)
		return
	}
	releases := map[string][]distFile{}
	var order []string
	for _, f := range p.Files {
		if f.Version == "" {
			continue
		}
		if _, ok := releases[f.Version]; !ok {
			order = append(order, f.Version)
		}
		releases[f.Version] = append(releases[f.Version], f)
	}
	if len(order) == 0 {
		writeJSONError(w, http.StatusNotFound, "Not Found")
		return
	}
	if version == "" {
		version = latestVersion(order, releases)
	} else if v, ok := findVersion(order, version); ok {
		version = v
	} else {
		writeJSONError(w, http.StatusNotFound, "Not Found")
		return
	}
	base := h.repoURL(repo)
	files := releases[version]
	meta := h.releaseMetadata(ctx, repo, name, files)
	doc := jsonDocument{
		Info:            infoFrom(meta, name, version, files, base),
		URLs:            make([]jsonRelease, 0, len(files)),
		Vulnerabilities: []any{},
	}
	for _, f := range files {
		doc.URLs = append(doc.URLs, releaseFile(f, base))
	}
	if chi.URLParam(r, "version") == "" {
		doc.Releases = make(map[string][]jsonRelease, len(order))
		for _, v := range order {
			out := make([]jsonRelease, 0, len(releases[v]))
			for _, f := range releases[v] {
				out = append(out, releaseFile(f, base))
			}
			doc.Releases[v] = out
		}
	}
	writePage(w, r, "application/json", encodeJSON(doc))
}

func writeJSONError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, "{\"message\": %q}\n", message)
}

// findVersion matches a requested version against the release versions as
// PEP 440 versions (1.0 is 1.0.0), as pypi.org does.
func findVersion(order []string, want string) (string, bool) {
	for _, v := range order {
		if v == want {
			return v, true
		}
	}
	for _, v := range order {
		if sameVersion(v, want) {
			return v, true
		}
	}
	return "", false
}

// latestVersion is the release pypi.org shows: the highest final release
// that is not wholly yanked, else the highest pre-release that is not, else
// the highest release.
func latestVersion(order []string, releases map[string][]distFile) string {
	yanked := func(v string) bool {
		for _, f := range releases[v] {
			if !f.Yanked {
				return false
			}
		}
		return true
	}
	pick := func(ok func(string) bool) string {
		best := ""
		for _, v := range order {
			if ok(v) && (best == "" || comparePEP440(v, best) > 0) {
				best = v
			}
		}
		return best
	}
	if v := pick(func(v string) bool { return !yanked(v) && !isPrerelease(v) }); v != "" {
		return v
	}
	if v := pick(func(v string) bool { return !yanked(v) }); v != "" {
		return v
	}
	return pick(func(string) bool { return true })
}

// coreMetadata is a release's core metadata, keyed by canonical header name
// ("Requires-Dist", "Home-Page"); Description is the body when the header is
// absent (metadata 2.1 and later).
type coreMetadata map[string][]string

func (m coreMetadata) one(key string) *string {
	if vs := m[key]; len(vs) > 0 && strings.TrimSpace(vs[0]) != "" && vs[0] != "UNKNOWN" {
		v := vs[0]
		return &v
	}
	return nil
}

// releaseMetadata reads the core metadata of a release: the METADATA of
// its first wheel that has one, else the upload form a hosted release kept.
// A release without either gets an empty info block, not an error: the
// files are still listed.
func (h *handler) releaseMetadata(ctx context.Context, repo *core.Repository, name string, files []distFile) coreMetadata {
	for _, f := range files {
		if !f.HasMetadata {
			continue
		}
		m, err := h.readMetadataFile(ctx, repo, name, f.Filename+metadataSuffix)
		if err == nil {
			return m
		}
		h.log.WarnContext(ctx, "pypi json: core metadata unreadable", "repo", repo.Name, "file", f.Filename, "err", err)
	}
	for _, f := range files {
		a, _, err := h.openFile(ctx, repo, name, f.Filename, 0)
		if err != nil || a.ComponentID == "" {
			continue
		}
		c, err := h.deps.Components.GetComponentByID(ctx, a.ComponentID)
		if err != nil {
			continue
		}
		if m := formMetadata(c.Attributes); len(m) > 0 {
			return m
		}
	}
	return coreMetadata{}
}

func (h *handler) readMetadataFile(ctx context.Context, repo *core.Repository, name, filename string) (coreMetadata, error) {
	a, owner, err := h.openFile(ctx, repo, name, filename, 0)
	if err != nil {
		return nil, err
	}
	bs, err := h.deps.Blobs.ForRepository(ctx, owner)
	if err != nil {
		return nil, err
	}
	rc, err := bs.Get(ctx, a.BlobDigest)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return parseCoreMetadata(io.LimitReader(rc, maxMetadataBytes))
}

// parseCoreMetadata reads a METADATA / PKG-INFO document: RFC 822 style
// headers, then the description as the body.
func parseCoreMetadata(r io.Reader) (coreMetadata, error) {
	br := bufio.NewReader(r)
	hdr, err := textproto.NewReader(br).ReadMIMEHeader()
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("core metadata: %w", err)
	}
	m := coreMetadata(hdr)
	if len(m["Description"]) == 0 {
		if body, _ := io.ReadAll(io.LimitReader(br, maxDescriptionLen)); len(strings.TrimSpace(string(body))) > 0 {
			m["Description"] = []string{string(body)}
		}
	}
	return m, nil
}

// formMetadata maps the upload form fields a hosted release kept
// (component attribute "metadata", keys like requires_dist) to core
// metadata header names.
func formMetadata(attrs map[string]any) coreMetadata {
	form, _ := attrs["metadata"].(map[string]any)
	out := coreMetadata{}
	for k, v := range form {
		key := textproto.CanonicalMIMEHeaderKey(strings.ReplaceAll(k, "_", "-"))
		switch k {
		case "classifiers":
			key = "Classifier"
		case "project_urls":
			key = "Project-Url"
		case "home_page":
			key = "Home-Page"
		}
		switch t := v.(type) {
		case string:
			out[key] = []string{t}
		case []any:
			for _, e := range t {
				if s, ok := e.(string); ok {
					out[key] = append(out[key], s)
				}
			}
		case []string:
			out[key] = append(out[key], t...)
		}
	}
	return out
}

func infoFrom(m coreMetadata, name, version string, files []distFile, base string) jsonInfo {
	info := jsonInfo{
		Author: m.one("Author"), AuthorEmail: m.one("Author-Email"),
		Classifiers: nonNil(m["Classifier"]), Description: m.one("Description"),
		DescriptionContentType: m.one("Description-Content-Type"), HomePage: m.one("Home-Page"),
		Keywords: m.one("Keywords"), License: m.one("License"), LicenseExpression: m.one("License-Expression"),
		Maintainer: m.one("Maintainer"), MaintainerEmail: m.one("Maintainer-Email"),
		Name: name, PackageURL: base + "pypi/" + name + "/", ProjectURL: base + "pypi/" + name + "/",
		ProvidesExtra: m["Provides-Extra"], ReleaseURL: base + "pypi/" + name + "/" + version + "/",
		RequiresDist: m["Requires-Dist"], RequiresPython: m.one("Requires-Python"),
		Summary: m.one("Summary"), Version: version,
	}
	if v := m.one("Name"); v != nil {
		info.Name = *v // the project's own spelling
	}
	for _, u := range m["Project-Url"] {
		label, link, ok := strings.Cut(u, ",")
		if ok && strings.TrimSpace(label) != "" {
			if info.ProjectURLs == nil {
				info.ProjectURLs = map[string]string{}
			}
			info.ProjectURLs[strings.TrimSpace(label)] = strings.TrimSpace(link)
		}
	}
	if info.RequiresPython == nil {
		for _, f := range files {
			if f.RequiresPython != "" {
				v := f.RequiresPython
				info.RequiresPython = &v
				break
			}
		}
	}
	info.Yanked = len(files) > 0
	for _, f := range files {
		if !f.Yanked {
			info.Yanked = false
			break
		}
		if f.YankedReason != "" {
			r := f.YankedReason
			info.YankedReason = &r
		}
	}
	if !info.Yanked {
		info.YankedReason = nil
	}
	return info
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func releaseFile(f distFile, base string) jsonRelease {
	out := jsonRelease{
		Digests: map[string]string{}, Downloads: -1, Filename: f.Filename,
		Size: f.Size, URL: fileURL(base, f), Yanked: f.Yanked,
	}
	for k, v := range f.Hashes {
		switch k {
		case "sha256":
			out.Digests["sha256"] = v
		case "md5":
			out.Digests["md5"] = v
			out.MD5Digest = v
		case "blake2b_256":
			out.Digests["blake2b_256"] = v
		}
	}
	if f.RequiresPython != "" {
		v := f.RequiresPython
		out.RequiresPython = &v
	}
	if f.Yanked && f.YankedReason != "" {
		v := f.YankedReason
		out.YankedReason = &v
	}
	if !f.UploadTime.IsZero() {
		t := f.UploadTime.UTC()
		out.UploadTime = t.Format("2006-01-02T15:04:05")
		out.UploadTimeISO8601 = t.Format("2006-01-02T15:04:05.000000Z")
	}
	out.PackageType, out.PythonVersion = packageType(f.Filename)
	return out
}

// packageType derives packagetype and python_version from a file name, as
// pypi.org reports them: wheels carry their Python tag, sdists "source".
func packageType(filename string) (string, string) {
	lower := strings.ToLower(filename)
	switch {
	case strings.HasSuffix(lower, ".whl"):
		parts := strings.Split(strings.TrimSuffix(filename, filename[len(filename)-4:]), "-")
		if len(parts) >= 5 {
			return "bdist_wheel", parts[len(parts)-3]
		}
		return "bdist_wheel", ""
	case strings.HasSuffix(lower, ".egg"):
		return "bdist_egg", ""
	default:
		return "sdist", "source"
	}
}

// pep440Key orders PEP 440 versions as packaging does: epoch, release
// (trailing zeros ignored), then a dev release of a final before its
// pre-releases, pre-releases (a < b < rc) before the final, post releases
// after it, and dev releases before the release they lead to.
type pep440Key struct {
	epoch   int
	release []int
	pre     [2]int // label rank (a=0, b=1, rc=2; -1 none-with-dev, 3 none), number
	post    int    // -1 when none
	dev     int    // max int when none
	valid   bool
}

func parsePEP440(v string) pep440Key {
	m := pep440RE.FindStringSubmatch(v)
	if m == nil {
		return pep440Key{}
	}
	atoi := func(s string) int {
		n, _ := strconv.Atoi(s)
		return n
	}
	k := pep440Key{epoch: atoi(m[1]), post: -1, dev: int(^uint(0) >> 1), valid: true}
	for _, p := range strings.Split(m[2], ".") {
		k.release = append(k.release, atoi(p))
	}
	for len(k.release) > 1 && k.release[len(k.release)-1] == 0 {
		k.release = k.release[:len(k.release)-1]
	}
	switch strings.ToLower(m[3]) {
	case "":
		k.pre = [2]int{3, 0}
	case "a", "alpha":
		k.pre = [2]int{0, atoi(m[4])}
	case "b", "beta":
		k.pre = [2]int{1, atoi(m[4])}
	default:
		k.pre = [2]int{2, atoi(m[4])}
	}
	switch {
	case m[5] != "":
		k.post = atoi(m[5])
	case m[6] != "":
		k.post = atoi(m[7])
	}
	if m[8] != "" {
		k.dev = atoi(m[9])
		if m[3] == "" && k.post < 0 {
			k.pre = [2]int{-1, 0}
		}
	}
	return k
}

// comparePEP440 returns -1, 0 or +1. Versions that are not PEP 440 sort
// before those that are, and among themselves by string.
func comparePEP440(a, b string) int {
	ka, kb := parsePEP440(a), parsePEP440(b)
	switch {
	case !ka.valid && !kb.valid:
		return strings.Compare(a, b)
	case !ka.valid:
		return -1
	case !kb.valid:
		return 1
	}
	if c := cmpInt(ka.epoch, kb.epoch); c != 0 {
		return c
	}
	for i := 0; i < len(ka.release) || i < len(kb.release); i++ {
		var x, y int
		if i < len(ka.release) {
			x = ka.release[i]
		}
		if i < len(kb.release) {
			y = kb.release[i]
		}
		if c := cmpInt(x, y); c != 0 {
			return c
		}
	}
	for _, c := range []int{cmpInt(ka.pre[0], kb.pre[0]), cmpInt(ka.pre[1], kb.pre[1]), cmpInt(ka.post, kb.post), cmpInt(ka.dev, kb.dev)} {
		if c != 0 {
			return c
		}
	}
	return 0
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// isPrerelease reports a pre-release or development release.
func isPrerelease(v string) bool {
	m := pep440RE.FindStringSubmatch(v)
	return m != nil && (m[3] != "" || m[8] != "")
}
