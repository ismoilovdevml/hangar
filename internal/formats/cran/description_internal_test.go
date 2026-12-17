package cran

import (
	"strings"
	"testing"
)

func TestParseDescription(t *testing.T) {
	d, err := parseDescription(strings.NewReader("Package: caf\xe9R\r\nVersion: 1.0-2\r\nAuthor: Ren\xe9 M.\r\nImports:\r\n    stats,\r\n\tutils\r\n\r\nPackage: ignored\n"))
	if err != nil {
		t.Fatal(err)
	}
	if d["Imports"] != "stats, utils" || d["Author"] != "René M." || d["Version"] != "1.0-2" || d["Package"] != "caféR" {
		t.Fatalf("parsed = %q", d)
	}
	for _, bad := range []string{"", "  continued first\n", "Version: 1.0\n", "Package x\nVersion: 1.0\n"} {
		if _, err := parseDescription(strings.NewReader(bad)); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestParsePath(t *testing.T) {
	for p, ok := range map[string]bool{
		"src/contrib/PACKAGES":                                    true,
		"src/contrib/PACKAGES.gz":                                 true,
		"bin/windows/contrib/4.4/PACKAGES.rds":                    true,
		"bin/macosx/contrib/4.3/PACKAGES":                         true,
		"src/contrib/Archive/jsonlite/jsonlite_1.8.0.tar.gz":      true,
		"src/contrib/Meta/archive.rds":                            true,
		"src/contrib/Archive/jsonlite/httr_1.4.7.tar.gz":          false,
		"src/contrib/jsonlite_1.8.0.zip":                          false,
		"bin/windows/contrib/4/x_1.0.zip":                         false,
		"bin/linux/contrib/4.4/PACKAGES":                          false,
		"src/contrib/a_1.0.tar.gz":                                false, // one-letter name
		"src/contrib/jsonlite_1.tar.gz":                           false, // one-part version
		"src/contrib/Meta/../PACKAGES":                            false,
		"bin/macosx/big-sur-arm64/contrib/4.4/arrow_17.0.0.1.tgz": true,
	} {
		if _, got := parsePath(p); got != ok {
			t.Errorf("parsePath(%q) = %v, want %v", p, got, ok)
		}
	}
}
