package migrate

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// GitLab: the package registry and the container registry belong to
// projects. Every project with packages becomes one hosted Hangar
// repository per format (acme/backend's npm packages: acme-backend-npm),
// and every project with container images one hosted Docker repository
// (acme-backend-docker). GitLab cannot list an npm, Maven or Go registry,
// nor its container registry's catalog, so the plan reads the packages
// and images from the API (GET /projects/:id/packages,
// /projects/:id/registry/repositories) and names them exactly in the
// import tasks. The base URL is GitLab's, e.g. https://gitlab.example.com;
// the password is a personal, group or project access token with read_api
// (and read_registry for images), given with or without a user name.
//
// The token's projects are read: every project for an administrator,
// otherwise the projects the token's user is a member of (on gitlab.com
// "every visible project" would be every public project there).

// gitlabFormats maps GitLab package types to Hangar formats.
var gitlabFormats = map[string]string{
	"maven": "maven", "npm": "npm", "pypi": "pypi", "nuget": "nuget", "helm": "helm", "generic": "raw",
	"golang": "go", "composer": "composer", "rubygems": "rubygems", "terraform_module": "terraform",
	"debian": "apt", "rpm": "rpm",
}

// gitlabImports are the GitLab package types the plan imports, with the
// path under /api/v4/projects/:id/packages/ a client reads them from.
// Debian and RPM repositories are left to the operator (their GitLab
// layouts need a distribution and an architecture picked).
var gitlabImports = map[string]string{
	"maven": "maven", "npm": "npm/", "pypi": "pypi", "nuget": "nuget", "helm": "helm/stable",
	"generic": "generic/", "golang": "go",
}

type gitlabProject struct {
	ID                int    `json:"id"`
	PathWithNamespace string `json:"path_with_namespace"`
	Namespace         struct {
		FullPath string `json:"full_path"`
	} `json:"namespace"`
	Visibility string `json:"visibility"`
	Archived   bool   `json:"archived"`
}

