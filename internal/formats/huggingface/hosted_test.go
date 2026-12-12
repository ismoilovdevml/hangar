package huggingface_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/formats"
	"github.com/ismoilovdevml/hangar/internal/formats/huggingface"
)

// hubClient speaks to a hosted repository as huggingface_hub does.
type hubClient struct {
	t    *testing.T
	h    http.Handler
	repo string
	user string
}

func (c *hubClient) do(method, path, contentType string, body []byte) *httptest.ResponseRecorder {
	c.t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.user != "" && !strings.Contains(path, "/_lfs/") { // LFS PUTs carry no credentials
		req.SetBasicAuth(c.user, "secret")
	}
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, req)
	return rec
}

func (c *hubClient) json(method, path string, in any, want int) map[string]any {
	c.t.Helper()
	b, _ := json.Marshal(in)
	rec := c.do(method, "/repository/"+c.repo+"/"+path, "application/json", b)
	if rec.Code != want {
		c.t.Fatalf("%s %s = %d, want %d: %s", method, path, rec.Code, want, rec.Body)
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out
}

// upload sends files the way upload_folder does: preupload, LFS batch and
// PUT for the files the server does not already hold at that path, then
// one commit. It returns the commit response's status and body.
func (c *hubClient) upload(id string, files map[string]string, deletes []string, parent string) (int, map[string]any) {
	c.t.Helper()
	var pre []map[string]any
	for p, body := range files {
		pre = append(pre, map[string]any{"path": p, "size": len(body), "sample": base64.StdEncoding.EncodeToString([]byte(body))})
	}
	modes := c.json(http.MethodPost, "api/models/"+id+"/preupload/main", map[string]any{"files": pre}, http.StatusOK)
	remote := map[string]any{}
	for _, f := range modes["files"].([]any) {
		m := f.(map[string]any)
		remote[m["path"].(string)] = m["oid"]
	}
	var objects []map[string]any
	ops := []map[string]any{{"key": "header", "value": map[string]any{"summary": "upload", "parentCommit": parent}}}
	for p, body := range files {
		sum := sha256.Sum256([]byte(body))
		oid := hex.EncodeToString(sum[:])
		if remote[p] == oid {
			continue
		}
		if len(body) == 0 {
			ops = append(ops, map[string]any{"key": "file", "value": map[string]any{"path": p, "content": "", "encoding": "base64"}})
			continue
		}
		objects = append(objects, map[string]any{"oid": oid, "size": len(body)})
		ops = append(ops, map[string]any{"key": "lfsFile", "value": map[string]any{"path": p, "algo": "sha256", "oid": oid, "size": len(body)}})
	}
	for _, d := range deletes {
		ops = append(ops, map[string]any{"key": "deletedFile", "value": map[string]any{"path": d}})
	}
	if len(objects) > 0 {
		batch := c.json(http.MethodPost, id+".git/info/lfs/objects/batch", map[string]any{"operation": "upload", "transfers": []string{"basic"}, "objects": objects, "hash_algo": "sha256"}, http.StatusOK)
		for _, o := range batch["objects"].([]any) {
			obj := o.(map[string]any)
			href := obj["actions"].(map[string]any)["upload"].(map[string]any)["href"].(string)
			u, _ := url.Parse(href)
			var body string
			for _, b := range files {
				if sum := sha256.Sum256([]byte(b)); hex.EncodeToString(sum[:]) == obj["oid"] {
					body = b
				}
			}
			if rec := c.do(http.MethodPut, u.RequestURI(), "", []byte(body)); rec.Code != http.StatusOK {
				c.t.Fatalf("PUT %s = %d %s", u.Path, rec.Code, rec.Body)
			}
		}
	}
	var nd bytes.Buffer
	for _, op := range ops {
		b, _ := json.Marshal(op)
		nd.Write(append(b, '\n'))
	}
	rec := c.do(http.MethodPost, "/repository/"+c.repo+"/api/models/"+id+"/commit/main", "application/x-ndjson", nd.Bytes())
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestHostedUploads(t *testing.T) {
	env := coretest.NewEnv(t)
	env.BaseURL = "https://hangar.example.com"
	repo := env.AddRepo(t, &core.Repository{Name: "models", Format: huggingface.Name, Type: core.RepoHosted})
	env.AddRepo(t, &core.Repository{Name: "other", Format: huggingface.Name, Type: core.RepoHosted})
	env.Auth.AddUser("alice", "secret")
	env.Auth.AddUser("bob", "secret")
	env.AuthZ.Grant("alice", "repo:models:write")
	env.AuthZ.Grant("alice", "repo:other:write")
	env.AuthZ.Grant("bob", "repo:models:read")
	h := formats.NewHandler(env.Deps(), huggingface.New())
	alice := &hubClient{t: t, h: h, repo: "models", user: "alice"}
	bob := &hubClient{t: t, h: h, repo: "models", user: "bob"}

	who := alice.json(http.MethodGet, "api/whoami-v2", nil, http.StatusOK)
	if who["name"] != "alice" {
		t.Fatalf("whoami = %v", who)
	}
	bob.json(http.MethodPost, "api/repos/create", map[string]any{"name": "tiny", "organization": "acme"}, http.StatusForbidden)
	created := alice.json(http.MethodPost, "api/repos/create", map[string]any{"name": "tiny", "organization": "acme"}, http.StatusOK)
	if created["url"] != "https://hangar.example.com/repository/models/acme/tiny" {
		t.Fatalf("create = %v", created)
	}
	alice.json(http.MethodPost, "api/repos/create", map[string]any{"name": "tiny", "organization": "acme"}, http.StatusConflict)

	files := map[string]string{"config.json": `{"model_type":"gpt2"}`, "model.safetensors": "WEIGHTS-1", "empty.txt": ""}
	code, first := alice.upload("acme/tiny", files, nil, "")
	if code != http.StatusOK || first["commitOid"] == nil {
		t.Fatalf("commit = %d %v", code, first)
	}
	sha1 := first["commitOid"].(string)

	// Anyone who may read gets the files, by branch and by commit.
	info := bob.json(http.MethodGet, "api/models/acme/tiny/revision/main", nil, http.StatusOK)
	if info["sha"] != sha1 || len(info["siblings"].([]any)) != 4 { // with .gitattributes
		t.Fatalf("revision = %v", info)
	}
	for _, rev := range []string{"main", sha1} {
		rec := bob.do(http.MethodGet, "/repository/models/acme/tiny/resolve/"+rev+"/model.safetensors", "", nil)
		if rec.Code != http.StatusOK || rec.Body.String() != "WEIGHTS-1" || rec.Header().Get("X-Repo-Commit") != sha1 {
			t.Fatalf("resolve %s = %d %q %v", rev, rec.Code, rec.Body, rec.Header())
		}
	}
	if rec := bob.do(http.MethodGet, "/repository/models/acme/tiny/resolve/main/empty.txt", "", nil); rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("empty file = %d", rec.Code)
	}

	// A second commit: unchanged files are not sent again, one is deleted.
	files2 := map[string]string{"config.json": `{"model_type":"gpt2"}`, "model.safetensors": "WEIGHTS-2"}
	code, second := alice.upload("acme/tiny", files2, []string{"empty.txt"}, sha1)
	if code != http.StatusOK {
		t.Fatalf("second commit = %d %v", code, second)
	}
	sha2 := second["commitOid"].(string)
	if rec := bob.do(http.MethodGet, "/repository/models/acme/tiny/resolve/main/model.safetensors", "", nil); rec.Body.String() != "WEIGHTS-2" {
		t.Fatalf("main after the second commit = %q", rec.Body)
	}
	if rec := bob.do(http.MethodGet, "/repository/models/acme/tiny/resolve/"+sha1+"/model.safetensors", "", nil); rec.Body.String() != "WEIGHTS-1" {
		t.Fatalf("the first commit changed: %q", rec.Body)
	}
	if rec := bob.do(http.MethodGet, "/repository/models/acme/tiny/resolve/main/empty.txt", "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("deleted file = %d", rec.Code)
	}
	if c, err := env.Components.GetComponent(t.Context(), repo.ID, "acme", "tiny", sha2); err != nil || c.Attributes["parent"] != sha1 {
		t.Fatalf("second commit version = %+v %v", c, err)
	}

	// Commits do not change: committing to a commit sha is refused, and the
	// first commit still serves its own files.
	nd := `{"key":"header","value":{"summary":"rewrite"}}` + "\n" + `{"key":"deletedFile","value":{"path":"model.safetensors"}}` + "\n"
	if rec := alice.do(http.MethodPost, "/repository/models/api/models/acme/tiny/commit/"+sha1, "application/x-ndjson", []byte(nd)); rec.Code != http.StatusBadRequest {
		t.Fatalf("commit to a commit sha = %d %s", rec.Code, rec.Body)
	}
	// A file named ".." is refused.
	nd = `{"key":"header","value":{"summary":"x"}}` + "\n" + `{"key":"file","value":{"path":"..","content":"","encoding":"base64"}}` + "\n"
	if rec := alice.do(http.MethodPost, "/repository/models/api/models/acme/tiny/commit/main", "application/x-ndjson", []byte(nd)); rec.Code != http.StatusBadRequest {
		t.Fatalf("file named .. = %d %s", rec.Code, rec.Body)
	}

	// A commit on a stale parent is refused.
	if code, out := alice.upload("acme/tiny", map[string]string{"x.bin": "X"}, nil, sha1); code != http.StatusConflict {
		t.Fatalf("stale parent = %d %v", code, out)
	}

	// Content uploaded to another repository cannot be committed here by its sha256.
	other := &hubClient{t: t, h: h, repo: "other", user: "alice"}
	other.json(http.MethodPost, "api/repos/create", map[string]any{"name": "secret", "organization": "acme"}, http.StatusOK)
	if code, _ := other.upload("acme/secret", map[string]string{"secret.bin": "TOP-SECRET"}, nil, ""); code != http.StatusOK {
		t.Fatalf("other upload = %d", code)
	}
	sum := sha256.Sum256([]byte("TOP-SECRET"))
	nd = `{"key":"header","value":{"summary":"steal"}}` + "\n" +
		`{"key":"lfsFile","value":{"path":"stolen.bin","algo":"sha256","oid":"` + hex.EncodeToString(sum[:]) + `","size":10}}` + "\n"
	if rec := alice.do(http.MethodPost, "/repository/models/api/models/acme/tiny/commit/main", "application/x-ndjson", []byte(nd)); rec.Code != http.StatusBadRequest {
		t.Fatalf("commit of another repository's content = %d %s", rec.Code, rec.Body)
	}

	// Upload links are bound to the object, the repository and expire; tampering fails.
	batch := alice.json(http.MethodPost, "acme/tiny.git/info/lfs/objects/batch", map[string]any{"operation": "upload",
		"objects": []map[string]any{{"oid": strings.Repeat("a", 64), "size": 3}}}, http.StatusOK)
	href := batch["objects"].([]any)[0].(map[string]any)["actions"].(map[string]any)["upload"].(map[string]any)["href"].(string)
	u, _ := url.Parse(href)
	tampered := strings.Replace(u.RequestURI(), strings.Repeat("a", 64), strings.Repeat("b", 64), 1)
	if rec := alice.do(http.MethodPut, tampered, "", []byte("abc")); rec.Code != http.StatusUnauthorized {
		t.Fatalf("tampered upload link = %d", rec.Code)
	}
	if rec := alice.do(http.MethodPut, u.RequestURI(), "", []byte("abc")); rec.Code != http.StatusBadRequest {
		t.Fatalf("content that does not match its oid = %d", rec.Code)
	}

	// A proxy takes no uploads.
	env.AddRepo(t, &core.Repository{Name: "hub", Format: huggingface.Name, Type: core.RepoProxy,
		Config: core.RepoConfig{Proxy: &core.ProxyConfig{RemoteURL: "https://huggingface.co"}}})
	env.AuthZ.Grant("alice", "repo:hub:write")
	proxy := &hubClient{t: t, h: h, repo: "hub", user: "alice"}
	proxy.json(http.MethodPost, "api/repos/create", map[string]any{"name": "x", "organization": "acme"}, http.StatusBadRequest)
	_ = io.Discard
}

// A hosted model's README.md card gives its version what the Hub derives
// from it: task, library, license and tags naming its base models and
// datasets, kept by later commits that leave the card alone.
func TestHostedModelCard(t *testing.T) {
	env := coretest.NewEnv(t)
	repo := env.AddRepo(t, &core.Repository{Name: "models", Format: huggingface.Name, Type: core.RepoHosted})
	env.Auth.AddUser("alice", "secret")
	env.AuthZ.Grant("alice", "repo:models:write", "repo:models:read")
	h := formats.NewHandler(env.Deps(), huggingface.New())
	alice := &hubClient{t: t, h: h, repo: "models", user: "alice"}
	alice.json(http.MethodPost, "api/repos/create", map[string]any{"name": "llama-ft", "organization": "acme"}, http.StatusOK)
	readme := "---\r\nlicense: llama3.1\nlibrary_name: peft\npipeline_tag: text-generation\nbase_model: meta-llama/Llama-3.1-8B\n" +
		"base_model_relation: adapter\ndatasets:\n  - acme/support-chats\ntags: [chat]\n---\n# Llama fine-tune\n"
	code, first := alice.upload("acme/llama-ft", map[string]string{"README.md": readme, "adapter.safetensors": "ADAPTER"}, nil, "")
	if code != http.StatusOK {
		t.Fatalf("commit = %d %v", code, first)
	}
	sha1 := first["commitOid"].(string)
	c, err := env.Components.GetComponent(t.Context(), repo.ID, "acme", "llama-ft", sha1)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"license": "llama3.1", "library_name": "peft", "pipeline_tag": "text-generation", "weights_bytes": float64(7)}
	for k, v := range want {
		if got := c.Attributes[k]; fmt.Sprint(got) != fmt.Sprint(v) {
			t.Errorf("%s = %v, want %v", k, got, v)
		}
	}
	bases := core.ModelBases(c.Attributes)
	if len(bases) != 1 || bases[0].Name != "meta-llama/Llama-3.1-8B" || bases[0].Relation != "adapter" {
		t.Errorf("bases = %+v (tags %v)", bases, c.Attributes["tags"])
	}
	if tags := fmt.Sprint(c.Attributes["tags"]); !strings.Contains(tags, "dataset:acme/support-chats") || !strings.Contains(tags, "chat") {
		t.Errorf("tags = %s", tags)
	}
	info := alice.json(http.MethodGet, "api/models/acme/llama-ft/revision/main", nil, http.StatusOK)
	if info["pipeline_tag"] != "text-generation" || fmt.Sprint(info["cardData"]) != "map[license:llama3.1]" {
		t.Errorf("revision = %v", info)
	}

	// A commit that leaves README.md alone keeps the card; deleting it drops it.
	code, second := alice.upload("acme/llama-ft", map[string]string{"adapter.safetensors": "ADAPTER-2"}, nil, sha1)
	if code != http.StatusOK {
		t.Fatalf("second commit = %d %v", code, second)
	}
	sha2 := second["commitOid"].(string)
	if c, _ := env.Components.GetComponent(t.Context(), repo.ID, "acme", "llama-ft", sha2); c == nil || c.Attributes["license"] != "llama3.1" || len(core.ModelBases(c.Attributes)) != 1 {
		t.Errorf("second commit = %+v", c)
	}
	code, third := alice.upload("acme/llama-ft", nil, []string{"README.md"}, sha2)
	if code != http.StatusOK {
		t.Fatalf("third commit = %d %v", code, third)
	}
	if c, _ := env.Components.GetComponent(t.Context(), repo.ID, "acme", "llama-ft", third["commitOid"].(string)); c == nil || c.Attributes["license"] != nil || c.Attributes["tags"] != nil {
		t.Errorf("without a card = %+v", c)
	}
}
