package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime"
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
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name + sbomSuffix(format)}))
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
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name + sbomSuffix(format)}))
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
	Pedigree           *cdxPedigree     `json:"pedigree,omitempty"`
	ModelCard          *cdxModelCard    `json:"modelCard,omitempty"`
}

// cdxPedigree names what a component derives from (a fine-tuned model's
// base model).
type cdxPedigree struct {
	Ancestors []cdxComponent `json:"ancestors,omitempty"`
	Notes     string         `json:"notes,omitempty"`
}

// cdxModelCard is the model card of a machine-learning-model component.
type cdxModelCard struct {
	ModelParameters *cdxModelParameters `json:"modelParameters,omitempty"`
	Properties      []cdxProperty       `json:"properties,omitempty"`
}

type cdxModelParameters struct {
	Task     string   `json:"task,omitempty"`
	Datasets []cdxRef `json:"datasets,omitempty"`
}

type cdxRef struct {
	Ref string `json:"ref"`
}

type cdxProperty struct {
	Name  string `json:"name"`
	Value string `json:"value"`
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
	purl := core.PackageURL(repo.Format, c.Namespace, c.Name, c.Version)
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
		// attributes.license is one license or a list of them.
		var declared []string
		switch l := c.Attributes["license"].(type) {
		case string:
			declared = append(declared, l)
		case []any:
			for _, x := range l {
				if s, ok := x.(string); ok {
					declared = append(declared, s)
				}
			}
		case []string:
			declared = l
		}
		for _, l := range declared {
			if strings.TrimSpace(l) != "" {
				main.Licenses = append(main.Licenses, cdxLicenseOf(l))
			}
		}
	}
	var files []cdxComponent
	for _, as := range page.Items {
		f := cdxComponent{Type: "file", BOMRef: "file:" + as.Path, Name: as.Path, Hashes: cdxHashes(as)}
		files = append(files, f)
		// A package's hash is its file's; a model of many files (weights,
		// README, configuration) has no one file to stand for it.
		if repo.Format != "huggingface" && (len(page.Items) == 1 || main.Hashes == nil && as.Kind == core.AssetContent) {
			main.Hashes = f.Hashes
		}
	}
	if files == nil {
		files = []cdxComponent{}
	}
	if repo.Format == "huggingface" {
		files = append(hfMLBOM(c, &main), files...)
	}
	if repo.Format == "maven" {
		files = append(files, embeddedLibraries(c)...)
	}
	if repo.Format == "mlflow" {
		main.Type = "machine-learning-model"
		files = append(files, pythonRequirements(c)...)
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

// pythonRequirements are the pinned Python requirements of an MLflow run or
// model (python_requirements: name==version from requirements.txt and
// conda.yaml), as library components, as the scanner checks them.
func pythonRequirements(c *core.Component) []cdxComponent {
	var out []cdxComponent
	list, _ := c.Attributes["python_requirements"].([]any)
	for _, x := range list {
		s, _ := x.(string)
		name, version, ok := strings.Cut(s, "==")
		if !ok || name == "" || version == "" {
			continue
		}
		purl := core.PackageURL("pypi", "", name, version)
		out = append(out, cdxComponent{Type: "library", BOMRef: purl, Name: name, Version: version, PURL: purl})
	}
	return out
}

// embeddedLibraries are the Maven artifacts a fat jar carries inside it
// (the "embedded" attribute: group:artifact:version from the jar's
// pom.properties files), as library components: a Spark assembly's SBOM
// lists the libraries shaded into it, as the scanner checks them.
func embeddedLibraries(c *core.Component) []cdxComponent {
	var gavs []string
	switch l := c.Attributes["embedded"].(type) {
	case []string:
		gavs = l
	case []any:
		for _, x := range l {
			if s, ok := x.(string); ok {
				gavs = append(gavs, s)
			}
		}
	}
	var out []cdxComponent
	for _, gav := range gavs {
		parts := strings.Split(gav, ":")
		if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
			continue
		}
		purl := core.PackageURL("maven", parts[0], parts[1], parts[2])
		out = append(out, cdxComponent{Type: "library", BOMRef: purl, Group: parts[0], Name: parts[1], Version: parts[2], PURL: purl,
			Description: "embedded in " + c.Name + "-" + c.Version})
	}
	return out
}

