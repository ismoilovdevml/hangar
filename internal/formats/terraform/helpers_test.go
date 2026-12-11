package terraform_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/formats"
	"github.com/ismoilovdevml/hangar/internal/formats/terraform"
)

const base = "http://hangar.test"

type fixture struct {
	env    *coretest.Env
	h      http.Handler
	hosted *core.Repository
	now    time.Time
}

// newFixture mounts the format with a hosted repository "tf-hosted".
// alice may write it, bob may only read, carol may read nothing.
func newFixture(t *testing.T, mutate ...func(*coretest.Env, *core.Deps)) *fixture {
	t.Helper()
	env := coretest.NewEnv(t)
	f := &fixture{env: env, now: time.Now()}
	f.hosted = env.AddRepo(t, &core.Repository{Name: "tf-hosted", Format: terraform.Name, Type: core.RepoHosted})
	env.Auth.AddUser("alice", "secret")
	env.Auth.AddUser("bob", "secret")
	env.Auth.AddUser("carol", "secret")
	env.AuthZ.Grant("alice", "repo:*:read", "repo:tf-hosted:write")
	env.AuthZ.Grant("bob", "repo:*:read")
	deps := env.Deps()
	deps.BaseURL = base
	for _, m := range mutate {
		m(env, &deps)
	}
	f.h = formats.NewHandler(deps, terraform.NewWithOptions(terraform.Options{
		Key: []byte("0123456789abcdef0123456789abcdef"), Now: func() time.Time { return f.now },
	}))
	return f
}

func (f *fixture) do(t *testing.T, method, path string, body []byte, user ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, strings.TrimPrefix(path, base), bytes.NewReader(body))
	if len(user) == 1 {
		req.SetBasicAuth(user[0], "secret")
	}
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	return rec
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %s: %v", rec.Body.String(), err)
	}
	return v
}

func sha(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// providerZip is a provider archive holding one fake binary.
func providerZip(t *testing.T, typ, version string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("terraform-provider-" + typ + "_v" + version)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(w, "#!/bin/sh\necho "+typ+" "+version+"\n")
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// moduleTarGz is a module archive with the given files.
func moduleTarGz(t *testing.T, files map[string]string, extra ...tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(tw, body)
	}
	for _, h := range extra {
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type versionDoc struct {
	Archives map[string]struct {
		URL    string   `json:"url"`
		Hashes []string `json:"hashes"`
	} `json:"archives"`
}

type indexDoc struct {
	Versions map[string]struct{} `json:"versions"`
}
