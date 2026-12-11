package pkginfo

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/ismoilovdevml/hangar/internal/formats/rubygems"
)

// composer reads composer.json from the archive, at its root or in its one
// top directory (GitHub zipballs).
func (x *extraction) composer(ctx context.Context) {
	a := x.assetBySuffix(ctx, ".zip")
	if a == nil {
		return
	}
	zr, closer, ok := x.openZip(ctx, a)
	if !ok {
		return
	}
	defer closer.Close()
	var manifest []byte
	for _, f := range zr.File {
		dir, file, nested := strings.Cut(f.Name, "/")
		if f.Name == "composer.json" || (nested && dir != "" && file == "composer.json") {
			manifest, _ = readZipFile(f, maxMember)
			break
		}
	}
	if manifest == nil {
		return
	}
	var m struct {
		Description string          `json:"description"`
		Homepage    string          `json:"homepage"`
		Keywords    []string        `json:"keywords"`
		License     json.RawMessage `json:"license"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		x.s.log.WarnContext(ctx, "extract package info: composer.json", "component", x.c.ID, "error", err)
		return
	}
	x.setDescription(m.Description)
	x.setHomepage(m.Homepage)
	x.addKeywords(m.Keywords...)
	// A string, or a list of alternatives (a dual license).
	var one string
	var many []string
	switch {
	case json.Unmarshal(m.License, &one) == nil:
		x.addLicense(one)
	case json.Unmarshal(m.License, &many) == nil:
		for _, l := range many {
			x.addLicense(l)
		}
	}
}

// gem reads the gemspec in the .gem file's metadata.gz.
func (x *extraction) gem(ctx context.Context) {
	a := x.assetBySuffix(ctx, ".gem")
	if a == nil {
		return
	}
	rc, ok := x.open(ctx, a)
	if !ok {
		return
	}
	defer rc.Close()
	s, err := rubygems.ReadSummary(rc)
	if err != nil {
		x.s.log.WarnContext(ctx, "extract package info: gem metadata", "component", x.c.ID, "error", err)
		return
	}
	x.setDescription(s.Summary)
	x.setHomepage(s.Homepage)
	for _, l := range s.Licenses {
		x.addLicense(l)
	}
}
