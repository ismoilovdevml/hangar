package scanning

import (
	"slices"
	"testing"
)

// TestFormatsWithoutAdvisoryDatabase: formats OSV has no ecosystem for are
// not scanned and say why.
func TestFormatsWithoutAdvisoryDatabase(t *testing.T) {
	for _, f := range []string{"ansible", "helm", "raw", "terraform"} {
		if e, ok := Ecosystem(f); ok {
			t.Errorf("Ecosystem(%s) = %q, want none", f, e)
		}
		if slices.Contains(withImages(true), f) {
			t.Errorf("%s is listed as scanned", f)
		}
		if got, want := UnsupportedReason(f), "no advisory database for "+f+" packages"; got != want {
			t.Errorf("UnsupportedReason(%s) = %q, want %q", f, got, want)
		}
	}
}
