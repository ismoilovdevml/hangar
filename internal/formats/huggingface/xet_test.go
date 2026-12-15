package huggingface_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pierrec/lz4/v4"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/formats"
	"github.com/ismoilovdevml/hangar/internal/formats/huggingface"
)

// xetRaw is the 32 bytes Xet stores for a hash written as hex: four
// little-endian u64, each written as 16 hex digits.
func xetRaw(h string) []byte {
	out := make([]byte, 32)
	for i := range 4 {
		v, _ := strconv.ParseUint(h[16*i:16*i+16], 16, 64)
		binary.LittleEndian.PutUint64(out[8*i:], v)
	}
	return out
}

func lz4Frame(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := lz4.NewWriter(&buf)
	if _, err := w.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// bg4Split groups the bytes 0, 1, 2 and 3 of every 4-byte word.
func bg4Split(b []byte) []byte {
	var g [4][]byte
	for i, c := range b {
		g[i%4] = append(g[i%4], c)
	}
	return append(append(append(g[0], g[1]...), g[2]...), g[3]...)
}

// xorbOf serializes chunks with the given schemes (0 none, 1 LZ4, 2 byte
// grouping + LZ4) and a footer.
func xorbOf(t *testing.T, chunks [][]byte, schemes []byte) []byte {
	t.Helper()
	var x bytes.Buffer
	for i, c := range chunks {
		data := c
		switch schemes[i] {
		case 1:
			data = lz4Frame(t, c)
		case 2:
			data = lz4Frame(t, bg4Split(c))
		}
		hd := []byte{0, byte(len(data)), byte(len(data) >> 8), byte(len(data) >> 16), schemes[i], byte(len(c)), byte(len(c) >> 8), byte(len(c) >> 16)}
		x.Write(hd)
		x.Write(data)
	}
	x.WriteString("XETBLOB")
	x.Write(make([]byte, 64)) // the rest of a footer, not read
	return x.Bytes()
}

type shardRange struct {
	xorb       string
	bytes      int
	start, end uint32
}

type shardFile struct {
	hash   string
	sha256 string
	verify bool
	ranges []shardRange
}

// shardOf serializes the file section of a shard with its header and footer.
func shardOf(files []shardFile) []byte {
	var b bytes.Buffer
	b.Write([]byte{'H', 'F', 'R', 'e', 'p', 'o', 'M', 'e', 't', 'a', 'D', 'a', 't', 'a', 0, 85, 105, 103, 69, 106, 123,
		129, 87, 131, 165, 189, 217, 92, 205, 209, 74, 169})
	u64 := func(v uint64) { _ = binary.Write(&b, binary.LittleEndian, v) }
	u32 := func(v uint32) { _ = binary.Write(&b, binary.LittleEndian, v) }
	u64(2)
	u64(200)
	for _, f := range files {
		var flags uint32
		if f.verify {
			flags |= 1 << 31
		}
		if f.sha256 != "" {
			flags |= 1 << 30
		}
		b.Write(xetRaw(f.hash))
		u32(flags)
		u32(uint32(len(f.ranges)))
		u64(0)
		for _, r := range f.ranges {
			b.Write(xetRaw(r.xorb))
			u32(0)
			u32(uint32(r.bytes))
			u32(r.start)
			u32(r.end)
		}
		if f.verify {
			for range f.ranges {
				b.Write(make([]byte, 48))
			}
		}
		if f.sha256 != "" {
			sum, _ := hex.DecodeString(f.sha256)
			// Xet keeps a sha256 as four big-endian u64 in its little-endian hash.
			var raw [32]byte
			for i := range 4 {
				binary.LittleEndian.PutUint64(raw[8*i:], binary.BigEndian.Uint64(sum[8*i:]))
			}
			b.Write(raw[:])
			b.Write(make([]byte, 16))
		}
	}
	b.Write(bytes.Repeat([]byte{0xff}, 32))
	b.Write(make([]byte, 16))
	footer := make([]byte, 200)
	binary.LittleEndian.PutUint64(footer[0:], 1)
	binary.LittleEndian.PutUint64(footer[8:], 48)
	b.Write(footer)
	return b.Bytes()
}

func hexHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// An upload through Xet: the CAS token, xorbs, a shard describing the
// files (rebuilt and checked against their sha256), then the usual commit.
func TestXetUpload(t *testing.T) {
	env := coretest.NewEnv(t)
	env.BaseURL = "https://hangar.example.com"
	repo := env.AddRepo(t, &core.Repository{Name: "models", Format: huggingface.Name, Type: core.RepoHosted})
	env.AddRepo(t, &core.Repository{Name: "other", Format: huggingface.Name, Type: core.RepoHosted})
	env.Auth.AddUser("alice", "secret")
	env.Auth.AddUser("bob", "secret")
	env.AuthZ.Grant("alice", "repo:models:write", "repo:models:read", "repo:other:write")
	env.AuthZ.Grant("bob", "repo:models:read")
	h := formats.NewHandler(env.Deps(), huggingface.New())
	alice := &hubClient{t: t, h: h, repo: "models", user: "alice"}
	alice.json(http.MethodPost, "api/repos/create", map[string]any{"name": "tiny", "organization": "acme"}, http.StatusOK)

	// The token: JSON for hf_xet, headers for huggingface_hub; readers get none.
	bob := &hubClient{t: t, h: h, repo: "models", user: "bob"}
	bob.json(http.MethodGet, "api/models/acme/tiny/xet-write-token/main", nil, http.StatusForbidden)
	rec := alice.do(http.MethodGet, "/repository/models/api/models/acme/tiny/xet-write-token/main", "", nil)
	var tok struct {
		CasURL      string `json:"casUrl"`
		Exp         int64  `json:"exp"`
		AccessToken string `json:"accessToken"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &tok) != nil || tok.CasURL != "https://hangar.example.com/repository/models/_xet" ||
		rec.Header().Get("X-Xet-Access-Token") != tok.AccessToken || rec.Header().Get("X-Xet-Cas-Url") != tok.CasURL || tok.Exp == 0 {
		t.Fatalf("token = %d %s %v", rec.Code, rec.Body, rec.Header())
	}
	cas := func(method, path, token string, body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	base := "/repository/models/_xet"

	// Three chunks, one per compression scheme; the file spans two xorbs.
	c1 := bytes.Repeat([]byte("weights-"), 300) // LZ4
	c2 := []byte("a small uncompressed chunk")  // none
	c3 := make([]byte, 4099)                    // byte grouping: float-like, odd length
	for i := range c3 {
		c3[i] = byte(i * 7 % 251)
	}
	x1 := strings.Repeat("1a", 32)
	x2 := strings.Repeat("2b", 32)
	if rec := cas(http.MethodPost, base+"/v1/xorbs/default/"+x1, tok.AccessToken, xorbOf(t, [][]byte{c1, c2}, []byte{1, 0})); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `"was_inserted":true`) {
		t.Fatalf("xorb 1 = %d %s", rec.Code, rec.Body)
	}
	if rec := cas(http.MethodPost, base+"/v1/xorbs/default/"+x2, tok.AccessToken, xorbOf(t, [][]byte{c3}, []byte{2})); rec.Code != http.StatusOK {
		t.Fatalf("xorb 2 = %d %s", rec.Code, rec.Body)
	}
	if rec := cas(http.MethodPost, base+"/v1/xorbs/default/"+x2, tok.AccessToken, xorbOf(t, [][]byte{c3}, []byte{2})); !strings.Contains(rec.Body.String(), `"was_inserted":false`) {
		t.Fatalf("xorb again = %s", rec.Body)
	}
	if rec := cas(http.MethodHead, base+"/v1/xorbs/default/"+x2, tok.AccessToken, nil); rec.Code != http.StatusOK {
		t.Fatalf("head xorb = %d", rec.Code)
	}
	// Endpoints Hangar does not offer answer 404, so the client uses the others.
	for _, p := range []string{"/v1/chunks/default-merkledb/" + x1, "/v1/xorb-grants/default/" + x1} {
		method := http.MethodGet
		if strings.Contains(p, "grants") {
			method = http.MethodPost
		}
		if rec := cas(method, base+p, tok.AccessToken, nil); rec.Code != http.StatusNotFound {
			t.Errorf("%s = %d", p, rec.Code)
		}
	}
	if rec := cas(http.MethodPost, base+"/v1/telemetry", tok.AccessToken, []byte(`{}`)); rec.Code != http.StatusOK {
		t.Errorf("telemetry = %d", rec.Code)
	}

	weights := append(append(append([]byte{}, c1...), c2...), c3...)
	sum := sha256.Sum256(weights)
	shaW := hex.EncodeToString(sum[:])
	cfg := []byte(`{"model_type":"gpt2"}`)
	xcfg := strings.Repeat("3c", 32)
	if rec := cas(http.MethodPost, base+"/v1/xorbs/default/"+xcfg, tok.AccessToken, xorbOf(t, [][]byte{cfg}, []byte{0})); rec.Code != http.StatusOK {
		t.Fatal(rec.Body)
	}
	shard := shardOf([]shardFile{
		{hash: strings.Repeat("aa", 32), sha256: shaW, verify: true, ranges: []shardRange{{x1, len(c1) + len(c2), 0, 2}, {x2, len(c3), 0, 1}}},
		{hash: strings.Repeat("bb", 32), sha256: hexHash(string(cfg)), ranges: []shardRange{{xcfg, len(cfg), 0, 1}}},
	})
	if rec := cas(http.MethodPost, base+"/v1/shards", tok.AccessToken, shard); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"result":1`) {
		t.Fatalf("shard = %d %s", rec.Code, rec.Body)
	}

	// The commit names the files by sha256, as after an LFS upload.
	nd := `{"key":"header","value":{"summary":"xet upload"}}` + "\n" +
		`{"key":"lfsFile","value":{"path":"model.safetensors","algo":"sha256","oid":"` + shaW + `","size":` + strconv.Itoa(len(weights)) + `}}` + "\n" +
		`{"key":"lfsFile","value":{"path":"config.json","algo":"sha256","oid":"` + hexHash(string(cfg)) + `","size":` + strconv.Itoa(len(cfg)) + `}}` + "\n"
	if rec := alice.do(http.MethodPost, "/repository/models/api/models/acme/tiny/commit/main", "application/x-ndjson", []byte(nd)); rec.Code != http.StatusOK {
		t.Fatalf("commit = %d %s", rec.Code, rec.Body)
	}
	if rec := bob.do(http.MethodGet, "/repository/models/acme/tiny/resolve/main/model.safetensors", "", nil); rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), weights) {
		t.Fatalf("download = %d, %d bytes", rec.Code, rec.Body.Len())
	}
	if rec := bob.do(http.MethodHead, "/repository/models/acme/tiny/resolve/main/model.safetensors", "", nil); rec.Header().Get("X-Xet-Hash") != "" {
		t.Error("downloads must not point clients at Xet")
	}
	if _, err := env.Components.GetAsset(t.Context(), repo.ID, "_xet/xorbs/"+x1); err != nil {
		t.Errorf("xorb asset: %v", err)
	}

	// Refusals: a sha256 the chunks do not hash to, a xorb of no upload, a
	// broken xorb, another repository's token, no token, a forged one.
	bad := shardOf([]shardFile{{hash: strings.Repeat("cc", 32), sha256: strings.Repeat("0", 64), ranges: []shardRange{{x2, len(c3), 0, 1}}}})
	if rec := cas(http.MethodPost, base+"/v1/shards", tok.AccessToken, bad); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "sha256") {
		t.Errorf("wrong sha256 = %d %s", rec.Code, rec.Body)
	}
	unknown := shardOf([]shardFile{{hash: strings.Repeat("dd", 32), ranges: []shardRange{{strings.Repeat("ee", 32), 10, 0, 1}}}})
	if rec := cas(http.MethodPost, base+"/v1/shards", tok.AccessToken, unknown); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "was not uploaded") {
		t.Errorf("unknown xorb = %d %s", rec.Code, rec.Body)
	}
	past := shardOf([]shardFile{{hash: strings.Repeat("dd", 32), ranges: []shardRange{{x1, 10, 1, 5}}}})
	if rec := cas(http.MethodPost, base+"/v1/shards", tok.AccessToken, past); rec.Code != http.StatusBadRequest {
		t.Errorf("chunks past the xorb = %d %s", rec.Code, rec.Body)
	}
	if rec := cas(http.MethodPost, base+"/v1/xorbs/default/"+strings.Repeat("4d", 32), tok.AccessToken, []byte{1, 2, 3, 4, 5, 6, 7, 8, 9}); rec.Code != http.StatusBadRequest {
		t.Errorf("broken xorb = %d %s", rec.Code, rec.Body)
	}
	other := &hubClient{t: t, h: h, repo: "other", user: "alice"}
	other.json(http.MethodPost, "api/repos/create", map[string]any{"name": "x", "organization": "acme"}, http.StatusOK)
	rec = other.do(http.MethodGet, "/repository/other/api/models/acme/x/xet-write-token/main", "", nil)
	var otherTok struct {
		AccessToken string `json:"accessToken"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &otherTok)
	for name, tc := range map[string]struct {
		token string
		want  int
	}{"other repository": {otherTok.AccessToken, http.StatusForbidden}, "none": {"", http.StatusUnauthorized}, "forged": {"hgr_forged", http.StatusUnauthorized}} {
		// Another repository's token is refused (403, or 401 where the scope
		// check answers as for a token that does not apply).
		if rec := cas(http.MethodPost, base+"/v1/shards", tc.token, shard); rec.Code != tc.want && (tc.want != http.StatusForbidden || rec.Code != http.StatusUnauthorized) {
			t.Errorf("%s token = %d, want %d", name, rec.Code, tc.want)
		}
	}
	// A read token is not offered: downloads are plain HTTP.
	if rec := alice.do(http.MethodGet, "/repository/models/api/models/acme/tiny/xet-read-token/main", "", nil); rec.Code != http.StatusNotImplemented {
		t.Errorf("read token = %d", rec.Code)
	}
}

// Xorbs stay while clients may count on them (hf_xet remembers what it
// uploaded for three weeks): a xorb a shard used is kept, one unused for
// 30 days goes. A shard cannot ask for more bytes than its chunks hold.
func TestXetXorbsKeptWhileUsed(t *testing.T) {
	env := coretest.NewEnv(t)
	env.BaseURL = "https://hangar.example.com"
	repo := env.AddRepo(t, &core.Repository{Name: "models", Format: huggingface.Name, Type: core.RepoHosted})
	env.Auth.AddUser("alice", "secret")
	env.AuthZ.Grant("alice", "repo:models:write", "repo:models:read")
	env.AuthZ.Grant("system", "repo:*:read", "repo:*:delete")
	now := time.Now()
	clock := func() time.Time { return now }
	env.Components.Clock = clock
	h := formats.NewHandler(env.Deps(), huggingface.NewWithOptions(huggingface.Options{Now: clock}))
	alice := &hubClient{t: t, h: h, repo: "models", user: "alice"}
	alice.json(http.MethodPost, "api/repos/create", map[string]any{"name": "tiny", "organization": "acme"}, http.StatusOK)
	rec := alice.do(http.MethodGet, "/repository/models/api/models/acme/tiny/xet-write-token/main", "", nil)
	var tok struct {
		AccessToken string `json:"accessToken"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &tok); err != nil {
		t.Fatal(err)
	}
	cas := func(method, path string, body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/repository/models/_xet"+path, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	upload := func(hash, content string) {
		t.Helper()
		if rec := cas(http.MethodPost, "/v1/xorbs/default/"+hash, xorbOf(t, [][]byte{[]byte(content)}, []byte{0})); rec.Code != http.StatusOK {
			t.Fatalf("xorb %s = %d %s", hash, rec.Code, rec.Body)
		}
	}
	shard := func(hash, content string) {
		t.Helper()
		s := shardOf([]shardFile{{hash: hexHash("file-" + content), sha256: hexHash(content), ranges: []shardRange{{hash, len(content), 0, 1}}}})
		if rec := cas(http.MethodPost, "/v1/shards", s); rec.Code != http.StatusOK {
			t.Fatalf("shard of %s = %d %s", hash, rec.Code, rec.Body)
		}
	}
	held := func(hash string) bool {
		_, err := env.Components.GetAsset(t.Context(), repo.ID, "_xet/xorbs/"+hash)
		return err == nil
	}
	used, unused, later := strings.Repeat("1a", 32), strings.Repeat("2b", 32), strings.Repeat("3c", 32)
	upload(used, "kept weights")
	upload(unused, "forgotten")
	shard(used, "kept weights")

	// 25 days on, the client uploads the same content again: its shard
	// names the xorb without uploading it (hf_xet's own cache).
	now = now.Add(25 * 24 * time.Hour)
	shard(used, "kept weights")
	// 35 days after the start: the unused xorb goes, the one used on day 25 stays.
	now = now.Add(10 * 24 * time.Hour)
	upload(later, "new weights")
	shard(later, "new weights")
	// The collection runs after the shard's answer.
	for deadline := time.Now().Add(10 * time.Second); held(unused) && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if held(unused) || !held(used) || !held(later) {
		t.Fatalf("after 35 days: unused %v, used %v, new %v", held(unused), held(used), held(later))
	}

	// A range claiming more bytes than its chunks can hold is refused.
	big := shardOf([]shardFile{{hash: hexHash("big"), ranges: []shardRange{{later, 200 << 10, 0, 1}}}})
	if rec := cas(http.MethodPost, "/v1/shards", big); rec.Code != http.StatusBadRequest {
		t.Fatalf("an oversized range = %d %s", rec.Code, rec.Body)
	}
}
