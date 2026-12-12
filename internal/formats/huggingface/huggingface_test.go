package huggingface_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/formats"
	"github.com/ismoilovdevml/hangar/internal/formats/huggingface"
)

const commit = "71034c5d8bde858ff824298bdedc65515b97d2b9"

// fakeHub serves one model and one dataset the way huggingface.co does.
type fakeHub struct {
	files map[string]string // file -> content
	lfs   map[string]bool
	gets  atomic.Int32
	bad   bool // serve other bytes than listed for LFS files
}

func (h *fakeHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasPrefix(r.URL.Path, "/api/models/acme/tiny/revision/") || strings.HasPrefix(r.URL.Path, "/api/datasets/acme/data/revision/"):
		if r.URL.Query().Get("blobs") != "true" {
			http.Error(w, "want blobs", http.StatusBadRequest)
			return
		}
		var sibs []map[string]any
		for name, body := range h.files {
			s := map[string]any{"rfilename": name, "blobId": "b" + name, "size": len(body)}
			if h.lfs[name] {
				sum := sha256.Sum256([]byte(body))
				s["lfs"] = map[string]any{"sha256": hex.EncodeToString(sum[:]), "size": len(body)}
			}
			sibs = append(sibs, s)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "acme/tiny", "sha": commit, "siblings": sibs,
			"pipeline_tag": "text-generation", "library_name": "transformers", "gated": "manual",
			"tags": []string{"transformers", "safetensors", "license:apache-2.0"}, "cardData": map[string]any{"license": "mit"}})
	case strings.HasPrefix(r.URL.Path, "/acme/tiny/resolve/"+commit+"/") || strings.HasPrefix(r.URL.Path, "/datasets/acme/data/resolve/"+commit+"/"):
		name := r.URL.Path[strings.Index(r.URL.Path, commit)+len(commit)+1:]
		body, ok := h.files[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		h.gets.Add(1)
		if h.bad && h.lfs[name] {
			body = strings.Repeat("x", len(body))
		}
		_, _ = w.Write([]byte(body))
	default:
		w.WriteHeader(http.StatusUnauthorized) // the Hub's answer for unknown repositories
	}
}

