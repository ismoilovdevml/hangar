package osv

import (
	"regexp"
	"slices"
	"strings"
)

// pep503 collapses runs of the separators PyPI treats as equal.
var pep503 = regexp.MustCompile(`[-_.]+`)

// NormalizeName is a package name as an offline database looks it up: the
// spelling the OSV API matches case- and separator-insensitively for PyPI
// (PEP 503), and case-insensitively for NuGet and Packagist. Other
// ecosystems match exactly.
func NormalizeName(ecosystem, name string) string {
	base, _, _ := strings.Cut(ecosystem, ":")
	switch base {
	case "PyPI":
		return pep503.ReplaceAllString(strings.ToLower(name), "-")
	case "NuGet", "Packagist":
		return strings.ToLower(name)
	}
	return name
}

// Includes reports whether version of a's package is affected, evaluated
// as the OSV schema describes it: an explicitly listed version, or a
// version inside an ECOSYSTEM or SEMVER range (introduced, fixed,
// last_affected and limit events, ordered by version). GIT ranges name
// commits and match no package version. Versions compare with the
// ecosystem's order (CompareFor).
func (a Affected) Includes(ecosystem, version string) bool {
	if version == "" {
		return false
	}
	if slices.Contains(a.Versions, version) {
		return true
	}
	cmp := Comparer(SchemeOf(ecosystem))
	for _, r := range a.Ranges {
		if r.Type != "ECOSYSTEM" && r.Type != "SEMVER" {
			continue
		}
		if rangeIncludes(r.Events, version, cmp) {
			return true
		}
	}
	return false
}

// eventVersion is the version an event is ordered by; "0" (introduced at
// the beginning) sorts first.
func eventVersion(e Event) string {
	switch {
	case e.Introduced != "":
		return e.Introduced
	case e.Fixed != "":
		return e.Fixed
	case e.LastAffected != "":
		return e.LastAffected
	}
	return e.Limit
}

func rangeIncludes(events []Event, version string, cmp func(a, b string) int) bool {
	sorted := slices.Clone(events)
	slices.SortStableFunc(sorted, func(x, y Event) int {
		vx, vy := eventVersion(x), eventVersion(y)
		switch {
		case vx == "0" && vy == "0":
			return 0
		case vx == "0":
			return -1
		case vy == "0":
			return 1
		}
		return cmp(vx, vy)
	})
	affected := false
	for _, e := range sorted {
		switch {
		case e.Introduced != "":
			if e.Introduced == "0" || cmp(version, e.Introduced) >= 0 {
				affected = true
			}
		case e.Fixed != "":
			if cmp(version, e.Fixed) >= 0 {
				affected = false
			}
		case e.LastAffected != "":
			if cmp(version, e.LastAffected) > 0 {
				affected = false
			}
		case e.Limit != "" && e.Limit != "*":
			if cmp(version, e.Limit) >= 0 {
				affected = false
			}
		}
	}
	return affected
}
