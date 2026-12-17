package migrate

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// JFrog Artifactory: GET /api/repositories lists every repository (key,
// type LOCAL, REMOTE, VIRTUAL or FEDERATED, packageType);
// GET /api/repositories/{key} gives a remote's URL and a virtual's members
// (it needs an administrator or a user who may manage the repository; a
// repository whose details cannot be read is skipped with the reason).
// The base URL is Artifactory's, e.g. https://acme.jfrog.io/artifactory.

// artifactoryFormats maps Artifactory package types to Nexus-style format
// names the planner knows (planNexus); Gradle, Ivy and sbt repositories
// are Maven repositories in Hangar.
var artifactoryFormats = map[string]string{
	"maven": "maven2", "gradle": "maven2", "ivy": "maven2", "sbt": "maven2",
	"npm": "npm", "pypi": "pypi", "nuget": "nuget", "docker": "docker", "helm": "helm", "go": "go",
	"cargo": "cargo", "debian": "apt", "rpm": "yum", "generic": "raw", "composer": "composer",
	"gems": "rubygems", "conda": "conda", "cran": "r", "terraform": "terraform", "huggingfaceml": "huggingface", "ansible": "ansible",
	// OCI repositories (images, Helm charts pushed as OCI) are registries.
	"oci": "docker", "helmoci": "docker",
}

type artifactoryRepo struct {
	Key         string `json:"key"`
	Type        string `json:"type"`   // list: LOCAL, REMOTE, VIRTUAL, FEDERATED
	RClass      string `json:"rclass"` // details: local, remote, virtual, federated
	PackageType string `json:"packageType"`
	URL         string `json:"url"`
	Description string `json:"description"`
	// Details.
	Repositories          []string `json:"repositories"`
	DefaultDeploymentRepo string   `json:"defaultDeploymentRepo"`
}

// artifactoryClientURL is where clients (and imports) read a repository.
func artifactoryClientURL(base, key, packageType string) string {
	base = strings.TrimRight(base, "/")
	switch packageType {
	case "npm", "pypi", "go", "gems", "composer", "conda", "cran", "docker", "terraform", "ansible", "huggingfaceml":
		return base + "/api/" + packageType + "/" + key
	case "oci", "helmoci":
		return base + "/api/docker/" + key
	case "nuget":
		return base + "/api/nuget/v3/" + key
	case "cargo":
		return base + "/api/cargo/" + key + "/index"
	}
	return base + "/" + key
}

// Artifactory reads the repositories of a JFrog Artifactory server and
// plans their Hangar counterparts.
func Artifactory(ctx context.Context, c *Client) (*Plan, error) {
	stripURLCredentials(c)
	var list []artifactoryRepo
	code, err := c.get(ctx, "/api/repositories", &list)
	if err != nil {
		if code == http.StatusUnauthorized || code == http.StatusForbidden {
			return nil, fmt.Errorf("%w (give a user that may read the repositories, or an access token as the password with no user name)", err)
		}
		return nil, err
	}
	p := &Plan{Source: c.BaseURL, Kind: "artifactory"}
	var repos []nexusRepo
	for _, r := range list {
		format, ok := artifactoryFormats[strings.ToLower(r.PackageType)]
		if !ok {
			p.Skipped = append(p.Skipped, Skipped{Name: r.Key, Format: r.PackageType, Reason: "Hangar has no " + r.PackageType + " format"})
			continue
		}
		nr := nexusRepo{Name: r.Key, Format: format, URL: artifactoryClientURL(c.BaseURL, r.Key, strings.ToLower(r.PackageType))}
		switch strings.ToUpper(r.Type) {
		case "LOCAL", "FEDERATED":
			nr.Type = "hosted"
		case "REMOTE", "VIRTUAL":
			var d artifactoryRepo
			code, err := c.get(ctx, "/api/repositories/"+url.PathEscape(r.Key), &d)
			if err != nil {
				// The free editions (OSS, JFrog Container Registry) answer 400
				// for the repository details: the list's url of a remote is its
				// remote there, unless it names Artifactory itself.
				external := r.URL != "" && !strings.HasPrefix(strings.ToLower(r.URL), strings.ToLower(c.BaseURL))
				switch {
				case strings.ToUpper(r.Type) == "REMOTE" && external:
					d = artifactoryRepo{URL: r.URL}
				case code == http.StatusBadRequest && strings.ToUpper(r.Type) == "VIRTUAL":
					p.Skipped = append(p.Skipped, Skipped{Name: r.Key, Format: r.PackageType,
						Reason: "its members cannot be read (the repository details API needs Artifactory Pro): create the group in Hangar by hand"})
					continue
				default:
					p.Skipped = append(p.Skipped, Skipped{Name: r.Key, Format: r.PackageType, Reason: "its settings cannot be read: " + err.Error()})
					continue
				}
			}
			if strings.ToUpper(r.Type) == "REMOTE" {
				nr.Type = "proxy"
				// The list's url is the repository's address on Artifactory
				// itself, not its remote: a proxy of that would proxy the
				// server being left.
				remote := d.URL
				if remote == "" {
					p.Skipped = append(p.Skipped, Skipped{Name: r.Key, Format: r.PackageType,
						Reason: "its remote URL is not readable with these credentials (it needs an administrator's)"})
					continue
				}
				nr.Proxy = &struct {
					RemoteURL      string `json:"remoteUrl"`
					MetadataMaxAge int    `json:"metadataMaxAge"`
					ContentMaxAge  int    `json:"contentMaxAge"`
				}{RemoteURL: dockerRemote(format, remote)}
			} else {
				nr.Type = "group"
				nr.Group = &struct {
					MemberNames []string `json:"memberNames"`
					WriteMember string   `json:"writableMember"`
				}{MemberNames: d.Repositories, WriteMember: d.DefaultDeploymentRepo}
			}
		default:
			p.Skipped = append(p.Skipped, Skipped{Name: r.Key, Format: r.PackageType, Reason: "unknown repository type " + r.Type})
			continue
		}
		if t := strings.ToLower(r.PackageType); t == "ivy" || t == "sbt" {
			nr.Maven = &struct {
				VersionPolicy string `json:"versionPolicy"`
				LayoutPolicy  string `json:"layoutPolicy"`
			}{LayoutPolicy: "PERMISSIVE"}
		}
		repos = append(repos, nr)
	}
	plan := planNexus(c.BaseURL, repos)
	plan.Kind = "artifactory"
	plan.Skipped = append(p.Skipped, plan.Skipped...)
	return plan, nil
}

// dockerRemote turns Docker Hub's web address, which registries list as
// the remote of a Docker Hub proxy, into its registry API host.
func dockerRemote(format, remote string) string {
	if format != "docker" {
		return remote
	}
	u, err := url.Parse(remote)
	if err != nil {
		return remote
	}
	switch strings.ToLower(u.Hostname()) {
	case "hub.docker.com", "docker.io", "index.docker.io", "registry.hub.docker.com":
		return "https://registry-1.docker.io"
	}
	return remote
}

// stripURLCredentials moves credentials given in the base URL
// (https://admin:pw@host) to the client: they are used, never written to
// the plan or its messages.
func stripURLCredentials(c *Client) {
	if u, err := url.Parse(c.BaseURL); err == nil && u.User != nil {
		if c.Username == "" {
			c.Username = u.User.Username()
			c.Password, _ = u.User.Password()
		}
		u.User = nil
		c.BaseURL = u.String()
	}
	c.BaseURL = strings.TrimRight(c.BaseURL, "/")
}
