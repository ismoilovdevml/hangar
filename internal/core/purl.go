package core

import (
	"fmt"
	"strings"
)

// PackageURL is the purl (github.com/package-url/purl-spec) of a version of
// a package of format; formats without a purl type get pkg:generic.
func PackageURL(format, namespace, name, version string) string {
	esc := purlEscape
	v := "@" + esc(version)
	switch format {
	case "npm":
		if namespace != "" {
			return "pkg:npm/" + esc(namespace) + "/" + esc(name) + v
		}
		return "pkg:npm/" + esc(name) + v
	case "pypi":
		return "pkg:pypi/" + esc(strings.ToLower(strings.NewReplacer("_", "-", ".", "-").Replace(name))) + v
	case "maven":
		return "pkg:maven/" + esc(namespace) + "/" + esc(name) + v
	case "nuget":
		return "pkg:nuget/" + esc(name) + v
	case "cargo":
		return "pkg:cargo/" + esc(name) + v
	case "go":
		parts := strings.Split(strings.Trim(namespace+"/"+name, "/"), "/")
		for i := range parts {
			parts[i] = esc(parts[i])
		}
		return "pkg:golang/" + strings.Join(parts, "/") + v
	case "rpm":
		return "pkg:rpm/" + esc(name) + v
	case "apt":
		return "pkg:deb/" + esc(name) + v
	case "apk":
		return "pkg:apk/alpine/" + esc(name) + v
	case "helm":
		return "pkg:helm/" + esc(name) + v
	case "composer":
		return "pkg:composer/" + esc(namespace) + "/" + esc(name) + v
	case "rubygems":
		return "pkg:gem/" + esc(name) + v
	case "conda":
		return "pkg:conda/" + esc(name) + v
	case "cran":
		return "pkg:cran/" + esc(name) + v
	case "huggingface":
		// The purl type is for models; the version is the commit.
		if namespace != "" {
			return "pkg:huggingface/" + esc(namespace) + "/" + esc(name) + "@" + esc(strings.ToLower(version))
		}
		return "pkg:huggingface/" + esc(name) + "@" + esc(strings.ToLower(version))
	}
	full := name
	if namespace != "" {
		full = namespace + "/" + name
	}
	return "pkg:generic/" + esc(full) + v
}

// purlEscape percent-encodes a purl segment: everything but letters,
// digits and ".-_~" (so an npm scope "@acme" is "%40acme").
func purlEscape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || strings.IndexByte(".-_~", ch) >= 0 {
			b.WriteByte(ch)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", ch)
	}
	return b.String()
}
