package ansible

import (
	"regexp"
	"strconv"
	"strings"
)

var (
	// nameRE is galaxy_ng's rule for a namespace or collection name,
	// ^(?!.*__)[a-z][a-z0-9_]{0,63}$, without the lookahead Go lacks: the
	// "no double underscore" part is checked separately.
	nameRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	// semverRE is the SemVer 2.0.0 grammar (https://semver.org), which
	// collection versions must follow.
	semverRE = regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)` +
		`(?:-((?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*)(?:\.(?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*))*))?` +
		`(?:\+([0-9a-zA-Z-]+(?:\.[0-9a-zA-Z-]+)*))?$`)
)

// ValidName reports whether s is a valid collection namespace or name.
func ValidName(s string) bool { return nameRE.MatchString(s) && !strings.Contains(s, "__") }

// ValidVersion reports whether v is a SemVer 2.0.0 version.
func ValidVersion(v string) bool { return len(v) <= 128 && semverRE.MatchString(v) }

// withoutBuild drops SemVer build metadata: "1.0.0+abc" and "1.0.0" are one
// release, for ordering and for the write-once rule.
func withoutBuild(v string) string {
	base, _, _ := strings.Cut(v, "+")
	return base
}

// FQCN is a collection's fully qualified name, "namespace.name": its
// routing identity.
func FQCN(ns, name string) string { return ns + "." + name }

// ArtifactFile is the file name of a collection version's tarball.
func ArtifactFile(ns, name, version string) string {
	return ns + "-" + name + "-" + version + ".tar.gz"
}

// CollectionPath is the asset path of a collection version's tarball, in
// hosted and proxy repositories alike.
func CollectionPath(ns, name, version string) string {
	return "collections/" + ns + "/" + name + "/" + ArtifactFile(ns, name, version)
}

// parseArtifactFile splits "{ns}-{name}-{version}.tar.gz". Namespaces and
// names cannot hold "-", so the first two dashes separate the parts and the
// version keeps any pre-release dashes.
func parseArtifactFile(file string) (ns, name, version string, ok bool) {
	rest, ok := strings.CutSuffix(file, ".tar.gz")
	if !ok {
		return "", "", "", false
	}
	ns, rest, ok1 := strings.Cut(rest, "-")
	name, version, ok2 := strings.Cut(rest, "-")
	if !ok1 || !ok2 || !ValidName(ns) || !ValidName(name) || !ValidVersion(version) {
		return "", "", "", false
	}
	return ns, name, version, true
}

// metadataPrefix is where a proxy repository caches the remote's documents
// about one collection.
func metadataPrefix(ns, name string) string { return "metadata/" + ns + "/" + name + "/" }

// versionsCachePath caches a collection's merged remote version list.
func versionsCachePath(ns, name string) string { return metadataPrefix(ns, name) + "versions.json" }

// versionCachePath caches the remote's document of one version.
func versionCachePath(ns, name, version string) string {
	return metadataPrefix(ns, name) + "versions/" + version + ".json"
}

// rootCachePath caches where the remote serves its v3 API.
const rootCachePath = "metadata/api-root.json"

// compareVersions orders two SemVer versions (build metadata ignored):
// negative when a < b, zero when equal, positive when a > b. Versions that
// do not parse sort before those that do, then by string.
func compareVersions(a, b string) int {
	pa, oka := parseSemver(a)
	pb, okb := parseSemver(b)
	switch {
	case !oka && !okb:
		return strings.Compare(a, b)
	case !oka:
		return -1
	case !okb:
		return 1
	}
	for i := range 3 {
		if pa.core[i] != pb.core[i] {
			if pa.core[i] < pb.core[i] {
				return -1
			}
			return 1
		}
	}
	// A version without pre-release ranks above one with it.
	switch {
	case len(pa.pre) == 0 && len(pb.pre) == 0:
		return 0
	case len(pa.pre) == 0:
		return 1
	case len(pb.pre) == 0:
		return -1
	}
	for i := 0; i < len(pa.pre) && i < len(pb.pre); i++ {
		if c := comparePreIdent(pa.pre[i], pb.pre[i]); c != 0 {
			return c
		}
	}
	return len(pa.pre) - len(pb.pre)
}

type semver struct {
	core [3]uint64
	pre  []string
}

func parseSemver(v string) (semver, bool) {
	var s semver
	if !ValidVersion(v) {
		return s, false
	}
	main, pre, hasPre := strings.Cut(withoutBuild(v), "-")
	for i, p := range strings.Split(main, ".") {
		n, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			return s, false
		}
		s.core[i] = n
	}
	if hasPre {
		s.pre = strings.Split(pre, ".")
	}
	return s, true
}

// comparePreIdent compares pre-release identifiers: numeric ones
// numerically and below alphanumeric ones, which compare as ASCII.
func comparePreIdent(a, b string) int {
	na, ea := strconv.ParseUint(a, 10, 64)
	nb, eb := strconv.ParseUint(b, 10, 64)
	switch {
	case ea == nil && eb == nil:
		switch {
		case na < nb:
			return -1
		case na > nb:
			return 1
		}
		return 0
	case ea == nil:
		return -1
	case eb == nil:
		return 1
	}
	return strings.Compare(a, b)
}
