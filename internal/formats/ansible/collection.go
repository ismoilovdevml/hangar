package ansible

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/ismoilovdevml/hangar/internal/archive"
	"github.com/ismoilovdevml/hangar/internal/core"
)

// Collection archive limits.
const (
	maxCollectionBytes = 256 << 20 // one uploaded tarball
	// maxUnpacked bounds the uncompressed size of a tarball: every entry is
	// checked, so a small gzip bomb would otherwise cost gigabytes of
	// decompression per publish.
	maxUnpacked      = 512 << 20
	maxEntries       = 100000
	maxLinkHops      = 40      // links followed resolving one link, as Linux allows
	maxManifestBytes = 4 << 20 // MANIFEST.json
	maxRuntimeBytes  = 1 << 20 // meta/runtime.yml
	maxDependencies  = 1000
)

// Manifest is what a collection tarball says about itself: the
// collection_info of MANIFEST.json and requires_ansible of meta/runtime.yml.
type Manifest struct {
	Namespace     string
	Name          string
	Version       string
	Authors       []string
	Description   string
	License       []string
	LicenseFile   string
	Tags          []string
	Dependencies  map[string]string
	Repository    string
	Documentation string
	Homepage      string
	Issues        string
	Readme        string
	// RequiresAnsible is meta/runtime.yml's requires_ansible as written,
	// nil when the file or the key is absent: ansible-galaxy skips versions
	// whose range excludes the running ansible-core, so it is never
	// defaulted.
	RequiresAnsible *string
}

// manifestJSON is the part of MANIFEST.json read on publish.
type manifestJSON struct {
	CollectionInfo *struct {
		Namespace     string            `json:"namespace"`
		Name          string            `json:"name"`
		Version       string            `json:"version"`
		Authors       []string          `json:"authors"`
		Description   *string           `json:"description"`
		License       []string          `json:"license"`
		LicenseFile   *string           `json:"license_file"`
		Tags          []string          `json:"tags"`
		Dependencies  map[string]string `json:"dependencies"`
		Repository    *string           `json:"repository"`
		Documentation *string           `json:"documentation"`
		Homepage      *string           `json:"homepage"`
		Issues        *string           `json:"issues"`
		Readme        *string           `json:"readme"`
	} `json:"collection_info"`
}

