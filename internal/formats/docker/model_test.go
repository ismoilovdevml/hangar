package docker_test

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/registry"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// modelImage builds a model artifact: cfg as a config of configType, one
// weights layer of layerType and, with artifactType, that manifest field.
func modelImage(configType, layerType, artifactType string, cfg []byte) testImage {
	layer := []byte("GGUF weights of " + layerType)
	m := map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.manifest.v1+json",
		"config":        map[string]any{"mediaType": configType, "digest": core.SHA256Of(cfg), "size": len(cfg)},
		"layers":        []any{map[string]any{"mediaType": layerType, "digest": core.SHA256Of(layer), "size": len(layer)}},
	}
	if artifactType != "" {
		m["artifactType"] = artifactType
	}
	mb, _ := json.Marshal(m)
	return testImage{config: cfg, layer: layer, manifest: mb, digest: core.SHA256Of(mb)}
}

// The configs below are trimmed from real artifacts: ai/smollm2:135M-Q4_K_M
// on Docker Hub, all-minilm:22m on registry.ollama.ai, and the CNCF
// ModelPack specification's example.
const (
	dockerAIConfig = `{"config":{"format":"gguf","quantization":"IQ2_XXS/Q4_K_M","parameters":"134.52 M","architecture":"llama","size":"98.87 MiB",
		"gguf":{"general.name":"SmolLM2 135M Instruct","llama.context_length":"8192"}},"descriptor":{"created":"2025-01-01T00:00:00Z"}}`
	ollamaConfig = `{"model_format":"gguf","model_family":"bert","model_families":["bert"],"model_type":"23M","file_type":"F16",
		"architecture":"amd64","os":"linux","rootfs":{"type":"layers","diff_ids":[]}}`
	modelPackConfig = `{"descriptor":{"name":"qwen2-0.5b","family":"qwen2","licenses":["Apache-2.0"]},
		"config":{"architecture":"transformer","format":"safetensors","paramSize":"0.5b","precision":"bf16"},
		"modelfs":{"type":"layers","diffIds":[]}}`
)

func TestModelAttributes(t *testing.T) {
	tr := newTestReg(t)
	tr.env.AuthZ.Grant("alice", "repo:docker-hosted:write")
	cases := []struct {
		name    string
		img     testImage
		want    map[string]any
		license []any
	}{
		{"docker", modelImage("application/vnd.docker.ai.model.config.v0.1+json", "application/vnd.docker.ai.gguf.v3", "", []byte(dockerAIConfig)),
			map[string]any{"runtime": "docker", "format": "gguf", "architecture": "llama", "parameters": "134.52 M", "quantization": "IQ2_XXS/Q4_K_M",
				"name": "SmolLM2 135M Instruct", "context_length": float64(8192)}, nil},
		{"ollama", modelImage("application/vnd.docker.container.image.v1+json", "application/vnd.ollama.image.model", "", []byte(ollamaConfig)),
			map[string]any{"runtime": "ollama", "format": "gguf", "architecture": "bert", "parameters": "23M", "quantization": "F16"}, nil},
		{"modelpack", modelImage("application/vnd.cncf.model.config.v1+json", "application/vnd.cncf.model.weight.v1.raw", "application/vnd.cncf.model.manifest.v1+json", []byte(modelPackConfig)),
			map[string]any{"runtime": "modelpack", "format": "safetensors", "architecture": "transformer", "parameters": "0.5b", "precision": "bf16",
				"name": "qwen2-0.5b", "family": "qwen2"}, []any{"Apache-2.0"}},
	}
	repo := mustRepo(t, tr, "docker-hosted")
	for _, c := range cases {
		tr.pushImage("docker-hosted/models/"+c.name, "v1", c.img, alice)
		comp, err := tr.env.Components.GetComponent(t.Context(), repo.ID, "models", c.name, "v1")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		got := roundTrip(t, comp.Attributes)
		model, _ := got["model"].(map[string]any)
		for k, v := range c.want {
			if !reflect.DeepEqual(model[k], v) {
				t.Errorf("%s: model.%s = %#v, want %#v (all: %v)", c.name, k, model[k], v, model)
			}
		}
		if model["weights_bytes"] != float64(len(c.img.layer)) || model["weight_files"] != float64(1) {
			t.Errorf("%s: weights %v in %v files", c.name, model["weights_bytes"], model["weight_files"])
		}
		if lic := got["license"]; !reflect.DeepEqual(lic, func() any {
			if c.license == nil {
				return nil
			}
			return c.license
		}()) {
			t.Errorf("%s: license = %#v, want %#v", c.name, lic, c.license)
		}
	}

	// An ordinary image is not a model.
	tr.pushImage("docker-hosted/app", "v1", newImage("app"), alice)
	comp, err := tr.env.Components.GetComponent(t.Context(), repo.ID, "", "app", "v1")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := comp.Attributes["model"]; ok {
		t.Fatalf("plain image has a model attribute: %v", comp.Attributes)
	}
}

// A proxy describes a model it caches; the config is read from the remote
// (and cached) when the manifest arrives before it.
func TestModelAttributesProxy(t *testing.T) {
	tr := newTestReg(t)
	hub := &fakeHub{reg: registry.New(registry.Logger(log.New(io.Discard, "", 0)))}
	upSrv := httptest.NewServer(hub)
	t.Cleanup(upSrv.Close)
	up := &testReg{t: t, srv: upSrv}
	img := modelImage("application/vnd.docker.container.image.v1+json", "application/vnd.ollama.image.model", "", []byte(ollamaConfig))
	up.pushImage("library/all-minilm", "22m", img)
	tr.env.AddRepo(t, &core.Repository{Name: "ollama", Format: "docker", Type: core.RepoProxy,
		Config: core.RepoConfig{AnonymousRead: true, Proxy: &core.ProxyConfig{RemoteURL: "https://registry.ollama.ai", MetadataTTL: core.Duration(time.Hour)}}})
	tr.env.Upstreams.Set("ollama", hub)

	resp, body := tr.do(http.MethodGet, "/v2/ollama/library/all-minilm/manifests/22m", nil,
		header("Accept", "application/vnd.oci.image.manifest.v1+json"))
	tr.expect(resp, body, http.StatusOK)
	repo := mustRepo(t, tr, "ollama")
	comp, err := tr.env.Components.GetComponent(t.Context(), repo.ID, "library", "all-minilm", "22m")
	if err != nil {
		t.Fatal(err)
	}
	model, _ := roundTrip(t, comp.Attributes)["model"].(map[string]any)
	if model["runtime"] != "ollama" || model["parameters"] != "23M" || model["quantization"] != "F16" {
		t.Fatalf("proxied model = %v", model)
	}
	// The config came with it: the client's own request is a cache hit.
	calls := tr.env.Upstreams.Calls("ollama")
	resp, body = tr.do(http.MethodGet, "/v2/ollama/library/all-minilm/blobs/"+string(core.SHA256Of(img.config)), nil)
	tr.expect(resp, body, http.StatusOK)
	if tr.env.Upstreams.Calls("ollama") != calls {
		t.Fatal("model config was not cached with the manifest")
	}
}

// roundTrip passes attributes through JSON, as the database does.
func roundTrip(t *testing.T, attrs map[string]any) map[string]any {
	t.Helper()
	b, err := json.Marshal(attrs)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}
