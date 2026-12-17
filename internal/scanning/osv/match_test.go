package osv

import "testing"

func TestIncludes(t *testing.T) {
	semver := Affected{Ranges: []Range{{Type: "SEMVER", Events: []Event{
		{Introduced: "0"}, {Fixed: "1.2.3"}, {Introduced: "2.0.0"}, {LastAffected: "2.4.1"},
	}}}}
	for v, want := range map[string]bool{
		"0.1.0": true, "1.2.2": true, "1.2.3": false, "1.9.0": false,
		"2.0.0": true, "2.4.1": true, "2.4.2": false, "": false,
	} {
		if got := semver.Includes("npm", v); got != want {
			t.Errorf("npm %q = %v, want %v", v, got, want)
		}
	}
	// Events out of order are sorted by version first.
	shuffled := Affected{Ranges: []Range{{Type: "ECOSYSTEM", Events: []Event{{Fixed: "3.1"}, {Introduced: "3.0"}}}}}
	if !shuffled.Includes("PyPI", "3.0.5") || shuffled.Includes("PyPI", "2.9") || shuffled.Includes("PyPI", "3.1") {
		t.Error("unordered events evaluated in the order given")
	}
	// Debian versions compare as dpkg does: an epoch outranks the rest.
	deb := Affected{Ranges: []Range{{Type: "ECOSYSTEM", Events: []Event{{Introduced: "0"}, {Fixed: "1:2.3-1"}}}}}
	if !deb.Includes("Debian:12", "9.9-1") || deb.Includes("Debian:12", "1:2.3-1") {
		t.Error("Debian range compared without dpkg's order")
	}
	// Listed versions match exactly; GIT ranges match no package version.
	listed := Affected{Versions: []string{"4.17.20"}, Ranges: []Range{{Type: "GIT", Events: []Event{{Introduced: "0"}}}}}
	if !listed.Includes("npm", "4.17.20") || listed.Includes("npm", "4.17.21") {
		t.Error("listed versions or GIT ranges matched wrongly")
	}
	limited := Affected{Ranges: []Range{{Type: "SEMVER", Events: []Event{{Introduced: "1.0.0"}, {Limit: "1.5.0"}}}}}
	if !limited.Includes("Go", "1.4.9") || limited.Includes("Go", "1.5.0") {
		t.Error("limit not applied")
	}
}

func TestNormalizeName(t *testing.T) {
	for _, c := range []struct{ eco, in, want string }{
		{"PyPI", "Django_REST.framework", "django-rest-framework"},
		{"NuGet", "Newtonsoft.Json", "newtonsoft.json"},
		{"Packagist", "Symfony/HTTP-Kernel", "symfony/http-kernel"},
		{"npm", "@Acme/UI", "@Acme/UI"},
		{"Debian:12", "OpenSSL", "OpenSSL"},
	} {
		if got := NormalizeName(c.eco, c.in); got != c.want {
			t.Errorf("NormalizeName(%s, %s) = %s, want %s", c.eco, c.in, got, c.want)
		}
	}
}
