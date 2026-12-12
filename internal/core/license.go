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
	// CommercialOnly refuses licenses that forbid commercial use: the
	// Creative Commons NonCommercial family (CC-BY-NC-4.0, ...) many AI
	// models and datasets are published under, and other research-only
	// model licenses.
	CommercialOnly bool `json:"commercial_only,omitempty" yaml:"commercial_only,omitempty"`
}

// nonCommercial are license identifiers (lower case, '*' matches) that
// forbid commercial use.
var nonCommercial = []string{
	"cc-by-nc*", "cc-nc*", "*-nc-*", "*-nc", "deepfloyd-if-license", "apple-amlr", "apple-ascl",
	"cc-by-nc-sa*", "cc-by-nc-nd*", "research-only*", "*-research-only*", "*noncommercial*", "*non-commercial*",
	// Model licenses for research use: Qwen's and Mistral's research
	// licenses, the Mistral Non-Production License.
	"*-research", "*-research-license*", "mrl", "mnpl*", "mistral-ai-non-production*",
}

// NonCommercial reports a license identifier that forbids commercial use.
// Underscores and spaces count as hyphens ("cc_by_nc_4.0").
func NonCommercial(id string) bool {
	id = strings.NewReplacer("_", "-", " ", "-").Replace(strings.ToLower(strings.TrimSpace(id)))
	for _, p := range nonCommercial {
		if glob(p, id) {
			return true
		}
	}
	return false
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
	return p != nil && (len(p.Deny) > 0 || len(p.Allow) > 0 || p.Unknown == LicenseUnknownQuarantine || p.CommercialOnly)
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
	reason := strings.Join(declared, ", ")
	if len(reason) > 200 {
		reason = strings.ToValidUTF8(reason[:200], "") + "…"
	}
	return "License not accepted: " + reason
}

// acceptsExpr evaluates an SPDX expression: OR binds looser than AND,
// parentheses group, "X WITH exception" is X; operators in any case. A
// license name of several words without operators ("Apache Software
// License", "(GPL-3.0)") is one identifier. An expression that does not parse
// (unbalanced parentheses, a missing operand) is not accepted.
func (p *LicensePolicy) acceptsExpr(expr string) bool {
	// Real expressions are short; a long or deeply nested one (a package
	// can declare anything) is not accepted rather than parsed.
	if len(expr) > maxLicenseExpr {
		return false
	}
	toks := licenseTokens(expr)
	structured := false
	var words []string
	for _, t := range toks {
		if licenseOperator(t) != "" {
			structured = true
		}
		if t != "(" && t != ")" {
			words = append(words, t)
		}
	}
	if !structured {
		// A name, perhaps with a parenthesised abbreviation ("BSD License
		// (BSD)") or wrapped in parentheses ("(GPL-3.0)").
		return p.acceptsID(strings.Join(words, " "))
	}
	ps := &licenseParser{toks: toks, p: p}
	ok := ps.or()
	return ps.err == nil && ps.pos == len(toks) && ok
}

// Limits on the expressions evaluated.
const (
	maxLicenseExpr  = 4096 // bytes
	maxLicenseDepth = 32   // nested parentheses
)

// licenseTokens splits an expression into parentheses and words.
func licenseTokens(expr string) []string {
	var out []string
	word := strings.Builder{}
	flush := func() {
		if word.Len() > 0 {
			out = append(out, word.String())
			word.Reset()
		}
	}
	for _, r := range expr {
		switch r {
		case '(', ')':
			flush()
			out = append(out, string(r))
		case ' ', '\t', '\n', '\r':
			flush()
		default:
			word.WriteRune(r)
		}
	}
	flush()
	return out
}

func licenseOperator(t string) string {
	switch strings.ToUpper(t) {
	case "AND", "OR", "WITH":
		return strings.ToUpper(t)
	}
	return ""
}

// licenseParser is a recursive descent parser of SPDX expressions that
// evaluates them against a policy as it goes.
type licenseParser struct {
	toks  []string
	pos   int
	depth int
	p     *LicensePolicy
	err   error
}

func (ps *licenseParser) peek() string {
	if ps.pos < len(ps.toks) {
		return ps.toks[ps.pos]
	}
	return ""
}

func (ps *licenseParser) fail() bool {
	if ps.err == nil {
		ps.err = fmt.Errorf("malformed license expression")
	}
	return false
}

// or := and { OR and }
func (ps *licenseParser) or() bool {
	ok := ps.and()
	for ps.err == nil && licenseOperator(ps.peek()) == "OR" {
		ps.pos++
		if ps.and() {
			ok = true
		}
	}
	return ok
}

// and := atom { AND atom }
func (ps *licenseParser) and() bool {
	ok := ps.atom()
	for ps.err == nil && licenseOperator(ps.peek()) == "AND" {
		ps.pos++
		if !ps.atom() {
			ok = false
		}
	}
	return ok
}

// atom := "(" or ")" | id [ WITH id ]
func (ps *licenseParser) atom() bool {
	t := ps.peek()
	switch {
	case t == "(":
		if ps.depth >= maxLicenseDepth {
			return ps.fail()
		}
		ps.pos++
		ps.depth++
		ok := ps.or()
		ps.depth--
		if ps.peek() != ")" {
			return ps.fail()
		}
		ps.pos++
		return ok
	case t == "" || t == ")" || licenseOperator(t) != "":
		return ps.fail()
	}
	ps.pos++
	if licenseOperator(ps.peek()) == "WITH" {
		ps.pos++
		if e := ps.peek(); e == "" || e == "(" || e == ")" || licenseOperator(e) != "" {
			return ps.fail()
		}
		ps.pos++
	}
	return ps.p.acceptsID(t)
}

func (p *LicensePolicy) acceptsID(id string) bool {
	id = strings.TrimSuffix(id, "+")
	if p.CommercialOnly && NonCommercial(id) {
		return false
	}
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
