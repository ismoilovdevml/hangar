package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/api/pkginfo"
	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
)

// A package's SBOM describes the package: purl, licenses, file hashes.
func TestPackageSBOM(t *testing.T) {
	f := newFixture(t)
	npmHosted, _, _ := f.seedRepos()
	ctx := coretest.AsUser(context.Background(), "admin")
	pkg := tarball(t, map[string]string{"package/package.json": `{"name":"@acme/ui","version":"1.2.0","license":"MIT OR Apache-2.0","description":"UI kit"}`})
	d, n, err := f.env.Blob.Put(ctx, bytes.NewReader(pkg))
	if err != nil {
		t.Fatal(err)
	}
	c, _, err := f.env.Components.Publish(core.WithPrincipal(ctx, &core.Principal{Name: "admin", Kind: core.PrincipalUser}), npmHosted,
		core.PublishRequest{Component: &core.Component{Namespace: "@acme", Name: "ui", Version: "1.2.0"},
			Assets: []*core.Asset{{Path: "@acme/ui/-/ui-1.2.0.tgz", BlobDigest: d, Size: n, Kind: core.AssetContent}}})
	if err != nil {
		t.Fatal(err)
	}
	f.api.PackageInfo = pkginfo.New(nil, f.env.Components, f.env.Deps().Blobs, nil)

	body := f.expect("alice", http.MethodGet, "/api/v1/components/"+c.ID+"/sbom", nil, http.StatusOK)
	var bom struct {
		BOMFormat   string `json:"bomFormat"`
		SpecVersion string `json:"specVersion"`
		Metadata    struct {
			Component struct {
				Group, Name, Version, PURL, Description string
				Licenses                                []struct {
					Expression string `json:"expression"`
				}
				Hashes []struct{ Alg, Content string }
			} `json:"component"`
		} `json:"metadata"`
		Components []struct{ Type, Name string } `json:"components"`
	}
	if err := json.Unmarshal(body, &bom); err != nil {
		t.Fatal(err)
	}
	m := bom.Metadata.Component
	if bom.BOMFormat != "CycloneDX" || bom.SpecVersion != "1.6" || m.PURL != "pkg:npm/%40acme/ui@1.2.0" || m.Group != "@acme" ||
		m.Description != "UI kit" || len(m.Licenses) != 1 || m.Licenses[0].Expression != "MIT OR Apache-2.0" {
		t.Fatalf("bom = %s", body)
	}
	if len(m.Hashes) == 0 || m.Hashes[0].Alg != "SHA-256" || m.Hashes[0].Content != d.Hex() {
		t.Errorf("hashes = %+v, want the tarball's sha256 %s", m.Hashes, d.Hex())
	}
	if len(bom.Components) != 1 || bom.Components[0].Type != "file" || !strings.HasSuffix(bom.Components[0].Name, "ui-1.2.0.tgz") {
		t.Errorf("components = %+v", bom.Components)
	}
	// SPDX is for images; unknown formats are refused.
	f.expect("alice", http.MethodGet, "/api/v1/components/"+c.ID+"/sbom?format=spdx", nil, http.StatusBadRequest)
	f.expect("alice", http.MethodGet, "/api/v1/components/"+c.ID+"/sbom?format=xml", nil, http.StatusBadRequest)
}

// A fat jar's BOM lists the libraries shaded into it.
func TestEmbeddedLibraries(t *testing.T) {
	c := &core.Component{Name: "etl-assembly", Version: "2.1.0", Attributes: map[string]any{
		"embedded": []any{"org.apache.logging.log4j:log4j-core:2.14.1", "bad", "com.fasterxml.jackson.core:jackson-databind:2.13.0"}}}
	libs := embeddedLibraries(c)
	if len(libs) != 2 || libs[0].PURL != "pkg:maven/org.apache.logging.log4j/log4j-core@2.14.1" || libs[0].Type != "library" ||
		libs[0].Group != "org.apache.logging.log4j" || libs[1].Name != "jackson-databind" || libs[0].Description != "embedded in etl-assembly-2.1.0" {
		t.Fatalf("libraries = %+v", libs)
	}
	if embeddedLibraries(&core.Component{}) != nil {
		t.Fatal("a jar without embedded artifacts listed some")
	}
}

