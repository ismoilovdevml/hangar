package mcp

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// maxServerJSON bounds a server.json (the official registry's are a few
// kilobytes).
const maxServerJSON = 256 << 10

// officialMeta is the key of the registry-managed metadata of a server
// version, which Hangar fills for its own versions too.
const officialMeta = "io.modelcontextprotocol.registry/official"

// serverNameRE is a server name: namespace/name, the namespace in
// reverse-DNS form (registry API, ServerDetail.name).
var serverNameRE = regexp.MustCompile(`^[a-zA-Z0-9.-]+/[a-zA-Z0-9._-]+$`)

// versionRange marks a version that is a range, which the registry refuses.
var versionRange = regexp.MustCompile(`^[\^~<>=*]|\s|\.x$|\.\*|\|\|`)

// serverDoc is the part of a server.json Hangar reads; the document is
// kept and served as it was given.
type serverDoc struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Title       string `json:"title"`
	Version     string `json:"version"`
	WebsiteURL  string `json:"websiteUrl"`
	Repository  *struct {
		URL string `json:"url"`
	} `json:"repository"`
	Packages []struct {
		RegistryType string          `json:"registryType"`
		Identifier   string          `json:"identifier"`
		Version      string          `json:"version"`
		Transport    json.RawMessage `json:"transport"`
	} `json:"packages"`
	Remotes []struct {
		Type string `json:"type"`
		URL  string `json:"url"`
	} `json:"remotes"`
}

// parseServer checks a server.json as the registry API describes it and
// returns what Hangar reads of it.
func parseServer(b []byte) (*serverDoc, error) {
	if len(b) > maxServerJSON {
		return nil, fmt.Errorf("server.json is larger than %d KiB: %w", maxServerJSON>>10, core.ErrInvalid)
	}
	var s serverDoc
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("server.json: %w: %w", err, core.ErrInvalid)
	}
	switch {
	case len(s.Name) < 3 || len(s.Name) > 200 || !serverNameRE.MatchString(s.Name):
		return nil, fmt.Errorf("server name %q: want namespace/name in reverse-DNS form (io.github.acme/weather): %w", s.Name, core.ErrInvalid)
	case s.Description == "" || utf8.RuneCountInString(s.Description) > 100:
		return nil, fmt.Errorf("description: 1 to 100 characters: %w", core.ErrInvalid)
	case utf8.RuneCountInString(s.Title) > 100:
		return nil, fmt.Errorf("title: at most 100 characters: %w", core.ErrInvalid)
	case s.Version == "" || len(s.Version) > 255 || strings.ContainsAny(s.Version, "/\\") || core.CleanPath(s.Version) != s.Version:
		return nil, fmt.Errorf("version %q: want a version such as 1.0.2: %w", s.Version, core.ErrInvalid)
	case s.Version == "latest" || versionRange.MatchString(s.Version):
		return nil, fmt.Errorf("version %q: a version, not a range: %w", s.Version, core.ErrInvalid)
	}
	for i, p := range s.Packages {
		if p.RegistryType == "" || p.Identifier == "" || len(p.Transport) == 0 {
			return nil, fmt.Errorf("packages[%d]: registryType, identifier and transport are required: %w", i, core.ErrInvalid)
		}
		if p.Version == "latest" || p.Version != "" && versionRange.MatchString(p.Version) {
			return nil, fmt.Errorf("packages[%d]: version %q: a version, not a range: %w", i, p.Version, core.ErrInvalid)
		}
	}
	for i, r := range s.Remotes {
		if r.Type == "" || r.URL == "" {
			return nil, fmt.Errorf("remotes[%d]: type and url are required: %w", i, core.ErrInvalid)
		}
	}
	return &s, nil
}

// splitName splits a server name into its namespace and name.
func splitName(full string) (ns, name string, ok bool) {
	if !serverNameRE.MatchString(full) {
		return "", "", false
	}
	ns, name, _ = strings.Cut(full, "/")
	return ns, name, true
}

// assetPath is where a version's document is stored.
func assetPath(ns, name, version, file string) string {
	return "servers/" + ns + "/" + name + "/" + version + "/" + file
}

// Document files.
const (
	fileHosted = "server.json"   // a hosted repository's server.json
	fileProxy  = "response.json" // a proxy's cached registry answer
)

// attributes are the component attributes of a server version, shown in
// the web UI.
func attributes(s *serverDoc) map[string]any {
	a := map[string]any{"description": s.Description}
	if s.Title != "" {
		a["title"] = s.Title
	}
	if s.WebsiteURL != "" {
		a["homepage"] = s.WebsiteURL
	}
	if s.Repository != nil && s.Repository.URL != "" {
		a["source"] = s.Repository.URL
	}
	var pkgs []string
	for _, p := range s.Packages {
		id := p.RegistryType + ":" + p.Identifier
		if p.Version != "" {
			id += "@" + p.Version
		}
		pkgs = append(pkgs, id)
	}
	if pkgs != nil {
		a["packages"] = pkgs
	}
	if len(s.Remotes) > 0 {
		a["remotes"] = len(s.Remotes)
	}
	return a
}

// entry is one server version as the API answers it.
type entry struct {
	Server json.RawMessage `json:"server"`
	Meta   map[string]any  `json:"_meta,omitempty"`
}

// version is a server version read from storage, with what listing needs.
type version struct {
	full, ver string
	doc       json.RawMessage // the server.json
	meta      map[string]any  // the registry's _meta (a proxy's), else nil
	published time.Time
	updated   time.Time
	latest    bool
}

// entry renders v as the API answers it. A proxy's versions keep the
// registry's own metadata; a hosted version gets Hangar's.
func (v *version) entry() entry {
	meta := map[string]any{}
	for k, x := range v.meta {
		meta[k] = x
	}
	if _, ok := meta[officialMeta]; !ok {
		meta[officialMeta] = map[string]any{
			"status":      "active",
			"publishedAt": v.published.UTC().Format(time.RFC3339),
			"updatedAt":   v.updated.UTC().Format(time.RFC3339),
			"isLatest":    v.latest,
		}
	}
	return entry{Server: v.doc, Meta: meta}
}

// readEntry reads a stored document: a server.json, or a registry answer
// ({"server": ..., "_meta": ...}).
func readEntry(b []byte) (json.RawMessage, map[string]any, *serverDoc, error) {
	var e entry
	if err := json.Unmarshal(b, &e); err == nil && len(e.Server) > 0 {
		s, err := parseServer(e.Server)
		return e.Server, e.Meta, s, err
	}
	s, err := parseServer(b)
	return json.RawMessage(b), nil, s, err
}
