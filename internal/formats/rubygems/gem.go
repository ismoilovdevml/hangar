package rubygems

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/ismoilovdevml/hangar/internal/archive"
	"github.com/ismoilovdevml/hangar/internal/core"
)

const (
	// maxGemBytes bounds a pushed gem.
	maxGemBytes = 512 << 20
	// maxSpecBytes bounds a gem's uncompressed metadata.
	maxSpecBytes = 4 << 20
)

var (
	// nameRE is what rubygems.org accepts as a gem name.
	nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)
	// versionRE bounds a gem version (Gem::Version::VERSION_PATTERN, loosely).
	versionRE = regexp.MustCompile(`^[0-9]+(\.[0-9A-Za-z-]+)*$`)
	// platformRE bounds a platform ("ruby", "java", "x86_64-linux", ...).
	platformRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	// requirementRE is one requirement as the compact index writes it.
	requirementRE = regexp.MustCompile(`^(=|!=|>|<|>=|<=|~>) [0-9][0-9A-Za-z.-]*$`)
)

// spec is what a gem's metadata (its Gem::Specification) says that Hangar
// keeps: the compact index and the version page need it.
type spec struct {
	Name     string
	Version  string
	Platform string // "ruby" for pure-Ruby gems
	// Deps are the runtime dependencies: name -> requirements ("~> 1.2").
	Deps            []dependency
	RequiredRuby    []string
	RequiredGems    []string
	Licenses        []string
	Summary         string
	Homepage        string
	Authors         []string
	DevDependencies []dependency
}

type dependency struct {
	Name         string   `json:"name"`
	Requirements []string `json:"requirements"`
}

// fullVersion is the version as the index and file names write it:
// "1.0.0", or "1.0.0-java" for a platform gem.
func (s *spec) fullVersion() string {
	if s.Platform == "" || s.Platform == "ruby" {
		return s.Version
	}
	return s.Version + "-" + s.Platform
}

// fileName is the gem's file name: name-version[-platform].gem.
func (s *spec) fileName() string { return s.Name + "-" + s.fullVersion() + ".gem" }

// readSpec reads metadata.gz of a .gem (a tar archive) from r.
func readSpec(r io.Reader) (*spec, error) {
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("not a gem: no metadata.gz: %w", core.ErrInvalid)
		}
		if err != nil {
			return nil, fmt.Errorf("not a gem (tar): %w: %w", err, core.ErrInvalid)
		}
		if hdr.Name != "metadata.gz" {
			continue
		}
		gz, err := gzip.NewReader(tr)
		if err != nil {
			return nil, fmt.Errorf("metadata.gz: %w: %w", err, core.ErrInvalid)
		}
		defer gz.Close()
		data, err := io.ReadAll(archive.Limit(gz, maxSpecBytes, "gem metadata"))
		if err != nil {
			return nil, err
		}
		return parseSpec(data)
	}
}

// parseSpec reads the YAML Gem::Specification of a gem. Its Ruby tags
// (!ruby/object:Gem::Version, ...) are read as plain mappings.
func parseSpec(data []byte) (*spec, error) {
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("gem metadata: %w: %w", err, core.ErrInvalid)
	}
	doc := &root
	if doc.Kind == yaml.DocumentNode && len(doc.Content) == 1 {
		doc = doc.Content[0]
	}
	if doc.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("gem metadata is not a specification: %w", core.ErrInvalid)
	}
	s := &spec{
		Name:     scalar(get(doc, "name")),
		Version:  versionOf(get(doc, "version")),
		Platform: scalar(get(doc, "platform")),
		Summary:  scalar(get(doc, "summary")),
		Homepage: scalar(get(doc, "homepage")),
		Licenses: stringList(get(doc, "licenses")),
		Authors:  stringList(get(doc, "authors")),
	}
	if s.Platform == "" {
		s.Platform = "ruby"
	}
	s.RequiredRuby = requirementOf(get(doc, "required_ruby_version"))
	s.RequiredGems = requirementOf(get(doc, "required_rubygems_version"))
	if deps := get(doc, "dependencies"); deps != nil && deps.Kind == yaml.SequenceNode {
		for _, d := range deps.Content {
			dep := dependency{Name: scalar(get(d, "name")), Requirements: requirementOf(get(d, "requirement"))}
			if dep.Name == "" {
				continue
			}
			if strings.TrimPrefix(scalar(get(d, "type")), ":") == "development" {
				s.DevDependencies = append(s.DevDependencies, dep)
			} else {
				s.Deps = append(s.Deps, dep)
			}
		}
	}
	switch {
	case !nameRE.MatchString(s.Name):
		return nil, fmt.Errorf("gem name %q: %w", s.Name, core.ErrInvalid)
	case !versionRE.MatchString(s.Version):
		return nil, fmt.Errorf("gem version %q: %w", s.Version, core.ErrInvalid)
	case !platformRE.MatchString(s.Platform):
		return nil, fmt.Errorf("gem platform %q: %w", s.Platform, core.ErrInvalid)
	}
	for _, d := range s.Deps {
		if !nameRE.MatchString(d.Name) {
			return nil, fmt.Errorf("dependency name %q: %w", d.Name, core.ErrInvalid)
		}
	}
	return s, nil
}

// get returns the value of key in mapping n, or nil.
func get(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

func scalar(n *yaml.Node) string {
	if n == nil || n.Kind != yaml.ScalarNode || n.Tag == "!!null" {
		return ""
	}
	return strings.TrimSpace(n.Value)
}

func stringList(n *yaml.Node) []string {
	if n == nil {
		return nil
	}
	if n.Kind == yaml.ScalarNode {
		if v := scalar(n); v != "" {
			return []string{v}
		}
		return nil
	}
	var out []string
	if n.Kind == yaml.SequenceNode {
		for _, c := range n.Content {
			if v := scalar(c); v != "" {
				out = append(out, v)
			}
		}
	}
	return out
}

// versionOf reads a Gem::Version: a mapping with "version", or a scalar.
func versionOf(n *yaml.Node) string {
	if n == nil {
		return ""
	}
	if n.Kind == yaml.ScalarNode {
		return scalar(n)
	}
	return scalar(get(n, "version"))
}

// requirementOf reads a Gem::Requirement (its "requirements": a list of
// [operator, Gem::Version]) as compact-index requirements (">= 1.0").
// ">= 0" alone, Ruby's default, is kept: the index writes it too.
func requirementOf(n *yaml.Node) []string {
	reqs := get(n, "requirements")
	if reqs == nil || reqs.Kind != yaml.SequenceNode {
		return nil
	}
	var out []string
	for _, r := range reqs.Content {
		if r.Kind != yaml.SequenceNode || len(r.Content) != 2 {
			continue
		}
		req := scalar(r.Content[0]) + " " + versionOf(r.Content[1])
		if requirementRE.MatchString(req) {
			out = append(out, req)
		}
	}
	sort.Strings(out)
	return out
}

// Summary is what a gem's metadata says about it, for package pages and
// license policies.
type Summary struct {
	Licenses          []string
	Summary, Homepage string
}

// ReadSummary reads the metadata of the .gem file r.
func ReadSummary(r io.Reader) (Summary, error) {
	s, err := readSpec(r)
	if err != nil {
		return Summary{}, err
	}
	return Summary{Licenses: s.Licenses, Summary: s.Summary, Homepage: s.Homepage}, nil
}