type gitlabPackage struct {
	ID          int    `json:"id"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	PackageType string `json:"package_type"`
	Status      string `json:"status"`
}

type gitlabImage struct {
	Path     string `json:"path"`
	Location string `json:"location"`
}

// gitlabPages reads every page of a GitLab list (100 per page, until an
// empty page or 1000 pages).
func gitlabPages[T any](ctx context.Context, c *Client, path string) ([]T, int, error) {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	var all []T
	for page := 1; page <= 1000; page++ {
		var batch []T
		code, err := c.get(ctx, path+sep+"per_page=100&page="+strconv.Itoa(page), &batch)
		if err != nil {
			return all, code, err
		}
		if len(batch) == 0 {
			break
		}
		all = append(all, batch...)
	}
	return all, http.StatusOK, nil
}

// GitLab reads the package and container registries of the projects a
// GitLab token may read and plans their Hangar counterparts.
func GitLab(ctx context.Context, c *Client) (*Plan, error) {
	stripURLCredentials(c)
	if c.Username != "" && c.Password != "" {
		// GitLab's API takes a token as a bearer token; the user name only
		// matters to the package clients (Basic credentials of the imports).
		c = &Client{BaseURL: c.BaseURL, Password: c.Password, HTTP: c.HTTP}
	}
	var me struct {
		Username string `json:"username"`
		IsAdmin  bool   `json:"is_admin"`
	}
	if code, err := c.get(ctx, "/api/v4/user", &me); err != nil {
		if code == http.StatusUnauthorized || code == http.StatusForbidden {
			return nil, fmt.Errorf("%w (give an access token with read_api as the password)", err)
		}
		return nil, err
	}
	list := "/api/v4/projects?simple=true&archived=false&order_by=id&sort=asc"
	if !me.IsAdmin {
		list += "&membership=true"
	}
	projects, _, err := gitlabPages[gitlabProject](ctx, c, list)
	if err != nil {
		return nil, err
	}
	sort.Slice(projects, func(i, j int) bool { return projects[i].PathWithNamespace < projects[j].PathWithNamespace })
	p := &Plan{Source: c.BaseURL, Kind: "gitlab"}
	used := map[string]bool{}
	for _, pr := range projects {
		if err := planGitLabProject(ctx, c, p, pr, used); err != nil {
			return nil, err
		}
	}
	return p, nil
}

func planGitLabProject(ctx context.Context, c *Client, p *Plan, pr gitlabProject, used map[string]bool) error {
	projectAPI := c.BaseURL + "/api/v4/projects/" + strconv.Itoa(pr.ID)
	pkgs, code, err := gitlabPages[gitlabPackage](ctx, c, "/api/v4/projects/"+strconv.Itoa(pr.ID)+"/packages?order_by=name")
	switch {
	case code == http.StatusForbidden || code == http.StatusNotFound:
		// The package registry is off for this project, or the token may not read it.
		pkgs = nil
	case err != nil:
		return fmt.Errorf("project %s: %w", pr.PathWithNamespace, err)
	}
	byType := map[string][]gitlabPackage{}
	for _, pk := range pkgs {
		if pk.Status != "" && pk.Status != "default" && pk.Status != "hidden" {
			continue // processing, error, pending_destruction
		}
		byType[pk.PackageType] = append(byType[pk.PackageType], pk)
	}
	types := make([]string, 0, len(byType))
	for t := range byType {
		types = append(types, t)
	}
	sort.Strings(types)
	for _, t := range types {
		format, ok := gitlabFormats[t]
		source := pr.PathWithNamespace + " (" + t + ")"
		if !ok {
			p.Skipped = append(p.Skipped, Skipped{Name: source, Format: t, Reason: "Hangar has no " + t + " format"})
			continue
		}
		name := uniqueName(pr.PathWithNamespace+"-"+format, used)
		spec := map[string]any{"format": format, "type": "hosted",
			"description": "Moved from the " + t + " packages of GitLab project " + pr.PathWithNamespace + " (" + c.BaseURL + ")",
			"config":      map[string]any{"hosted": map[string]any{"write_policy": "allow_once"}}}
		repo := Repository{Name: name, Source: source, Format: format, Type: "hosted", Spec: spec}
		if sub, ok := gitlabImports[t]; ok {
			repo.URL = projectAPI + "/packages/" + sub
			imp, err := gitlabImport(ctx, c, pr, t, byType[t])
			if err != nil {
				return err
			}
			repo.Import = imp
			// GitLab's npm registry takes a token as a bearer token only.
			repo.TokenAuth = t == "npm"
		}
		p.Repositories = append(p.Repositories, repo)
	}

	images, code, err := gitlabPages[gitlabImage](ctx, c, "/api/v4/projects/"+strconv.Itoa(pr.ID)+"/registry/repositories")
	switch {
	case code == http.StatusForbidden || code == http.StatusNotFound:
		images = nil // no container registry
	case err != nil:
		return fmt.Errorf("project %s: container registry: %w", pr.PathWithNamespace, err)
	}
	if len(images) == 0 {
		return nil
	}
	registry, err := gitlabRegistryURL(c.BaseURL, images[0].Location)
	if err != nil {
		p.Skipped = append(p.Skipped, Skipped{Name: pr.PathWithNamespace + " (container registry)", Format: "docker", Reason: err.Error()})
		return nil //nolint:nilerr // reported as skipped; the other projects are planned
	}
	paths := make([]string, len(images))
	for i, im := range images {
		paths[i] = im.Path
	}
	sort.Strings(paths)
	name := uniqueName(pr.PathWithNamespace+"-docker", used)
	cfg := map[string]any{"hosted": map[string]any{"write_policy": "allow"}} // tags move
	if pr.Visibility == "public" {
		cfg["anonymous_read"] = true
	}
	// acme/backend/api and acme/backend (a project's own image) become
	// backend/api and backend: the namespace goes, the project stays.
	imp := map[string]any{"packages": paths}
	if pr.Namespace.FullPath != "" {
		imp["strip_prefix"] = pr.Namespace.FullPath + "/"
	}
	p.Repositories = append(p.Repositories, Repository{Name: name, Source: pr.PathWithNamespace + " (container registry)",
		URL: registry, Format: "docker", Type: "hosted", Import: imp,
		Spec: map[string]any{"format": "docker", "type": "hosted", "config": cfg,
			"description": "Moved from the container registry of GitLab project " + pr.PathWithNamespace + " (" + c.BaseURL + ")"}})
	return nil
}

// gitlabImport is the package filter of a project's import task: the
// exact names the API lists (GitLab cannot list its registries), or for
// generic packages the files, read from each package's file list.
func gitlabImport(ctx context.Context, c *Client, pr gitlabProject, packageType string, pkgs []gitlabPackage) (map[string]any, error) {
	if packageType == "generic" {
		var files []string
		for _, pk := range pkgs {
			type file struct {
				FileName string `json:"file_name"`
			}
			list, _, err := gitlabPages[file](ctx, c, "/api/v4/projects/"+strconv.Itoa(pr.ID)+"/packages/"+strconv.Itoa(pk.ID)+"/package_files")
			if err != nil {
				return nil, fmt.Errorf("project %s: files of %s %s: %w", pr.PathWithNamespace, pk.Name, pk.Version, err)
			}
			seen := map[string]bool{}
			for _, f := range list {
				// A file uploaded again is listed once per upload.
				path := pk.Name + "/" + pk.Version + "/" + f.FileName
				if !seen[path] {
					seen[path] = true
					files = append(files, path)
				}
			}
		}
		sort.Strings(files)
		return map[string]any{"files": files}, nil
	}
	seen := map[string]bool{}
	var names []string
	for _, pk := range pkgs {
		n := pk.Name
		if packageType == "maven" {
			// GitLab names a Maven package by its path: com/acme/app.
			i := strings.LastIndex(n, "/")
			if i <= 0 {
				continue
			}
			n = strings.ReplaceAll(n[:i], "/", ".") + ":" + n[i+1:]
		}
		if !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	sort.Strings(names)
	return map[string]any{"packages": names, "prereleases": true}, nil
}

// gitlabRegistryURL is the registry root of an image location
// (registry.example.com/acme/backend), with the scheme of GitLab's own URL.
func gitlabRegistryURL(base, location string) (string, error) {
	host, _, _ := strings.Cut(location, "/")
	if host == "" {
		return "", fmt.Errorf("the container registry gives no location")
	}
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	return u.Scheme + "://" + host, nil
}
