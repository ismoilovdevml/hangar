package terraform

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats/helm"
)

// moduleArchiveSuffix ends the path of a stored module archive.
const moduleArchiveSuffix = ".tar.gz"

var (
	// hostnameRE is a provider source hostname, optionally with a port.
	hostnameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*(:[0-9]{1,5})?$`)
	// namePartRE is a namespace, provider type, module name or system:
	// letters, digits, "-" and "_", starting with a letter or digit.
	namePartRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	// providerTypeRE is a provider type: lowercase, as Terraform normalises it.
	providerTypeRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	// versionRE is the strict semantic version Terraform requires.
	versionRE = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)` +
		`(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)
	// platformRE is os_arch, e.g. linux_amd64.
	platformRE = regexp.MustCompile(`^[a-z0-9]+_[a-z0-9]+$`)
)

func validHostname(s string) bool   { return len(s) <= 255 && hostnameRE.MatchString(s) }
func validNamePart(s string) bool   { return namePartRE.MatchString(s) }
func validVersion(s string) bool    { return len(s) <= 128 && versionRE.MatchString(s) }
func validPlatform(s string) bool   { return len(s) <= 64 && platformRE.MatchString(s) }
func validType(s string) bool       { return providerTypeRE.MatchString(s) }
func normalizeHost(s string) string { return strings.ToLower(s) }

// provider is a provider address.
type provider struct {
	Hostname, Namespace, Type string
}

func (p provider) String() string { return p.Hostname + "/" + p.Namespace + "/" + p.Type }

// routingName is the provider's routing identity: hostname/namespace/type.
func (p provider) routingName() string { return strings.ToLower(p.String()) }

// componentNamespace and Name store a provider version.
func (p provider) componentNamespace() string { return p.Hostname + "/" + strings.ToLower(p.Namespace) }

// dir is the asset directory of a provider version.
func (p provider) dir(version string) string {
	return "providers/" + p.componentNamespace() + "/" + p.Type + "/" + version + "/"
}

func parseProvider(hostname, namespace, typ string) (provider, error) {
	hostname = normalizeHost(hostname)
	typ = strings.ToLower(typ)
	if !validHostname(hostname) || !validNamePart(namespace) || !validType(typ) {
		return provider{}, fmt.Errorf("provider %s/%s/%s: not a provider address: %w", hostname, namespace, typ, core.ErrNotFound)
	}
	return provider{Hostname: hostname, Namespace: strings.ToLower(namespace), Type: typ}, nil
}

// archiveName is the conventional archive file name of a provider build:
// terraform-provider-<type>_<version>_<os>_<arch>.zip.
func archiveName(typ, version, platform string) string {
	return "terraform-provider-" + typ + "_" + version + "_" + platform + ".zip"
}

// parseArchiveName returns the platform of an archive file name of
// provider type typ at version.
func parseArchiveName(file, typ, version string) (string, bool) {
	prefix := "terraform-provider-" + typ + "_" + version + "_"
	rest, ok := strings.CutPrefix(file, prefix)
	if !ok {
		return "", false
	}
	platform, ok := strings.CutSuffix(rest, ".zip")
	if !ok || !validPlatform(platform) {
		return "", false
	}
	return platform, true
}

// module is a module address within a repository.
type module struct {
	Namespace, Name, System string
}

func (m module) String() string { return m.Namespace + "/" + m.Name + "/" + m.System }

func (m module) routingName() string { return strings.ToLower(m.String()) }

func (m module) componentName() string { return m.Name + "/" + m.System }

// archivePath is where a module version's archive is stored.
func (m module) archivePath(version string) string {
	return "v1/modules/" + m.String() + "/" + version + moduleArchiveSuffix
}

func parseModule(namespace, name, system string) (module, error) {
	if !validNamePart(namespace) || !validNamePart(name) || !validNamePart(system) {
		return module{}, fmt.Errorf("module %s/%s/%s: not a module address: %w", namespace, name, system, core.ErrNotFound)
	}
	return module{Namespace: strings.ToLower(namespace), Name: strings.ToLower(name), System: strings.ToLower(system)}, nil
}

// compareVersions orders semantic versions; invalid ones sort first.
func compareVersions(a, b string) int {
	va, ea := helm.ParseVersion(a)
	vb, eb := helm.ParseVersion(b)
	switch {
	case ea != nil && eb != nil:
		return strings.Compare(a, b)
	case ea != nil:
		return -1
	case eb != nil:
		return 1
	}
	return va.Compare(vb)
}

// sortVersions sorts versions ascending, deduplicated.
func sortVersions(vs []string) []string {
	sort.SliceStable(vs, func(i, j int) bool { return compareVersions(vs[i], vs[j]) < 0 })
	out := vs[:0]
	for i, v := range vs {
		if i == 0 || v != vs[i-1] {
			out = append(out, v)
		}
	}
	return out
}