func TestPackageURL(t *testing.T) {
	for _, tc := range []struct {
		format string
		c      core.Component
		want   string
	}{
		{"npm", core.Component{Name: "left-pad", Version: "1.3.0"}, "pkg:npm/left-pad@1.3.0"},
		{"pypi", core.Component{Name: "Django_Rest", Version: "3.0"}, "pkg:pypi/django-rest@3.0"},
		{"maven", core.Component{Namespace: "org.apache.commons", Name: "commons-lang3", Version: "3.14.0"}, "pkg:maven/org.apache.commons/commons-lang3@3.14.0"},
		{"go", core.Component{Name: "github.com/acme/lib", Version: "v1.2.3"}, "pkg:golang/github.com/acme/lib@v1.2.3"},
		{"cargo", core.Component{Name: "serde", Version: "1.0.200"}, "pkg:cargo/serde@1.0.200"},
		{"raw", core.Component{Name: "tool", Version: "1.0+build"}, "pkg:generic/tool@1.0%2Bbuild"},
		{"conda", core.Component{Name: "numpy", Version: "2.1.3"}, "pkg:conda/numpy@2.1.3"},
		{"huggingface", core.Component{Namespace: "Qwen", Name: "Qwen2.5-0.5B", Version: "060DB6499F32FAF8B98477B0A26969EF7D8B9987"}, "pkg:huggingface/Qwen/Qwen2.5-0.5B@060db6499f32faf8b98477b0a26969ef7d8b9987"},
	} {
		if got := core.PackageURL(tc.format, tc.c.Namespace, tc.c.Name, tc.c.Version); got != tc.want {
			t.Errorf("%s %+v: purl %q, want %q", tc.format, tc.c, got, tc.want)
		}
	}
}

// A Hugging Face model's BOM is an ML-BOM: its task, the datasets it was
// trained on and the models it derives from, from the Hub's tags.
func TestHuggingFaceMLBOM(t *testing.T) {
	c := &core.Component{Namespace: "acme", Name: "bot", Version: "abc", Attributes: map[string]any{
		"kind": "model", "pipeline_tag": "text-generation", "library_name": "transformers", "gated": "manual",
		"tags": []any{"transformers", "dataset:HuggingFaceH4/ultrachat_200k", "dataset:HuggingFaceH4/ultrachat_200k",
			"base_model:Qwen/Qwen2.5-0.5B", "base_model:finetune:Qwen/Qwen2.5-0.5B", "base_model:quantized:acme/bot-fp16", "base_model:a/b/c"},
	}}
	main := cdxComponent{Type: "library", Name: "acme/bot", PURL: "pkg:huggingface/acme/bot@abc"}
	datasets := hfMLBOM(c, &main)
	if main.Type != "machine-learning-model" || main.ModelCard == nil || main.ModelCard.ModelParameters.Task != "text-generation" {
		t.Fatalf("main = %+v", main)
	}
	if len(datasets) != 1 || datasets[0].Type != "data" || datasets[0].BOMRef != "dataset:HuggingFaceH4/ultrachat_200k" ||
		len(main.ModelCard.ModelParameters.Datasets) != 1 || main.ModelCard.ModelParameters.Datasets[0].Ref != datasets[0].BOMRef {
		t.Fatalf("datasets = %+v, card = %+v", datasets, main.ModelCard.ModelParameters)
	}
	p := main.Pedigree
	if p == nil || len(p.Ancestors) != 2 || p.Ancestors[0].Name != "Qwen/Qwen2.5-0.5B" || p.Ancestors[0].PURL != "pkg:huggingface/Qwen/Qwen2.5-0.5B" ||
		p.Ancestors[1].PURL != "pkg:huggingface/acme/bot-fp16" || p.Notes != "fine-tuned from Qwen/Qwen2.5-0.5B; quantized from acme/bot-fp16" {
		t.Fatalf("pedigree = %+v", p)
	}
	if len(main.ModelCard.Properties) != 2 || main.ModelCard.Properties[1] != (cdxProperty{Name: "huggingface:gated", Value: "manual"}) {
		t.Fatalf("properties = %+v", main.ModelCard.Properties)
	}

	ds := cdxComponent{Type: "library", Name: "acme/tickets", PURL: "pkg:huggingface/acme/tickets@abc"}
	if extra := hfMLBOM(&core.Component{Attributes: map[string]any{"kind": "dataset"}}, &ds); extra != nil || ds.Type != "data" || ds.PURL != "" || ds.ModelCard != nil {
		t.Fatalf("dataset = %+v", ds)
	}
	bare := cdxComponent{Type: "library", Name: "acme/m"}
	if hfMLBOM(&core.Component{Attributes: map[string]any{"kind": "model"}}, &bare); bare.ModelCard != nil || bare.Pedigree != nil || bare.Type != "machine-learning-model" {
		t.Fatalf("bare model = %+v", bare)
	}
}

// A license id is written in its SPDX spelling; anything else is a name.
func TestCDXLicense(t *testing.T) {
	for in, want := range map[string]cdxLicense{
		"apache-2.0":        {License: &cdxLicenseID{ID: "Apache-2.0"}},
		"MIT":               {License: &cdxLicenseID{ID: "MIT"}},
		"cc-by-nc-4.0":      {License: &cdxLicenseID{ID: "CC-BY-NC-4.0"}},
		"llama3":            {License: &cdxLicenseID{Name: "llama3"}},
		"Apache License 2":  {License: &cdxLicenseID{Name: "Apache License 2"}},
		"MIT OR Apache-2.0": {Expression: "MIT OR Apache-2.0"},
	} {
		got := cdxLicenseOf(in)
		if got.Expression != want.Expression || (got.License == nil) != (want.License == nil) || got.License != nil && *got.License != *want.License {
			t.Errorf("cdxLicenseOf(%q) = %+v %+v", in, got, got.License)
		}
	}
}
