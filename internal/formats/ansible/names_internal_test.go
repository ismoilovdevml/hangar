package ansible

import (
	"sort"
	"strings"
	"testing"
)

func TestValidName(t *testing.T) {
	for _, s := range []string{"a", "acme", "community", "my_ns", "a1", "x" + strings.Repeat("y", 63)} {
		if !ValidName(s) {
			t.Errorf("ValidName(%q) = false", s)
		}
	}
	for _, s := range []string{"", "Acme", "1acme", "_acme", "my__ns", "a-b", "a.b", "x" + strings.Repeat("y", 64)} {
		if ValidName(s) {
			t.Errorf("ValidName(%q) = true", s)
		}
	}
}

func TestParseArtifactFile(t *testing.T) {
	for file, want := range map[string][3]string{
		"acme-tools-1.0.0.tar.gz":                {"acme", "tools", "1.0.0"},
		"my_ns-my_coll-2.1.0-rc.1+b.2.tar.gz":    {"my_ns", "my_coll", "2.1.0-rc.1+b.2"},
		"community-general-10.0.0-beta-1.tar.gz": {"community", "general", "10.0.0-beta-1"},
	} {
		ns, name, v, ok := parseArtifactFile(file)
		if !ok || [3]string{ns, name, v} != want {
			t.Errorf("parseArtifactFile(%q) = %q %q %q %v", file, ns, name, v, ok)
		}
		if ArtifactFile(ns, name, v) != file {
			t.Errorf("ArtifactFile round trip of %q", file)
		}
	}
	for _, file := range []string{"acme-tools.tar.gz", "acme-tools-1.0.tar.gz", "Acme-tools-1.0.0.tar.gz", "acme-tools-1.0.0.tgz", "acme--tools-1.0.0.tar.gz", "-tools-1.0.0.tar.gz"} {
		if _, _, _, ok := parseArtifactFile(file); ok {
			t.Errorf("parseArtifactFile(%q) accepted", file)
		}
	}
}

func TestVersionOrder(t *testing.T) {
	vs := []string{"1.0.0", "1.0.0-rc.1", "1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-beta.2", "1.0.0-beta.11", "0.9.0", "1.10.0", "1.2.0", "not-semver"}
	sort.Slice(vs, func(i, j int) bool { return compareVersions(vs[i], vs[j]) < 0 })
	if got := strings.Join(vs, ","); got != "not-semver,0.9.0,1.0.0-alpha,1.0.0-alpha.1,1.0.0-beta.2,1.0.0-beta.11,1.0.0-rc.1,1.0.0,1.2.0,1.10.0" {
		t.Errorf("order = %s", got)
	}
	if compareVersions("1.0.0+a", "1.0.0+b") != 0 {
		t.Error("build metadata takes part in ordering")
	}
}
