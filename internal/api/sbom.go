package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/scanning"
	"github.com/ismoilovdevml/hangar/internal/version"
)

// ImageSBOMs generates SBOMs of container images (the image scanner).
type ImageSBOMs interface {
	ImageSBOM(ctx context.Context, repo *core.Repository, c *core.Component, format, platform string) (*scanning.SBOM, error)
}

var _ ImageSBOMs = (*scanning.Service)(nil)

const (
	mediaCycloneDX = "application/vnd.cyclonedx+json"
	mediaSPDX      = "application/spdx+json"
	// maxSBOMAssets bounds the files listed in a package SBOM.
	maxSBOMAssets = 500
)

// getComponentSBOM serves GET /components/{id}/sbom: for a container image
// the image scanner's inventory of its packages (CycloneDX or SPDX), for
// any other version a CycloneDX document describing the package itself.
func (a *API) getComponentSBOM(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	c, repo, err := a.readableComponent(ctx, chi.URLParam(r, "id"))
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	format := r.URL.Query().Get("format")
	switch format {
	case "", "cyclonedx":
		format = "cyclonedx"
	case "spdx", "spdx-json":
		format = "spdx-json"
	default:
		a.writeErr(w, r, fmt.Errorf("format %q: use cyclonedx or spdx: %w", format, core.ErrInvalid))
		return
	}
	name := strings.NewReplacer("/", "_", "@", "_", ":", "_").Replace(componentLabel(c))
	if c.Format == "docker" || repo.Format == "docker" {
		if a.ImageSBOMs == nil {
			a.writeErr(w, r, notImplemented("image SBOMs"))
			return
		}
		sb, err := a.ImageSBOMs.ImageSBOM(ctx, repo, c, format, r.URL.Query().Get("platform"))
		if err != nil {
			a.writeErr(w, r, err)
			return
		}
		ct := mediaCycloneDX
		if format == "spdx-json" {
			ct = mediaSPDX
		}
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+sbomSuffix(format)+`"`)
		w.Header().Set("X-Hangar-Sbom-Digest", sb.Digest)
		if sb.Platform != "" {
			w.Header().Set("X-Hangar-Sbom-Platform", sb.Platform)
		}
		_, _ = w.Write(sb.Document) //nolint:gosec // G705: the scanner's JSON document, served as JSON for download
		return
	}
	if format != "cyclonedx" {
		a.writeErr(w, r, fmt.Errorf("SPDX documents are generated for container images; ask for cyclonedx: %w", core.ErrInvalid))
		return
	}
	bom, err := a.packageBOM(ctx, repo, c)
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+sbomSuffix(format)+`"`)
	w.Header().Set("Content-Type", mediaCycloneDX)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(bom)
}

func sbomSuffix(format string) string {
	if format == "spdx-json" {
		return ".spdx.json"
	}
	return ".cdx.json"
}

func componentLabel(c *core.Component) string {
	return core.Coordinates{Namespace: c.Namespace, Name: c.Name, Version: c.Version}.String()
}

// CycloneDX 1.6 documents (the subset Hangar writes).
type cdxBOM struct {
	BOMFormat    string         `json:"bomFormat"`
	SpecVersion  string         `json:"specVersion"`
	SerialNumber string         `json:"serialNumber"`
	Version      int            `json:"version"`
	Metadata     cdxMetadata    `json:"metadata"`
	Components   []cdxComponent `json:"components"`
}

type cdxMetadata struct {
	Timestamp string       `json:"timestamp"`
	Tools     cdxTools     `json:"tools"`
	Component cdxComponent `json:"component"`
}

type cdxTools struct {
	Components []cdxComponent `json:"components"`
}

type cdxComponent struct {
	Type               string           `json:"type"`
	BOMRef             string           `json:"bom-ref,omitempty"`
	Group              string           `json:"group,omitempty"`
	Name               string           `json:"name"`
	Version            string           `json:"version,omitempty"`
	Description        string           `json:"description,omitempty"`
	PURL               string           `json:"purl,omitempty"`
	Hashes             []cdxHash        `json:"hashes,omitempty"`
	Licenses           []cdxLicense     `json:"licenses,omitempty"`
	ExternalReferences []cdxExternalRef `json:"externalReferences,omitempty"`
}

type cdxHash struct {
	Alg     string `json:"alg"`
	Content string `json:"content"`
}

type cdxLicense struct {
	License    *cdxLicenseID `json:"license,omitempty"`
	Expression string        `json:"expression,omitempty"`
}

type cdxLicenseID struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
}

type cdxExternalRef struct {
	Type string `json:"type"`
	URL  string `json:"url"`
}

