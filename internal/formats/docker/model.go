package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// AI models stored as OCI artifacts. Three layouts are recognised:
//
//   - Ollama (registry.ollama.ai): Docker schema 2 manifests whose weights
//     are an application/vnd.ollama.image.model layer (GGUF) and whose
//     config carries model_format, model_family, model_type and file_type.
//   - Docker Model Runner (docker model, Docker Hub's ai/ namespace): a
//     config of type application/vnd.docker.ai.model.config.* with format,
//     parameters, quantization, architecture and the GGUF metadata.
//   - CNCF ModelPack: artifactType application/vnd.cncf.model.manifest.v1+json,
//     weights in application/vnd.cncf.model.weight.* layers, and a config
//     with the model's descriptor (name, family, licenses) and its
//     architecture, format, parameter size, precision and quantization.
//
// A tagged version of a model gets a "model" attribute with what its
// manifest and config say; ModelPack licenses become the version's
// "license" attribute, which license policies read.

const (
	mediaOllamaModel        = "application/vnd.ollama.image.model"
	mediaDockerAIConfig     = "application/vnd.docker.ai.model.config."
	mediaDockerAILayer      = "application/vnd.docker.ai."
	mediaModelPackManifest  = "application/vnd.cncf.model.manifest.v1+json"
	mediaModelPackConfig    = "application/vnd.cncf.model.config.v1+json"
	mediaModelPackWeight    = "application/vnd.cncf.model.weight."
	mediaModelPackWeightCfg = "application/vnd.cncf.model.weight.config."

	// maxModelConfig bounds the config blob read for model metadata.
	maxModelConfig = 1 << 20
)

// modelRuntime names the model layout of an image manifest, or "" for
// anything that is not a model.
func modelRuntime(m *manifest, mt string) string {
	if isIndex(mt) || m.Config == nil {
		return ""
	}
	switch {
	case strings.HasPrefix(m.Config.MediaType, mediaDockerAIConfig):
		return "docker"
	case m.ArtifactType == mediaModelPackManifest || m.Config.MediaType == mediaModelPackConfig:
		return "modelpack"
	}
	for _, l := range m.Layers {
		if l.MediaType == mediaOllamaModel {
			return "ollama"
		}
	}
	return ""
}

// weightLayer reports layers that hold model weights.
func weightLayer(mediaType string) bool {
	switch {
	case mediaType == mediaOllamaModel:
		return true
	case strings.HasPrefix(mediaType, mediaModelPackWeight):
		return !strings.HasPrefix(mediaType, mediaModelPackWeightCfg)
	case strings.HasPrefix(mediaType, mediaDockerAILayer):
		return strings.Contains(mediaType, "gguf") || strings.Contains(mediaType, "safetensors")
	}
	return false
}