// hfMLBOM makes the component of a Hugging Face version an ML-BOM
// component (CycloneDX 1.6): a machine-learning-model, or data for a
// dataset, whose model card names its task and the datasets it was
// trained on, and whose pedigree names the models it derives from, as the
// Hub's tags record them (dataset:org/name, base_model[:relation]:org/name).
// It returns the datasets as data components for the document.
func hfMLBOM(c *core.Component, main *cdxComponent) []cdxComponent {
	if c.Attributes["kind"] == "dataset" {
		main.Type = "data"
		main.PURL = "" // the purl type is for models
		main.BOMRef = "dataset:" + main.Name
		return nil
	}
	main.Type = "machine-learning-model"
	card := &cdxModelCard{ModelParameters: &cdxModelParameters{}}
	if s, ok := c.Attributes["pipeline_tag"].(string); ok {
		card.ModelParameters.Task = s
	}
	for _, k := range []string{"library_name", "gated"} {
		if s, ok := c.Attributes[k].(string); ok && s != "" {
			card.Properties = append(card.Properties, cdxProperty{Name: "huggingface:" + k, Value: s})
		}
	}
	var datasets []cdxComponent
	seen := map[string]bool{}
	var notes []string
	tags, _ := c.Attributes["tags"].([]any)
	for _, t := range tags {
		tag, _ := t.(string)
		if ds, ok := strings.CutPrefix(tag, "dataset:"); ok && ds != "" && !seen["d:"+ds] {
			seen["d:"+ds] = true
			datasets = append(datasets, cdxComponent{Type: "data", BOMRef: "dataset:" + ds, Name: ds})
			card.ModelParameters.Datasets = append(card.ModelParameters.Datasets, cdxRef{Ref: "dataset:" + ds})
			continue
		}
		base, ok := strings.CutPrefix(tag, "base_model:")
		if !ok {
			continue
		}
		relation := ""
		if rel, id, ok := strings.Cut(base, ":"); ok {
			relation, base = rel, id
		}
		if base == "" || strings.Count(base, "/") > 1 {
			continue
		}
		if relation != "" {
			notes = append(notes, relationNote(relation)+" "+base)
		}
		if seen["m:"+base] {
			continue
		}
		seen["m:"+base] = true
		org, name, _ := strings.Cut(base, "/")
		if name == "" {
			org, name = "", org
		}
		purl := strings.TrimSuffix(core.PackageURL("huggingface", org, name, ""), "@")
		if main.Pedigree == nil {
			main.Pedigree = &cdxPedigree{}
		}
		main.Pedigree.Ancestors = append(main.Pedigree.Ancestors, cdxComponent{Type: "machine-learning-model", Name: base, PURL: purl})
	}
	if main.Pedigree != nil && len(notes) > 0 {
		main.Pedigree.Notes = strings.Join(notes, "; ")
	}
	if card.ModelParameters.Task == "" && card.ModelParameters.Datasets == nil {
		card.ModelParameters = nil
	}
	if card.ModelParameters != nil || card.Properties != nil {
		main.ModelCard = card
	}
	return datasets
}

// relationNote words a Hub base_model relation.
func relationNote(relation string) string {
	switch relation {
	case "finetune":
		return "fine-tuned from"
	case "quantized":
		return "quantized from"
	case "adapter":
		return "an adapter of"
	case "merge":
		return "merged from"
	}
	return relation + " of"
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

// cdxLicenseOf renders a declared license: an SPDX expression, an SPDX
// identifier in its exact spelling, or a name (a license that is not on the
// SPDX list, such as a model license, "llama3").
func cdxLicenseOf(l string) cdxLicense {
	l = strings.TrimSpace(l)
	switch {
	case strings.Contains(l, " OR ") || strings.Contains(l, " AND ") || strings.Contains(l, " WITH "):
		return cdxLicense{Expression: l}
	case spdxID(l) != "":
		return cdxLicense{License: &cdxLicenseID{ID: spdxID(l)}}
	default:
		return cdxLicense{License: &cdxLicenseID{Name: l}}
	}
}