// ReadCollection reads a collection tarball (gzip-compressed tar, as
// ansible-galaxy collection build writes it): MANIFEST.json and FILES.json
// must sit at the archive root, meta/runtime.yml is optional. Every entry
// is checked: no absolute paths, no "..", no links leading outside the
// archive, no device files. Reads are bounded (entries, uncompressed size,
// each document), so a decompression bomb is refused once a bound is
// reached. Errors wrap core.ErrInvalid.
func ReadCollection(r io.Reader) (*Manifest, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("collection artifact is not gzip-compressed: %w", core.ErrInvalid)
	}
	defer gz.Close()
	tr := tar.NewReader(archive.Limit(gz, maxUnpacked, "collection artifact"))
	var (
		manifest, runtime []byte
		files             bool
		links             = map[string]string{} // symlink name -> target
	)
	for i := 0; ; i++ {
		if i >= maxEntries {
			return nil, fmt.Errorf("collection artifact has more than %d entries: %w", maxEntries, core.ErrInvalid)
		}
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if errors.Is(err, archive.ErrTooLarge) {
			return nil, err
		}
		if err != nil {
			return nil, fmt.Errorf("collection artifact is not a valid tar archive: %w", core.ErrInvalid)
		}
		name, err := checkEntry(hdr)
		if err != nil {
			return nil, err
		}
		if hdr.Typeflag == tar.TypeSymlink {
			links[name] = hdr.Linkname
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		switch name {
		case "MANIFEST.json":
			if manifest != nil {
				return nil, fmt.Errorf("collection artifact holds MANIFEST.json twice: %w", core.ErrInvalid)
			}
			if manifest, err = readMember(tr, hdr, maxManifestBytes); err != nil {
				return nil, err
			}
		case "FILES.json":
			files = true
		case "meta/runtime.yml":
			if runtime != nil {
				return nil, fmt.Errorf("collection artifact holds meta/runtime.yml twice: %w", core.ErrInvalid)
			}
			if runtime, err = readMember(tr, hdr, maxRuntimeBytes); err != nil {
				return nil, err
			}
		}
	}
	for name := range links {
		if !staysInside(links, name) {
			return nil, fmt.Errorf("collection artifact entry %q links outside the collection: %w", name, core.ErrInvalid)
		}
	}
	switch {
	case manifest == nil:
		return nil, fmt.Errorf("collection artifact has no MANIFEST.json at its root: %w", core.ErrInvalid)
	case !files:
		return nil, fmt.Errorf("collection artifact has no FILES.json at its root: %w", core.ErrInvalid)
	}
	m, err := parseManifest(manifest)
	if err != nil {
		return nil, err
	}
	if runtime != nil {
		if m.RequiresAnsible, err = parseRuntime(runtime); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// checkEntry returns the cleaned name of a tar entry, refusing entries that
// could write outside the directory the collection is installed into.
func checkEntry(hdr *tar.Header) (string, error) {
	name := strings.TrimPrefix(hdr.Name, "./")
	bad := func(why string) (string, error) {
		return "", fmt.Errorf("collection artifact entry %q %s: %w", hdr.Name, why, core.ErrInvalid)
	}
	if strings.HasPrefix(name, "/") || slices.Contains(strings.Split(name, "/"), "..") {
		return bad("leaves the collection directory")
	}
	switch hdr.Typeflag {
	case tar.TypeReg, tar.TypeDir, tar.TypeXHeader, tar.TypeXGlobalHeader:
	case tar.TypeSymlink:
		// ansible-galaxy keeps links between files of the collection.
		if path.IsAbs(hdr.Linkname) || escapes(path.Dir(name)+"/"+hdr.Linkname) {
			return bad("links outside the collection")
		}
	case tar.TypeLink:
		if path.IsAbs(hdr.Linkname) || escapes(strings.TrimPrefix(hdr.Linkname, "./")) {
			return bad("links outside the collection")
		}
	default:
		return bad("is not a file, directory or link")
	}
	return path.Clean(name), nil
}

// staysInside reports whether the path p, relative to the archive root,
// resolves inside the root when every link in links is followed. checkEntry
// sees one link at a time; a link may still lead out through another (with
// "up" -> ".", "deep/x" -> "../up/.." is the root's parent). Too many hops,
// a loop included, count as leaving.
func staysInside(links map[string]string, p string) bool {
	var cur []string
	parts := strings.Split(p, "/")
	for hops := 0; len(parts) > 0; {
		seg := parts[0]
		parts = parts[1:]
		switch seg {
		case "", ".":
			continue
		case "..":
			if len(cur) == 0 {
				return false
			}
			cur = cur[:len(cur)-1]
			continue
		}
		cur = append(cur, seg)
		target, ok := links[strings.Join(cur, "/")]
		if !ok {
			continue
		}
		if hops++; hops > maxLinkHops {
			return false
		}
		// A link's target is relative to the directory holding it.
		cur = cur[:len(cur)-1]
		parts = append(strings.Split(target, "/"), parts...)
	}
	return true
}

// escapes reports whether a relative path climbs out of its root.
func escapes(p string) bool {
	c := path.Clean(p)
	return c == ".." || strings.HasPrefix(c, "../")
}

func readMember(tr *tar.Reader, hdr *tar.Header, limit int64) ([]byte, error) {
	if hdr.Size > limit {
		return nil, fmt.Errorf("%s in the collection artifact is larger than %d bytes: %w", hdr.Name, limit, core.ErrInvalid)
	}
	b, err := io.ReadAll(io.LimitReader(tr, limit))
	if errors.Is(err, archive.ErrTooLarge) {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("read %s in the collection artifact: %w", hdr.Name, core.ErrInvalid)
	}
	return b, nil
}

func parseManifest(b []byte) (*Manifest, error) {
	var mj manifestJSON
	if err := json.Unmarshal(b, &mj); err != nil {
		return nil, fmt.Errorf("MANIFEST.json is not valid: %w: %w", err, core.ErrInvalid)
	}
	ci := mj.CollectionInfo
	if ci == nil {
		return nil, fmt.Errorf("MANIFEST.json has no collection_info: %w", core.ErrInvalid)
	}
	switch {
	case !ValidName(ci.Namespace):
		return nil, fmt.Errorf("MANIFEST.json: invalid namespace %q: use lowercase letters, digits and '_', starting with a letter, at most 64 characters, no '__': %w", ci.Namespace, core.ErrInvalid)
	case !ValidName(ci.Name):
		return nil, fmt.Errorf("MANIFEST.json: invalid collection name %q: use lowercase letters, digits and '_', starting with a letter, at most 64 characters, no '__': %w", ci.Name, core.ErrInvalid)
	case !ValidVersion(ci.Version):
		return nil, fmt.Errorf("MANIFEST.json: version %q is not a semantic version: %w", ci.Version, core.ErrInvalid)
	case len(ci.Dependencies) > maxDependencies:
		return nil, fmt.Errorf("MANIFEST.json: more than %d dependencies: %w", maxDependencies, core.ErrInvalid)
	}
	for dep, req := range ci.Dependencies {
		ns, name, ok := strings.Cut(dep, ".")
		if !ok || !ValidName(ns) || !ValidName(name) {
			return nil, fmt.Errorf("MANIFEST.json: dependency %q is not namespace.name: %w", dep, core.ErrInvalid)
		}
		if strings.TrimSpace(req) == "" {
			return nil, fmt.Errorf("MANIFEST.json: dependency %q has no version range: %w", dep, core.ErrInvalid)
		}
	}
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return strings.TrimSpace(*p)
	}
	deps := ci.Dependencies
	if deps == nil {
		deps = map[string]string{}
	}
	return &Manifest{
		Namespace: ci.Namespace, Name: ci.Name, Version: ci.Version,
		Authors: ci.Authors, Description: str(ci.Description), License: ci.License, LicenseFile: str(ci.LicenseFile),
		Tags: ci.Tags, Dependencies: deps, Repository: str(ci.Repository), Documentation: str(ci.Documentation),
		Homepage: str(ci.Homepage), Issues: str(ci.Issues), Readme: str(ci.Readme),
	}, nil
}

// parseRuntime returns requires_ansible of meta/runtime.yml, nil when absent.
func parseRuntime(b []byte) (*string, error) {
	var doc map[string]any
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, fmt.Errorf("meta/runtime.yml is not valid YAML: %w", core.ErrInvalid)
	}
	v, ok := doc["requires_ansible"]
	if !ok || v == nil {
		return nil, nil
	}
	s, ok := v.(string)
	if !ok {
		return nil, fmt.Errorf("meta/runtime.yml: requires_ansible must be a version range string: %w", core.ErrInvalid)
	}
	return &s, nil
}
