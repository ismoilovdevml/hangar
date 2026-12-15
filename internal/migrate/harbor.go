package migrate

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strconv"
)

// Harbor: every project is a Docker repository in Hangar. A project is a
// proxy cache when it names a registry endpoint (registry_id), whose URL
// GET /api/v2.0/registries/{id} gives; the others are hosted, and their
// images are imported from the registry with the project's name as a
// package filter and stripped prefix (harbor.example.com/team/app becomes
// app in the Hangar repository team). The base URL is Harbor's, e.g.
// https://harbor.example.com.

type harborProject struct {
	Name       string `json:"name"`
	ProjectID  int    `json:"project_id"`
	RegistryID int    `json:"registry_id"`
	RepoCount  int    `json:"repo_count"`
	Metadata   struct {
		Public string `json:"public"`
	} `json:"metadata"`
}

type harborRegistry struct {
	Name string `json:"name"`
	URL  string `json:"url"`
	Type string `json:"type"`
}

// Harbor reads the projects of a Harbor registry and plans their Hangar
// counterparts.
func Harbor(ctx context.Context, c *Client) (*Plan, error) {
	stripURLCredentials(c)
	var projects []harborProject
	for page := 1; page <= 1000; page++ {
		var batch []harborProject
		code, err := c.get(ctx, "/api/v2.0/projects?page="+strconv.Itoa(page)+"&page_size=100", &batch)
		if err != nil {
			if code == http.StatusUnauthorized || code == http.StatusForbidden {
				return nil, fmt.Errorf("%w (give a Harbor user, or a robot account, that may read the projects)", err)
			}
			return nil, err
		}
		// Until an empty page: a server may answer fewer than page_size
		// per page (its own maximum) before the last.
		if len(batch) == 0 {
			break
		}
		projects = append(projects, batch...)
	}
	sort.Slice(projects, func(i, j int) bool { return projects[i].Name < projects[j].Name })
	p := &Plan{Source: c.BaseURL, Kind: "harbor"}
	used := map[string]bool{}
	for _, pr := range projects {
		name := uniqueName(pr.Name, used)
		spec := map[string]any{"format": "docker", "description": "Moved from Harbor project " + pr.Name + " (" + c.BaseURL + ")"}
		cfg := map[string]any{}
		if pr.Metadata.Public == "true" {
			cfg["anonymous_read"] = true
		}
		repo := Repository{Name: name, Source: pr.Name, Format: "docker", Spec: spec}
		if pr.RegistryID > 0 {
			var reg harborRegistry
			if _, err := c.get(ctx, "/api/v2.0/registries/"+strconv.Itoa(pr.RegistryID), &reg); err != nil || reg.URL == "" {
				reason := "its registry endpoint cannot be read"
				if err != nil {
					reason += ": " + err.Error()
				}
				p.Skipped = append(p.Skipped, Skipped{Name: pr.Name, Format: "docker", Reason: reason})
				delete(used, name)
				continue
			}
			repo.Type = "proxy"
			cfg["proxy"] = map[string]any{"remote_url": dockerRemote("docker", reg.URL)}
		} else {
			repo.Type = "hosted"
			cfg["hosted"] = map[string]any{"write_policy": "allow"} // tags move
			repo.URL = c.BaseURL
			repo.Import = map[string]any{"packages": []string{pr.Name + "/*"}, "strip_prefix": pr.Name + "/"}
		}
		spec["type"] = repo.Type
		spec["config"] = cfg
		p.Repositories = append(p.Repositories, repo)
	}
	return p, nil
}
