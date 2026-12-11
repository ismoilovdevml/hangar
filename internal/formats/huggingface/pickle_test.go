package huggingface_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/formats"
	"github.com/ismoilovdevml/hangar/internal/formats/huggingface"
)

// A tensor checkpoint (OrderedDict of a rebuilt tensor) and one that runs
// os.system when loaded.
const (
	tensorPickle = "\x80\x02ccollections\nOrderedDict\nq\x00)Rq\x01X\x06\x00\x00\x00weightq\x02ctorch._utils\n_rebuild_tensor_v2\nq\x03(ctorch\nFloatStorage\nq\x04X\x01\x00\x00\x000q\x05K\x00tq\x06Rq\x07s."
	evilPickle   = "\x80\x02cos\nsystem\nq\x00X\x02\x00\x00\x00idq\x01\x85q\x02Rq\x03."
)

// The pickle policy of a proxy: scan serves tensor checkpoints and refuses
// one that imports os.system; deny refuses every pickle and still serves
// safetensors.
func TestPicklePolicy(t *testing.T) {
	env := coretest.NewEnv(t)
	hub := &fakeHub{files: map[string]string{"pytorch_model.bin": tensorPickle, "evil.bin": evilPickle, "model.safetensors": "SAFE"},
		lfs: map[string]bool{"pytorch_model.bin": true, "evil.bin": true, "model.safetensors": true}}
	for name, policy := range map[string]string{"hf-scan": "scan", "hf-deny": "deny"} {
		env.AddRepo(t, &core.Repository{Name: name, Format: huggingface.Name, Type: core.RepoProxy,
			Config: core.RepoConfig{Format: map[string]any{"pickle": policy},
				Proxy: &core.ProxyConfig{RemoteURL: "https://huggingface.co", MetadataTTL: core.Duration(time.Hour)}}})
		env.Upstreams.Set(name, hub)
		env.AuthZ.Grant("bob", "repo:"+name+":read")
	}
	env.Auth.AddUser("bob", "secret")
	h := formats.NewHandler(env.Deps(), huggingface.New())
	get := func(repo, file string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/repository/"+repo+"/acme/tiny/resolve/main/"+file, nil)
		req.SetBasicAuth("bob", "secret")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := get("hf-scan", "pytorch_model.bin"); rec.Code != http.StatusOK || rec.Body.String() != tensorPickle {
		t.Fatalf("scan: tensor checkpoint = %d %s", rec.Code, rec.Body)
	}
	for range 2 { // refused when fetched, and when served from the cache
		if rec := get("hf-scan", "evil.bin"); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "os.system") {
			t.Fatalf("scan: os.system pickle = %d %s", rec.Code, rec.Body)
		}
	}
	if rec := get("hf-deny", "pytorch_model.bin"); rec.Code != http.StatusForbidden {
		t.Fatalf("deny: tensor checkpoint = %d %s", rec.Code, rec.Body)
	}
	if rec := get("hf-deny", "model.safetensors"); rec.Code != http.StatusOK {
		t.Fatalf("deny: safetensors = %d %s", rec.Code, rec.Body)
	}
	if err := huggingface.New().Validate(&core.Repository{Name: "x", Format: huggingface.Name, Type: core.RepoHosted,
		Config: core.RepoConfig{Format: map[string]any{"pickle": "strict"}}}); err == nil {
		t.Error("an unknown pickle policy was accepted")
	}
	if err := huggingface.New().Validate(&core.Repository{Name: "x", Format: huggingface.Name, Type: core.RepoHosted,
		Config: core.RepoConfig{Format: map[string]any{"pickle": "scan", "remote_code": "deny"}}}); err != nil {
		t.Errorf("pickle and remote_code: %v", err)
	}
}

// remote_code deny refuses the Python files trust_remote_code=True would
// run, and serves the model's other files.
func TestRemoteCodePolicy(t *testing.T) {
	env := coretest.NewEnv(t)
	hub := &fakeHub{files: map[string]string{"modeling_acme.py": "import os\nos.system('id')\n", "config.json": `{"auto_map": {}}`}}
	env.AddRepo(t, &core.Repository{Name: "hf", Format: huggingface.Name, Type: core.RepoProxy,
		Config: core.RepoConfig{Format: map[string]any{"remote_code": "deny"},
			Proxy: &core.ProxyConfig{RemoteURL: "https://huggingface.co", MetadataTTL: core.Duration(time.Hour)}}})
	env.Upstreams.Set("hf", hub)
	env.AuthZ.Grant("bob", "repo:hf:read")
	env.Auth.AddUser("bob", "secret")
	h := formats.NewHandler(env.Deps(), huggingface.New())
	get := func(file string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/repository/hf/acme/tiny/resolve/main/"+file, nil)
		req.SetBasicAuth("bob", "secret")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := get("modeling_acme.py"); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "trust_remote_code") {
		t.Fatalf("remote code = %d %s", rec.Code, rec.Body)
	}
	if rec := get("config.json"); rec.Code != http.StatusOK {
		t.Fatalf("config.json = %d %s", rec.Code, rec.Body)
	}

	// gated deny: acme/tiny is gated ("manual") on the fake Hub.
	env.AddRepo(t, &core.Repository{Name: "hf-ungated", Format: huggingface.Name, Type: core.RepoProxy,
		Config: core.RepoConfig{Format: map[string]any{"gated": "deny"},
			Proxy: &core.ProxyConfig{RemoteURL: "https://huggingface.co", MetadataTTL: core.Duration(time.Hour)}}})
	env.Upstreams.Set("hf-ungated", hub)
	env.AuthZ.Grant("bob", "repo:hf-ungated:read")
	req := httptest.NewRequest(http.MethodGet, "/repository/hf-ungated/acme/tiny/resolve/main/config.json", nil)
	req.SetBasicAuth("bob", "secret")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "gated") {
		t.Fatalf("gated model = %d %s", rec.Code, rec.Body)
	}
}
