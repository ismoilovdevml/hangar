// Package migrate plans a move from another repository manager to Hangar:
// it reads the source's repositories and writes the Hangar repositories
// that replace them, as Config-as-Code documents for hangar apply, and the
// import tasks that copy the hosted content (internal/tasks/importer).
package migrate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Repository is one Hangar repository the plan creates.
type Repository struct {
	Name   string
	Source string // the source repository's name
	URL    string // the source repository's client URL (imports read it)
	Format string
	Type   string // hosted, proxy, group
	Spec   map[string]any
	// Import is added to the config of the repository's import task (a
	// package filter and strip_prefix for a registry project).
	Import map[string]any
	// TokenAuth: the source takes its credentials as a bearer token only
	// (GitLab's npm registry), so the task asks for a token, not a user
	// name and password.
	TokenAuth bool
}

// Skipped is a source repository the plan leaves out.
type Skipped struct {
	Name, Format, Reason string
}

// Plan is the outcome of reading a source.
type Plan struct {
	Source string
	// Kind is the source product: nexus, artifactory, harbor or gitlab.
	Kind         string
	Repositories []Repository
	Skipped      []Skipped
}

// nexusFormats maps Nexus Repository 3 formats to Hangar's.
var nexusFormats = map[string]string{
	"maven2": "maven", "npm": "npm", "pypi": "pypi", "nuget": "nuget", "docker": "docker", "helm": "helm",
	"go": "go", "cargo": "cargo", "apt": "apt", "yum": "rpm", "raw": "raw", "composer": "composer",
	"rubygems": "rubygems", "conda": "conda", "r": "cran", "terraform": "terraform", "huggingface": "huggingface", "ansible": "ansible",
}

// importable are the formats the import task copies (internal/tasks/importer).
var importable = map[string]bool{"apt": true, "cargo": true, "docker": true, "go": true, "helm": true, "maven": true,
	"npm": true, "nuget": true, "pypi": true, "raw": true, "rpm": true}

// noGroups are the formats without group repositories in Hangar.
var noGroups = map[string]bool{"conda": true, "cran": true, "huggingface": true}

// nexusRepo is one entry of GET /service/rest/v1/repositorySettings (or,
// on older servers, /service/rest/v1/repositories, which has no settings).
type nexusRepo struct {
	Name    string `json:"name"`
	Format  string `json:"format"`
	Type    string `json:"type"`
	URL     string `json:"url"`
	Online  *bool  `json:"online"`
	Storage *struct {
		WritePolicy string `json:"writePolicy"`
	} `json:"storage"`
	Proxy *struct {
		RemoteURL      string `json:"remoteUrl"`
		MetadataMaxAge int    `json:"metadataMaxAge"` // minutes
		ContentMaxAge  int    `json:"contentMaxAge"`  // minutes, -1 = forever
	} `json:"proxy"`
	Group *struct {
		MemberNames []string `json:"memberNames"`
		WriteMember string   `json:"writableMember"`
	} `json:"group"`
	Maven *struct {
		VersionPolicy string `json:"versionPolicy"`
		LayoutPolicy  string `json:"layoutPolicy"`
	} `json:"maven"`
	HTTPClient *struct {
		Authentication *struct {
			Type string `json:"type"`
		} `json:"authentication"`
	} `json:"httpClient"`
}

// Client reads a source over HTTP.
type Client struct {
	BaseURL            string
	Username, Password string
	HTTP               *http.Client
}

func (c *Client) get(ctx context.Context, path string, out any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.BaseURL, "/")+path, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/json")
	switch {
	case c.Username != "":
		req.SetBasicAuth(c.Username, c.Password)
	case c.Password != "":
		// A password without a user name is an access token (Artifactory,
		// Harbor robot secrets go with their name).
		req.Header.Set("Authorization", "Bearer "+c.Password)
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: time.Minute, CheckRedirect: sameHost}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return resp.StatusCode, fmt.Errorf("GET %s: HTTP %d", path, resp.StatusCode)
	}
	return resp.StatusCode, json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(out)
}

// Nexus reads the repositories of a Nexus Repository 3 server and plans
// their Hangar counterparts.
func Nexus(ctx context.Context, c *Client) (*Plan, error) {
	stripURLCredentials(c)
	var repos []nexusRepo
	code, err := c.get(ctx, "/service/rest/v1/repositorySettings", &repos)
	if code == http.StatusNotFound || code == http.StatusMethodNotAllowed {
		// Before Nexus 3.27: names, formats, types and URLs only.
		_, err = c.get(ctx, "/service/rest/v1/repositories", &repos)
	}
	if err != nil {
		if code == http.StatusUnauthorized || code == http.StatusForbidden {
			return nil, fmt.Errorf("%w (give a user that may read the repository settings: nx-repository-admin-*-*-read)", err)
		}
		return nil, err
	}
	return planNexus(c.BaseURL, repos), nil
}