// packageBOM describes version c: its package URL, licenses, description
// and files with their hashes.
func (a *API) packageBOM(ctx context.Context, repo *core.Repository, c *core.Component) (*cdxBOM, error) {
	page, err := a.Deps.Components.ListAssets(ctx, core.AssetQuery{RepositoryID: repo.ID, ComponentID: c.ID, Limit: maxSBOMAssets})
	if err != nil {
		return nil, err
	}
	purl := packageURL(repo.Format, c)
	main := cdxComponent{Type: "library", BOMRef: purl, Name: c.Name, Version: c.Version, PURL: purl}
	if repo.Format == "maven" || repo.Format == "npm" {
		main.Group = c.Namespace
	} else if c.Namespace != "" {
		main.Name = c.Namespace + "/" + c.Name
	}
	if a.PackageInfo != nil {
		if info, err := a.PackageInfo.Info(ctx, repo, c); err == nil {
			main.Description = info.Description
			for _, l := range info.Licenses {
				main.Licenses = append(main.Licenses, cdxLicenseOf(l))
			}
			if info.Homepage != "" {
				main.ExternalReferences = append(main.ExternalReferences, cdxExternalRef{Type: "website", URL: info.Homepage})
			}
		}
	}
	if len(main.Licenses) == 0 {
		if l, ok := c.Attributes["license"].(string); ok && strings.TrimSpace(l) != "" {
			main.Licenses = append(main.Licenses, cdxLicenseOf(l))
		}
	}
	var files []cdxComponent
	for _, as := range page.Items {
		f := cdxComponent{Type: "file", BOMRef: "file:" + as.Path, Name: as.Path, Hashes: cdxHashes(as)}
		files = append(files, f)
		if len(page.Items) == 1 || main.Hashes == nil && as.Kind == core.AssetContent {
			main.Hashes = f.Hashes
		}
	}
	if files == nil {
		files = []cdxComponent{}
	}
	var serial [16]byte
	_, _ = rand.Read(serial[:])
	serial[6] = serial[6]&0x0f | 0x40
	serial[8] = serial[8]&0x3f | 0x80
	h := hex.EncodeToString(serial[:])
	return &cdxBOM{
		BOMFormat: "CycloneDX", SpecVersion: "1.6", Version: 1,
		SerialNumber: "urn:uuid:" + h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:],
		Metadata: cdxMetadata{
			Timestamp: time.Now().UTC().Format(time.RFC3339),
			Tools:     cdxTools{Components: []cdxComponent{{Type: "application", Name: "hangar", Version: version.Get().Version}}},
			Component: main,
		},
		Components: files,
	}, nil
}

func cdxHashes(as *core.Asset) []cdxHash {
	var out []cdxHash
	for _, alg := range []struct{ key, name string }{{"sha256", "SHA-256"}, {"sha512", "SHA-512"}, {"sha1", "SHA-1"}, {"md5", "MD5"}} {
		v := as.Checksums[alg.key]
		if alg.key == "sha256" && v == "" && as.BlobDigest.Algorithm() == core.AlgorithmSHA256 {
			v = as.BlobDigest.Hex()
		}
		if v != "" {
			out = append(out, cdxHash{Alg: alg.name, Content: v})
		}
	}
	return out
}

// cdxLicenseOf renders a declared license: an SPDX expression, an
// identifier, or a free-form name.
func cdxLicenseOf(l string) cdxLicense {
	l = strings.TrimSpace(l)
	switch {
	case strings.Contains(l, " OR ") || strings.Contains(l, " AND ") || strings.Contains(l, " WITH "):
		return cdxLicense{Expression: l}
	case l != "" && !strings.ContainsAny(l, " :/()"):
		return cdxLicense{License: &cdxLicenseID{ID: l}}
	default:
		return cdxLicense{License: &cdxLicenseID{Name: l}}
	}
}

// packageURL is the purl (github.com/package-url/purl-spec) of version c of
// a format; formats without a purl type get pkg:generic.
func packageURL(format string, c *core.Component) string {
	esc := purlEscape
	v := "@" + esc(c.Version)
	switch format {
	case "npm":
		if c.Namespace != "" {
			return "pkg:npm/" + esc(c.Namespace) + "/" + esc(c.Name) + v
		}
		return "pkg:npm/" + esc(c.Name) + v
	case "pypi":
		return "pkg:pypi/" + esc(strings.ToLower(strings.NewReplacer("_", "-", ".", "-").Replace(c.Name))) + v
	case "maven":
		return "pkg:maven/" + esc(c.Namespace) + "/" + esc(c.Name) + v
	case "nuget":
		return "pkg:nuget/" + esc(c.Name) + v
	case "cargo":
		return "pkg:cargo/" + esc(c.Name) + v
	case "go":
		parts := strings.Split(strings.Trim(c.Namespace+"/"+c.Name, "/"), "/")
		for i := range parts {
			parts[i] = esc(parts[i])
		}
		return "pkg:golang/" + strings.Join(parts, "/") + v
	case "rpm":
		return "pkg:rpm/" + esc(c.Name) + v
	case "apt":
		return "pkg:deb/" + esc(c.Name) + v
	case "helm":
		return "pkg:helm/" + esc(c.Name) + v
	}
	name := c.Name
	if c.Namespace != "" {
		name = c.Namespace + "/" + c.Name
	}
	return "pkg:generic/" + esc(name) + v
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
