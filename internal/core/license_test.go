package core

import (
	"errors"
	"strings"
	"testing"
)

func TestLicensePolicyCheck(t *testing.T) {
	p := &LicensePolicy{Deny: []string{"AGPL-*", "SSPL-1.0", "GPL-3.0*"}}
	for _, tc := range []struct {
		licenses []string
		accepted bool
	}{
		{[]string{"MIT"}, true},
		{[]string{"agpl-3.0-only"}, false},    // case-insensitive
		{[]string{"MIT OR AGPL-3.0"}, true},   // the user may choose MIT
		{[]string{"MIT AND AGPL-3.0"}, false}, // both apply
		{[]string{"(MIT OR SSPL-1.0) AND Apache-2.0"}, true},
		{[]string{"(SSPL-1.0 OR GPL-3.0-only) AND MIT"}, false},
		{[]string{"GPL-3.0+"}, false}, // the + still names GPL-3.0
		{[]string{"GPL-2.0-only WITH Classpath-exception-2.0"}, true},
		{[]string{"MIT", "SSPL-1.0"}, true}, // several entries are alternatives (dual license)
		{[]string{"SSPL-1.0", "GNU Affero General Public License v3"}, false},
		{nil, true}, // unknown is allowed by default
		{[]string{"UNKNOWN"}, true},
		{[]string{"GNU Affero General Public License v3"}, false}, // a PyPI classifier name
		{[]string{"MIT License"}, true},
		// Spacing, case and malformed expressions do not slip past the deny list.
		{[]string{"(MIT)AND(GPL-3.0)"}, false},
		{[]string{"MIT  AND  GPL-3.0"}, false},
		{[]string{"MIT and GPL-3.0"}, false},
		{[]string{"MIT or GPL-3.0"}, true},
		{[]string{"GPL-3.0-only with Classpath-exception-2.0"}, false},
		{[]string{"MIT) AND GPL-3.0"}, false},
		{[]string{"(MIT AND GPL-3.0"}, false},
		{[]string{"MIT AND"}, false},
		{[]string{"Apache Software License"}, true},
		{[]string{"BSD License (BSD)"}, true},
		{[]string{"(GPL-3.0)"}, false},
	} {
		if got := p.Check(tc.licenses) == ""; got != tc.accepted {
			t.Errorf("Check(%q) accepted = %v, want %v (%q)", tc.licenses, got, tc.accepted, p.Check(tc.licenses))
		}
	}

	allow := &LicensePolicy{Allow: []string{"MIT", "Apache-2.0", "BSD-*"}, Deny: []string{"BSD-4-Clause"}, Unknown: LicenseUnknownQuarantine}
	for lic, want := range map[string]bool{"MIT": true, "BSD-3-Clause": true, "BSD-4-Clause": false, "MPL-2.0": false, "MPL-2.0 OR Apache-2.0": true} {
		if got := allow.Check([]string{lic}) == ""; got != want {
			t.Errorf("allow-list Check(%q) = %v, want %v", lic, got, want)
		}
	}
	if r := allow.Check(nil); r != "No license declared" {
		t.Errorf("unknown with quarantine = %q", r)
	}
	if r := allow.Check([]string{"MPL-2.0"}); !strings.Contains(r, "MPL-2.0") {
		t.Errorf("reason = %q, want the license named", r)
	}
	// A package declares what it likes: deep nesting or a huge expression is
	// refused, not parsed (it used to overflow the stack).
	deep := strings.Repeat("(", 1_000_000) + "MIT" + strings.Repeat(" AND a)", 1_000_000)
	if r := allow.Check([]string{deep}); r == "" || len(r) > 1024 {
		t.Errorf("deep expression accepted or reason too long: %d bytes", len(r))
	}
	if r := allow.Check([]string{strings.Repeat("(", 20) + "MIT AND Apache-2.0" + strings.Repeat(")", 20)}); r != "" {
		t.Errorf("modest nesting refused: %q", r)
	}
	if (&LicensePolicy{}).Active() || (*LicensePolicy)(nil).Check([]string{"AGPL-3.0"}) != "" {
		t.Error("an empty or absent policy refuses nothing")
	}
}

func TestLicensePolicyValidate(t *testing.T) {
	for name, p := range map[string]*LicensePolicy{
		"bad unknown":   {Unknown: "block"},
		"empty pattern": {Deny: []string{""}},
		"expression":    {Deny: []string{"MIT OR GPL"}},
	} {
		if err := p.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want invalid", name, err)
		}
	}
	if err := (&LicensePolicy{Deny: []string{"AGPL-*"}, Unknown: "quarantine"}).Validate(); err != nil {
		t.Error(err)
	}
}

// commercial_only refuses licenses that forbid commercial use, as many AI
// models and datasets have, alone and in expressions.
func TestLicensePolicyCommercialOnly(t *testing.T) {
	p := &LicensePolicy{CommercialOnly: true}
	if !p.Active() {
		t.Fatal("commercial_only alone is not active")
	}
	for lic, accepted := range map[string]bool{
		"cc-by-nc-4.0": false, "CC-BY-NC-SA-4.0": false, "deepfloyd-if-license": false, "apple-amlr": false,
		"MIT": true, "apache-2.0": true, "llama3.1": true, "gemma": true, "openrail": true, "cc-by-4.0": true,
		"MIT OR cc-by-nc-4.0": true, "MIT AND cc-by-nc-4.0": false,
		"cc_by_nc_4.0": false, "qwen-research": false, "mistral-research-license": false, "mnpl": false, "mrl": false,
	} {
		if got := p.Check([]string{lic}) == ""; got != accepted {
			t.Errorf("Check(%q) accepted = %v, want %v", lic, got, accepted)
		}
	}
}
