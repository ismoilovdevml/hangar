package core

import (
	"fmt"
	"strings"
)

// LicensePolicy is RepoConfig.LicensePolicy: which licenses a repository
// accepts. A version it does not accept is quarantined (source "license"),
// and released again when the policy changes to accept it.
//
// Licenses are SPDX identifiers or expressions as packages declare them
// ("MIT", "Apache-2.0 OR MIT", "GPL-2.0-only WITH Classpath-exception-2.0").
// An OR expression is accepted when one alternative is, an AND expression
// when all its parts are; the identifier before WITH decides. Patterns
// match identifiers case-insensitively with '*' for any run of characters:
// "AGPL-*", "GPL-3.0*".
type LicensePolicy struct {
	// Deny lists licenses that are never accepted.
	Deny []string `json:"deny,omitempty" yaml:"deny,omitempty"`
	// Allow, when set, is the only licenses accepted (deny still wins).
	Allow []string `json:"allow,omitempty" yaml:"allow,omitempty"`
	// Unknown decides versions that declare no license: "allow" (default)
	// or "quarantine".
	Unknown string `json:"unknown,omitempty" yaml:"unknown,omitempty"`
}

// Unknown license decisions.
const (
	LicenseUnknownAllow      = "allow"
	LicenseUnknownQuarantine = "quarantine"
)

// Validate checks the policy; nil is a valid (absent) policy.
func (p *LicensePolicy) Validate() error {
	if p == nil {
		return nil
	}
	switch p.Unknown {
	case "", LicenseUnknownAllow, LicenseUnknownQuarantine:
	default:
		return fmt.Errorf("license_policy.unknown %q: use allow or quarantine: %w", p.Unknown, ErrInvalid)
	}
	for _, list := range [][]string{p.Deny, p.Allow} {
		if len(list) > MaxRoutingPatterns {
			return fmt.Errorf("license_policy: at most %d patterns per list: %w", MaxRoutingPatterns, ErrInvalid)
		}
		for _, s := range list {
			if strings.TrimSpace(s) == "" || len(s) > MaxRoutingPatternLn || strings.ContainsAny(s, " ()") {
				return fmt.Errorf("license_policy: %q is not a license pattern (an SPDX identifier, '*' allowed): %w", s, ErrInvalid)
			}
		}
	}
	return nil
}

// Active reports whether the policy can refuse anything.
func (p *LicensePolicy) Active() bool {
	return p != nil && (len(p.Deny) > 0 || len(p.Allow) > 0 || p.Unknown == LicenseUnknownQuarantine)
}

// Check decides a version declaring licenses (identifiers or expressions).
// Several entries are alternatives, as Maven <licenses>, npm's legacy
// "licenses" and PyPI classifiers list a dual license: the version is
// accepted when one entry is. It returns "" when the version is accepted,
// else why not.
func (p *LicensePolicy) Check(licenses []string) string {
	if !p.Active() {
		return ""
	}
	var declared []string
	for _, l := range licenses {
		if l = strings.TrimSpace(l); l != "" && !strings.EqualFold(l, "UNKNOWN") && !strings.EqualFold(l, "NOASSERTION") {
			declared = append(declared, l)
		}
	}
	if len(declared) == 0 {
		if p.Unknown == LicenseUnknownQuarantine {
			return "No license declared"
		}
		return ""
	}
	for _, expr := range declared {
		if p.acceptsExpr(spdxName(expr)) {
			return ""
		}
	}
	return "License not accepted: " + strings.Join(declared, ", ")
}

// acceptsExpr evaluates an SPDX expression: OR binds looser than AND,
// parentheses group, "X WITH exception" is X.
func (p *LicensePolicy) acceptsExpr(expr string) bool {
	expr = strings.TrimSpace(expr)
	for strings.HasPrefix(expr, "(") && strings.HasSuffix(expr, ")") && balanced(expr[1:len(expr)-1]) {
		expr = strings.TrimSpace(expr[1 : len(expr)-1])
	}
	if alts := splitTop(expr, "OR"); len(alts) > 1 {
		for _, a := range alts {
			if p.acceptsExpr(a) {
				return true
			}
		}
		return false
	}
	if parts := splitTop(expr, "AND"); len(parts) > 1 {
		for _, a := range parts {
			if !p.acceptsExpr(a) {
				return false
			}
		}
		return true
	}
	if id, _, ok := strings.Cut(expr, " WITH "); ok {
		expr = id
	}
	return p.acceptsID(strings.TrimSpace(expr))
}

func (p *LicensePolicy) acceptsID(id string) bool {
	id = strings.TrimSuffix(id, "+")
	for _, d := range p.Deny {
		if glob(strings.ToLower(d), strings.ToLower(id)) {
			return false
		}
	}
	if len(p.Allow) == 0 {
		return true
	}
	for _, a := range p.Allow {
		if glob(strings.ToLower(a), strings.ToLower(id)) {
			return true
		}
	}
	return false
}

// splitTop splits expr at the operator op (surrounded by spaces) outside
// parentheses, case-insensitively.
func splitTop(expr, op string) []string {
	var out []string
	depth, start := 0, 0
	upper := strings.ToUpper(expr)
	sep := " " + op + " "
	for i := 0; i < len(expr); i++ {
		switch expr[i] {
		case '(':
			depth++
		case ')':
			depth--
		default:
			if depth == 0 && strings.HasPrefix(upper[i:], sep) {
				out = append(out, expr[start:i])
				start = i + len(sep)
				i += len(sep) - 1
			}
		}
	}
	return append(out, expr[start:])
}

// balanced reports whether the parentheses of s pair up.
func balanced(s string) bool {
	depth := 0
	for _, c := range s {
		switch c {
		case '(':
			depth++
		case ')':
			if depth--; depth < 0 {
				return false
			}
		}
	}
	return depth == 0
}

// licenseNames maps license names packages often declare instead of SPDX
// identifiers (PyPI classifiers, Maven POM names) to the identifier.
var licenseNames = map[string]string{
	"mit license":                              "MIT",
	"the mit license":                          "MIT",
	"apache license 2.0":                       "Apache-2.0",
	"apache license, version 2.0":              "Apache-2.0",
	"the apache license, version 2.0":          "Apache-2.0",
	"the apache software license, version 2.0": "Apache-2.0",
	"apache 2.0":                               "Apache-2.0",
	"apache-2":                                 "Apache-2.0",
	"bsd license":                              "BSD-3-Clause",
	"isc license (iscl)":                       "ISC",
	"mozilla public license 2.0 (mpl 2.0)":     "MPL-2.0",
	"gnu affero general public license v3":     "AGPL-3.0",
	"gnu affero general public license v3 or later (agplv3+)": "AGPL-3.0-or-later",
	"gnu general public license v2 (gplv2)":                   "GPL-2.0",
	"gnu general public license v3 (gplv3)":                   "GPL-3.0",
	"gnu general public license v2 or later (gplv2+)":         "GPL-2.0-or-later",
	"gnu general public license v3 or later (gplv3+)":         "GPL-3.0-or-later",
	"gnu lesser general public license v2 (lgplv2)":           "LGPL-2.0",
	"gnu lesser general public license v3 (lgplv3)":           "LGPL-3.0",
	"server side public license":                              "SSPL-1.0",
	"public domain":                                           "LicenseRef-Public-Domain",
}

// spdxName returns the SPDX identifier for a known license name, else s.
func spdxName(s string) string {
	if id, ok := licenseNames[strings.ToLower(s)]; ok {
		return id
	}
	return s
}