// modelAttributes describes the model in m for the version's attributes:
// the "model" attribute and, when the config declares them, licenses. cfg
// is the config blob, nil if it could not be read.
func modelAttributes(runtime string, m *manifest, cfg []byte) (model map[string]any, licenses []string) {
	model = map[string]any{"runtime": runtime}
	var weights int64
	files := 0
	for _, l := range m.Layers {
		if !weightLayer(l.MediaType) {
			continue
		}
		weights += l.Size
		files++
		switch {
		case strings.Contains(l.MediaType, "safetensors"):
			model["format"] = "safetensors"
		case strings.Contains(l.MediaType, "gguf"), l.MediaType == mediaOllamaModel:
			model["format"] = "gguf"
		}
	}
	model["weights_bytes"] = weights
	model["weight_files"] = files
	set := func(k, v string) {
		if v = strings.TrimSpace(v); v != "" {
			model[k] = v
		}
	}
	if len(cfg) == 0 {
		return model, nil
	}
	switch runtime {
	case "ollama":
		var c struct {
			Format   string `json:"model_format"`
			Family   string `json:"model_family"`
			Type     string `json:"model_type"`
			FileType string `json:"file_type"`
		}
		if json.Unmarshal(cfg, &c) == nil {
			set("format", c.Format)
			set("architecture", c.Family)
			set("parameters", c.Type)
			set("quantization", c.FileType)
		}
	case "docker":
		var c struct {
			Config struct {
				Format       string            `json:"format"`
				Quantization string            `json:"quantization"`
				Parameters   string            `json:"parameters"`
				Architecture string            `json:"architecture"`
				GGUF         map[string]string `json:"gguf"`
			} `json:"config"`
		}
		if json.Unmarshal(cfg, &c) == nil {
			set("format", c.Config.Format)
			set("architecture", c.Config.Architecture)
			set("parameters", c.Config.Parameters)
			set("quantization", c.Config.Quantization)
			set("name", c.Config.GGUF["general.name"])
			for k, v := range c.Config.GGUF {
				if strings.HasSuffix(k, ".context_length") {
					if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
						model["context_length"] = n
					}
				}
			}
		}
	case "modelpack":
		var c struct {
			Descriptor struct {
				Name     string   `json:"name"`
				Family   string   `json:"family"`
				Licenses []string `json:"licenses"`
			} `json:"descriptor"`
			Config struct {
				Architecture string `json:"architecture"`
				Format       string `json:"format"`
				ParamSize    string `json:"paramSize"`
				Precision    string `json:"precision"`
				Quantization string `json:"quantization"`
			} `json:"config"`
		}
		if json.Unmarshal(cfg, &c) == nil {
			set("name", c.Descriptor.Name)
			set("family", c.Descriptor.Family)
			set("architecture", c.Config.Architecture)
			set("format", c.Config.Format)
			set("parameters", c.Config.ParamSize)
			set("precision", c.Config.Precision)
			set("quantization", c.Config.Quantization)
			for _, l := range c.Descriptor.Licenses {
				if l = strings.TrimSpace(l); l != "" {
					licenses = append(licenses, l)
				}
			}
		}
	}
	return model, licenses
}

// modelConfig reads the config blob of m from repo, or, for a proxy
// repository that has not cached it yet, from the remote (caching it). It
// returns nil when the config cannot be read; the model is then described
// from its manifest alone.
func (h *handler) modelConfig(ctx context.Context, repo *core.Repository, image string, m *manifest) []byte {
	if m.Config == nil || m.Config.Size > maxModelConfig {
		return nil
	}
	d := core.Digest(m.Config.Digest)
	if a, err := h.localBlob(ctx, repo, image, d); err == nil {
		bs, err := h.deps.Blobs.ForRepository(ctx, repo)
		if err != nil {
			return nil
		}
		rc, err := bs.Get(ctx, a.BlobDigest)
		if err != nil {
			return nil
		}
		defer func() { _ = rc.Close() }()
		b, err := io.ReadAll(io.LimitReader(rc, maxModelConfig))
		if err != nil {
			return nil
		}
		return b
	}
	if repo.Type != core.RepoProxy {
		return nil
	}
	// Read at most maxModelConfig bytes from the remote, whatever size the
	// manifest claims, and cache the config when it is that small.
	remoteName := upstreamName(repo, image)
	resp, err := h.fetch(ctx, repo, http.MethodGet, "v2/"+remoteName+"/blobs/"+string(d), "", remoteName)
	if err != nil {
		return nil
	}
	defer closeBody(resp)
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxModelConfig+1))
	if err != nil || len(b) > maxModelConfig || core.SHA256Of(b) != d {
		h.log.DebugContext(ctx, "docker: model config not read", "repository", repo.Name, "image", image, "bytes", len(b))
		return nil
	}
	if bs, err := h.deps.Blobs.ForRepository(ctx, repo); err == nil {
		if stored, n, err := bs.Put(ctx, bytes.NewReader(b)); err == nil {
			h.cacheFill(ctx, repo, core.PublishRequest{Assets: []*core.Asset{blobAsset(image, d, stored, n)}})
		}
	}
	return b
}