func TestHubProxy(t *testing.T) {
	env := coretest.NewEnv(t)
	hub := &fakeHub{files: map[string]string{"config.json": `{"model_type":"gpt2"}`, "weights/model.safetensors": "SAFETENSORS-BYTES"},
		lfs: map[string]bool{"weights/model.safetensors": true}}
	repo := env.AddRepo(t, &core.Repository{Name: "hf", Format: huggingface.Name, Type: core.RepoProxy,
		Config: core.RepoConfig{Proxy: &core.ProxyConfig{RemoteURL: "https://huggingface.co", MetadataTTL: core.Duration(time.Hour)}}})
	env.Upstreams.Set("hf", hub)
	env.Auth.AddUser("bob", "secret")
	env.AuthZ.Grant("bob", "repo:hf:read")
	h := formats.NewHandler(env.Deps(), huggingface.New())
	do := func(method, path string, user bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		if user {
			req.Header.Set("Authorization", "Bearer bob-token")
			req.SetBasicAuth("bob", "secret")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	if rec := do(http.MethodGet, "/repository/hf/api/models/acme/tiny/revision/main", false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d", rec.Code)
	}
	rec := do(http.MethodGet, "/repository/hf/api/models/acme/tiny/revision/main", true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), commit) {
		t.Fatalf("model info = %d %s", rec.Code, rec.Body)
	}

	// The tree lists files and directories, with LFS ids and no Xet hashes.
	rec = do(http.MethodGet, "/repository/hf/api/models/acme/tiny/tree/main?recursive=true", true)
	var tree []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &tree); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("tree = %d %s", rec.Code, rec.Body)
	}
	kinds := map[string]string{}
	for _, e := range tree {
		kinds[e["path"].(string)] = e["type"].(string)
		if _, ok := e["xetHash"]; ok {
			t.Error("tree entry carries a Xet hash")
		}
	}
	if kinds["weights"] != "directory" || kinds["weights/model.safetensors"] != "file" || kinds["config.json"] != "file" {
		t.Fatalf("tree = %v", kinds)
	}
	rec = do(http.MethodGet, "/repository/hf/api/models/acme/tiny/tree/main", true)
	if strings.Contains(rec.Body.String(), "weights/model.safetensors") || !strings.Contains(rec.Body.String(), `"weights"`) {
		t.Fatalf("top-level tree = %s", rec.Body)
	}

	// refs gives the default branch's commit, as llama.cpp's -hf reads it.
	rec = do(http.MethodGet, "/repository/hf/api/models/acme/tiny/refs", true)
	var refs struct {
		Branches []struct{ Name, TargetCommit string }
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &refs); err != nil || rec.Code != http.StatusOK ||
		len(refs.Branches) != 1 || refs.Branches[0].Name != "main" || refs.Branches[0].TargetCommit != commit {
		t.Fatalf("refs = %d %s", rec.Code, rec.Body)
	}

	// HEAD answers the metadata huggingface_hub reads, without the content.
	sum := sha256.Sum256([]byte("SAFETENSORS-BYTES"))
	rec = do(http.MethodHead, "/repository/hf/acme/tiny/resolve/main/weights/model.safetensors", true)
	if rec.Code != http.StatusOK || rec.Header().Get("X-Repo-Commit") != commit ||
		rec.Header().Get("X-Linked-Etag") != `"`+hex.EncodeToString(sum[:])+`"` || rec.Header().Get("Content-Length") != "17" || hub.gets.Load() != 0 {
		t.Fatalf("HEAD = %d %v (gets %d)", rec.Code, rec.Header(), hub.gets.Load())
	}
	rec = do(http.MethodGet, "/repository/hf/acme/tiny/resolve/main/weights/model.safetensors", true)
	if rec.Code != http.StatusOK || rec.Body.String() != "SAFETENSORS-BYTES" {
		t.Fatalf("GET = %d %q", rec.Code, rec.Body)
	}
	// Cached by commit: fetched once.
	if rec = do(http.MethodGet, "/repository/hf/acme/tiny/resolve/"+commit+"/weights/model.safetensors", true); rec.Code != http.StatusOK || hub.gets.Load() != 1 {
		t.Fatalf("second GET = %d, hub gets %d", rec.Code, hub.gets.Load())
	}
	c, err := env.Components.GetComponent(t.Context(), repo.ID, "acme", "tiny", commit)
	if err != nil || c.Attributes["kind"] != "model" {
		t.Fatalf("component = %+v, %v", c, err)
	}
	// What the Hub says about the model; the model card's license wins over the tag.
	if fmt.Sprint(c.Attributes["weights_bytes"]) != "17" {
		t.Errorf("weights_bytes = %v, want the safetensors file's 17", c.Attributes["weights_bytes"])
	}
	for k, want := range map[string]any{"pipeline_tag": "text-generation", "library_name": "transformers", "gated": "manual", "license": "mit"} {
		if c.Attributes[k] != want {
			t.Errorf("attribute %s = %#v, want %#v", k, c.Attributes[k], want)
		}
	}
	if rec = do(http.MethodGet, "/repository/hf/acme/tiny/resolve/main/missing.bin", true); rec.Code != http.StatusNotFound {
		t.Fatalf("missing file = %d", rec.Code)
	}
	if rec = do(http.MethodGet, "/repository/hf/acme/nope/resolve/main/config.json", true); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown model = %d", rec.Code)
	}

	// Datasets live under datasets/.
	if rec = do(http.MethodGet, "/repository/hf/datasets/acme/data/resolve/main/config.json", true); rec.Code != http.StatusOK || rec.Body.String() != `{"model_type":"gpt2"}` {
		t.Fatalf("dataset file = %d %q", rec.Code, rec.Body)
	}

	// A file that does not match its listed sha256 is refused, not cached.
	hub.bad = true
	hub.files["weights/other.safetensors"] = "OTHER-BYTES"
	hub.lfs["weights/other.safetensors"] = true
	env.Upstreams.Set("hf", hub)
	if rec = do(http.MethodGet, "/repository/hf/acme/tiny/resolve/"+commit+"/weights/other.safetensors", true); rec.Code != http.StatusNotFound && rec.Code != http.StatusBadGateway {
		t.Fatalf("tampered file = %d %s", rec.Code, rec.Body)
	}
}

func TestValidate(t *testing.T) {
	f := huggingface.New()
	if err := f.Validate(&core.Repository{Name: "hf", Format: "huggingface", Type: core.RepoHosted}); err != nil {
		t.Errorf("hosted: %v", err)
	}
	if err := f.Validate(&core.Repository{Name: "hf", Format: "huggingface", Type: core.RepoGroup}); err == nil {
		t.Error("a group was accepted")
	}
	if err := f.Validate(&core.Repository{Name: "hf", Format: "huggingface", Type: core.RepoProxy, Config: core.RepoConfig{Format: map[string]any{"x": 1}}}); err == nil {
		t.Error("format settings were accepted")
	}
}