var invalidName = regexp.MustCompile(`[^a-z0-9]+`)

// hangarName turns a source repository name into a valid Hangar name.
func hangarName(s string) string {
	n := strings.Trim(invalidName.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(n) < 2 {
		n = "repo-" + n
	}
	if len(n) > 63 {
		n = strings.TrimRight(n[:63], "-")
	}
	return n
}

// uniqueName is hangarName(s), with -2, -3 ... when used has it already,
// within the 63 characters a name may have; it records the name in used.
func uniqueName(s string, used map[string]bool) string {
	n := hangarName(s)
	for i := 2; used[n]; i++ {
		suffix := fmt.Sprintf("-%d", i)
		base := hangarName(s)
		if len(base)+len(suffix) > 63 {
			base = strings.TrimRight(base[:63-len(suffix)], "-")
		}
		n = base + suffix
	}
	used[n] = true
	return n
}

func planNexus(base string, repos []nexusRepo) *Plan {
	p := &Plan{Source: base, Kind: "nexus"}
	names := map[string]string{} // source name -> hangar name
	sort.Slice(repos, func(i, j int) bool { return repos[i].Name < repos[j].Name })
	used := map[string]bool{}
	for _, r := range repos {
		_, ok := nexusFormats[r.Format]
		if !ok {
			p.Skipped = append(p.Skipped, Skipped{Name: r.Name, Format: r.Format, Reason: "Hangar has no " + r.Format + " format"})
			continue
		}
		names[r.Name] = uniqueName(r.Name, used)
	}
	// Repositories that will be skipped are no group's members: proxies
	// without a remote URL, then groups left without members (nested
	// groups too, until nothing changes).
	for _, r := range repos {
		if _, ok := names[r.Name]; !ok {
			continue
		}
		switch {
		case r.Type == "proxy" && (r.Proxy == nil || r.Proxy.RemoteURL == ""),
			r.Type != "hosted" && r.Type != "proxy" && r.Type != "group",
			r.Type == "group" && noGroups[nexusFormats[r.Format]]:
			delete(names, r.Name)
		}
	}
	for changed := true; changed; {
		changed = false
		for _, r := range repos {
			if _, ok := names[r.Name]; !ok || r.Type != "group" {
				continue
			}
			alive := false
			if r.Group != nil {
				for _, m := range r.Group.MemberNames {
					if _, ok := names[m]; ok {
						alive = true
						break
					}
				}
			}
			if !alive {
				delete(names, r.Name)
				changed = true
			}
		}
	}
	for _, r := range repos {
		n, ok := names[r.Name]
		if !ok {
			if _, known := nexusFormats[r.Format]; !known {
				continue // reported above
			}
			switch r.Type {
			case "proxy":
				p.Skipped = append(p.Skipped, Skipped{Name: r.Name, Format: r.Format, Reason: "the source lists no remote URL (Nexus before 3.27 has no repository settings API)"})
			case "group":
				reason := "none of its members moves to Hangar"
				if noGroups[nexusFormats[r.Format]] {
					reason = "Hangar has no " + nexusFormats[r.Format] + " groups; clients list the channels or repositories themselves"
				}
				p.Skipped = append(p.Skipped, Skipped{Name: r.Name, Format: r.Format, Reason: reason})
			case "hosted":
			default:
				p.Skipped = append(p.Skipped, Skipped{Name: r.Name, Format: r.Format, Reason: "unknown repository type " + r.Type})
			}
			continue
		}
		format := nexusFormats[r.Format]
		cfg := map[string]any{}
		spec := map[string]any{"format": format, "type": r.Type, "description": "Moved from " + r.Name + " (" + base + ")", "config": cfg}
		if r.Online != nil {
			spec["online"] = *r.Online
		}
		switch r.Type {
		case "hosted":
			wp := "allow_once"
			if r.Storage != nil {
				switch r.Storage.WritePolicy {
				case "ALLOW":
					wp = "allow"
				case "DENY":
					wp = "deny"
				}
			}
			if format == "docker" && wp == "allow_once" {
				wp = "allow" // tags move
			}
			cfg["hosted"] = map[string]any{"write_policy": wp}
		case "proxy":
			px := map[string]any{"remote_url": r.Proxy.RemoteURL}
			if r.Proxy.MetadataMaxAge > 0 {
				px["metadata_ttl"] = (time.Duration(r.Proxy.MetadataMaxAge) * time.Minute).String()
			}
			cfg["proxy"] = px
		case "group":
			var members []string
			if r.Group != nil {
				for _, m := range r.Group.MemberNames {
					if hn, ok := names[m]; ok {
						members = append(members, hn)
					}
				}
			}
			g := map[string]any{"members": members}
			if r.Group.WriteMember != "" && names[r.Group.WriteMember] != "" {
				g["write_member"] = names[r.Group.WriteMember]
			}
			cfg["group"] = g
		}
		if format == "nuget" && r.Type == "proxy" {
			// Nexus names the service index (https://api.nuget.org/v3/index.json);
			// Hangar takes the feed base URL and the index path apart.
			if base, index, ok := nugetServiceIndex(r.Proxy.RemoteURL); ok {
				cfg["proxy"].(map[string]any)["remote_url"] = base
				if index != nugetDefaultIndex {
					cfg["format"] = map[string]any{"service_index": index}
				}
			}
		}
		if format == "maven" && r.Maven != nil {
			mc := map[string]any{}
			if v := strings.ToLower(r.Maven.VersionPolicy); v == "release" || v == "snapshot" || v == "mixed" {
				mc["version_policy"] = v
			}
			if v := strings.ToLower(r.Maven.LayoutPolicy); v == "strict" || v == "permissive" {
				mc["layout_policy"] = v
			}
			if len(mc) > 0 {
				cfg["format"] = mc
			}
		}
		rep := Repository{Name: n, Source: r.Name, URL: r.URL, Format: format, Type: r.Type, Spec: spec}
		p.Repositories = append(p.Repositories, rep)
	}
	return p
}

// nugetDefaultIndex is the service index path Hangar's nuget proxies assume.
const nugetDefaultIndex = "v3/index.json"

// nugetServiceIndex splits a NuGet V3 service index URL into the feed base
// URL and the index path under it; ok is false for a URL that names no
// index.json (a V2 feed or a base URL already).
func nugetServiceIndex(remote string) (base, index string, ok bool) {
	u, err := url.Parse(remote)
	if err != nil || !strings.HasSuffix(u.Path, "/index.json") {
		return "", "", false
	}
	p := strings.TrimPrefix(u.Path, "/")
	cut := strings.Index(p, "v3/")
	if cut < 0 {
		cut = strings.LastIndex(p, "/") + 1 // .../feed/index.json: the base is .../feed/
	}
	index = p[cut:]
	u.Path = "/" + p[:cut]
	u.RawQuery, u.Fragment = "", ""
	return strings.TrimSuffix(u.String(), "/"), index, true
}

// ImportTask is the body of POST /api/v1/tasks that copies a hosted
// repository's content (task type repository_import).
type ImportTask struct {
	Name   string         `json:"name"`
	Type   string         `json:"type"`
	Config map[string]any `json:"config"`
}

// ImportTasks lists one import per hosted repository of the plan. The
// source credentials are left for the operator to fill in.
func (p *Plan) ImportTasks() []ImportTask {
	var out []ImportTask
	for _, r := range p.Repositories {
		if r.Type != "hosted" || r.URL == "" || !importable[r.Format] {
			continue // not importable yet: proxy the old repository behind a group meanwhile
		}
		u := strings.TrimRight(r.URL, "/") + "/"
		switch r.Format {
		case "pypi":
			u += "simple/"
		case "nuget":
			u += "index.json"
		case "docker":
			// The importer reads an OCI registry root; Nexus serves each docker
			// repository on its own connector port or under /repository/<name>/.
		}
		src := map[string]any{"url": u, "username": "", "password": ""}
		if r.TokenAuth {
			src = map[string]any{"url": u, "token": ""}
		}
		cfg := map[string]any{"repository": r.Name, "source": src}
		for k, v := range r.Import {
			cfg[k] = v
		}
		out = append(out, ImportTask{Name: "import-" + r.Name, Type: "repository_import", Config: cfg})
	}
	return out
}

// ErrNoRepositories is returned when the source lists nothing to move.
var ErrNoRepositories = errors.New("the source lists no repository Hangar can take over")

// sameHost follows a redirect only within the source's host: the request
// carries its credentials.
func sameHost(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if req.URL.Host != via[0].URL.Host {
		return fmt.Errorf("the source redirected to %s; give its own URL instead", req.URL.Host)
	}
	return nil
}
