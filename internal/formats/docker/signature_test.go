package docker_test

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats/docker"
)

func pemPublic(t *testing.T, k crypto.PublicKey) string {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

// cosignSign pushes a cosign tag-based signature of digest to image: the
// simplesigning payload as a blob and a manifest tagged sha256-<hex>.sig.
func (tr *testReg) cosignSign(image string, signed core.Digest, names core.Digest, sign func(payload []byte) []byte) {
	tr.t.Helper()
	payload, _ := json.Marshal(map[string]any{
		"critical": map[string]any{
			"identity": map[string]any{"docker-reference": image},
			"image":    map[string]any{"docker-manifest-digest": string(names)},
			"type":     "cosign container image signature",
		},
		"optional": nil,
	})
	tr.pushBlob(image, payload, alice)
	cfg := []byte(`{"architecture":"","config":{},"os":"","rootfs":{"type":"layers","diff_ids":[]}}`)
	tr.pushBlob(image, cfg, alice)
	m, _ := json.Marshal(map[string]any{
		"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json",
		"config": map[string]any{"mediaType": "application/vnd.oci.image.config.v1+json", "digest": core.SHA256Of(cfg), "size": len(cfg)},
		"layers": []any{map[string]any{
			"mediaType": "application/vnd.dev.cosign.simplesigning.v1+json", "digest": core.SHA256Of(payload), "size": len(payload),
			"annotations": map[string]string{"dev.cosignproject.cosign/signature": base64.StdEncoding.EncodeToString(sign(payload))},
		}},
	})
	tag := strings.Replace(string(signed), ":", "-", 1) + ".sig"
	resp, body := tr.do(http.MethodPut, "/v2/"+image+"/manifests/"+tag, m, alice, header("Content-Type", "application/vnd.oci.image.manifest.v1+json"))
	tr.expect(resp, body, http.StatusCreated)
}

func TestSignaturePolicy(t *testing.T) {
	trusted, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	edPub, edKey, _ := ed25519.GenerateKey(rand.Reader)
	ecdsaSigner := func(k *ecdsa.PrivateKey) func([]byte) []byte {
		return func(p []byte) []byte {
			sum := sha256.Sum256(p)
			sig, _ := ecdsa.SignASN1(rand.Reader, k, sum[:])
			return sig
		}
	}
	tr := newTestReg(t)
	tr.env.AddRepo(t, &core.Repository{Name: "docker-prod", Format: "docker", Type: core.RepoHosted,
		Config: core.RepoConfig{Format: map[string]any{"signature_policy": map[string]any{
			"enforce": true, "keys": []any{pemPublic(t, &trusted.PublicKey) + pemPublic(t, edPub)}}}}})
	tr.env.AuthZ.Grant("bob", "repo:docker-prod:read")
	bob := basic("bob", "secret")
	get := func(ref string, method string) int {
		resp, _ := tr.do(method, "/v2/docker-prod/app/manifests/"+ref, nil, bob,
			header("Accept", "application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json"))
		return resp.StatusCode
	}

	img := newImage("signed")
	tr.pushImage("docker-prod/app", "1.0", img, alice)
	if code := get("1.0", http.MethodGet); code != http.StatusForbidden {
		t.Fatalf("unsigned pull = %d, want 403", code)
	}
	if code := get("1.0", http.MethodHead); code != http.StatusOK {
		t.Fatalf("HEAD of an unsigned image = %d, want 200", code)
	}
	if resp, _ := tr.do(http.MethodGet, "/v2/docker-prod/app/manifests/1.0", nil, alice); resp.StatusCode != http.StatusOK {
		t.Fatalf("a publisher reading the unsigned image to sign it = %d, want 200", resp.StatusCode)
	}
	tr.cosignSign("docker-prod/app", img.digest, img.digest, ecdsaSigner(trusted))
	for _, ref := range []string{"1.0", string(img.digest)} {
		if code := get(ref, http.MethodGet); code != http.StatusOK {
			t.Errorf("signed pull of %s = %d, want 200", ref, code)
		}
	}
	sigTag := strings.Replace(string(img.digest), ":", "-", 1) + ".sig"
	if code := get(sigTag, http.MethodGet); code != http.StatusOK {
		t.Errorf("the signature itself = %d, want 200", code)
	}

	// A key the policy does not list, and a signature replayed from another image.
	foreign := newImage("foreign")
	tr.pushImage("docker-prod/app", "2.0", foreign, alice)
	tr.cosignSign("docker-prod/app", foreign.digest, foreign.digest, ecdsaSigner(other))
	if code := get("2.0", http.MethodGet); code != http.StatusForbidden {
		t.Errorf("image signed by an unknown key = %d, want 403", code)
	}
	replay := newImage("replay")
	tr.pushImage("docker-prod/app", "3.0", replay, alice)
	tr.cosignSign("docker-prod/app", replay.digest, img.digest, ecdsaSigner(trusted)) // payload names img
	if code := get("3.0", http.MethodGet); code != http.StatusForbidden {
		t.Errorf("signature naming another digest = %d, want 403", code)
	}

	// A signed index covers its platform manifests pulled by digest (Ed25519 key).
	amd, arm := newImage("amd64"), newImage("arm64")
	tr.pushImage("docker-prod/app", string(amd.digest), amd, alice)
	tr.pushImage("docker-prod/app", string(arm.digest), arm, alice)
	idx, _ := json.Marshal(map[string]any{"schemaVersion": 2, "mediaType": "application/vnd.oci.image.index.v1+json",
		"manifests": []any{
			map[string]any{"mediaType": "application/vnd.oci.image.manifest.v1+json", "digest": amd.digest, "size": len(amd.manifest), "platform": map[string]string{"os": "linux", "architecture": "amd64"}},
			map[string]any{"mediaType": "application/vnd.oci.image.manifest.v1+json", "digest": arm.digest, "size": len(arm.manifest), "platform": map[string]string{"os": "linux", "architecture": "arm64"}},
		}})
	resp, body := tr.do(http.MethodPut, "/v2/docker-prod/app/manifests/multi", idx, alice, header("Content-Type", "application/vnd.oci.image.index.v1+json"))
	tr.expect(resp, body, http.StatusCreated)
	if code := get(string(arm.digest), http.MethodGet); code != http.StatusForbidden {
		t.Errorf("platform manifest of an unsigned index = %d, want 403", code)
	}
	tr.cosignSign("docker-prod/app", core.SHA256Of(idx), core.SHA256Of(idx), func(p []byte) []byte { return ed25519.Sign(edKey, p) })
	for _, ref := range []string{"multi", string(arm.digest)} {
		if code := get(ref, http.MethodGet); code != http.StatusOK {
			t.Errorf("signed index: pull of %s = %d, want 200", ref, code)
		}
	}

	// The policy cannot be stepped around: an unsigned image read as a blob
	// by its digest (HEAD tells the digest), tagged like a signature, or
	// carrying a subject like an attestation is still refused.
	evil := newImage("evil")
	tr.pushImage("docker-prod/app", "4.0", evil, alice)
	if resp, _ := tr.do(http.MethodGet, "/v2/docker-prod/app/blobs/"+string(evil.digest), nil, bob); resp.StatusCode != http.StatusForbidden {
		t.Errorf("unsigned manifest read as a blob = %d, want 403", resp.StatusCode)
	}
	if resp, _ := tr.do(http.MethodGet, "/v2/docker-prod/app/blobs/"+string(img.digest), nil, bob); resp.StatusCode != http.StatusOK {
		t.Errorf("signed manifest read as a blob = %d, want 200", resp.StatusCode)
	}
	if resp, _ := tr.do(http.MethodGet, "/v2/docker-prod/app/blobs/"+string(core.SHA256Of(evil.layer)), nil, bob); resp.StatusCode != http.StatusOK {
		t.Errorf("a layer blob = %d, want 200 (layers are content, not images)", resp.StatusCode)
	}
	fakeSig := "sha256-" + strings.Repeat("e", 64) + ".sig"
	tr.pushImage("docker-prod/app", fakeSig, evil, alice)
	if code := get(fakeSig, http.MethodGet); code != http.StatusForbidden {
		t.Errorf("unsigned image tagged like a signature = %d, want 403", code)
	}
	withSubject := newImage("subject", "subject", `{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"`+string(img.digest)+`","size":1}`)
	tr.pushImage("docker-prod/app", "5.0", withSubject, alice)
	if code := get(string(withSubject.digest), http.MethodGet); code != http.StatusForbidden {
		t.Errorf("unsigned image with a subject = %d, want 403", code)
	}

	// A layer that is not a signature, attestation or SBOM (a WASM module)
	// makes a runnable artifact, whatever its tag says.
	wasm := []byte("\x00asm\x01\x00\x00\x00")
	tr.pushBlob("docker-prod/app", wasm, alice)
	wcfg := []byte(`{}`)
	tr.pushBlob("docker-prod/app", wcfg, alice)
	wm, _ := json.Marshal(map[string]any{
		"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json",
		"config": map[string]any{"mediaType": "application/vnd.wasm.config.v0+json", "digest": core.SHA256Of(wcfg), "size": len(wcfg)},
		"layers": []any{map[string]any{"mediaType": "application/vnd.wasm.content.layer.v1+wasm", "digest": core.SHA256Of(wasm), "size": len(wasm)}},
	})
	wasmSig := "sha256-" + strings.Repeat("f", 64) + ".sig"
	resp, body = tr.do(http.MethodPut, "/v2/docker-prod/app/manifests/"+wasmSig, wm, alice, header("Content-Type", "application/vnd.oci.image.manifest.v1+json"))
	tr.expect(resp, body, http.StatusCreated)
	if code := get(wasmSig, http.MethodGet); code != http.StatusForbidden {
		t.Errorf("unsigned WASM module tagged like a signature = %d, want 403", code)
	}

	// Repositories without a policy serve unsigned images.
	tr.pushImage("docker-hosted/app", "1.0", newImage("plain"), alice)
	if resp, _ := tr.do(http.MethodGet, "/v2/docker-hosted/app/manifests/1.0", nil, alice); resp.StatusCode != http.StatusOK {
		t.Errorf("repository without a policy = %d", resp.StatusCode)
	}
}

func TestSignaturePolicyValidate(t *testing.T) {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKIXPublicKey(&k.PublicKey)
	pub := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	priv, _ := x509.MarshalECPrivateKey(k)
	f := docker.New()
	for name, tc := range map[string]struct {
		typ    core.RepoType
		policy map[string]any
		ok     bool
	}{
		"enforced with a key": {core.RepoHosted, map[string]any{"enforce": true, "keys": []any{pub}}, true},
		"proxy":               {core.RepoProxy, map[string]any{"enforce": true, "keys": []any{pub}}, true},
		"off without keys":    {core.RepoHosted, map[string]any{"enforce": false}, true},
		"enforced, no key":    {core.RepoHosted, map[string]any{"enforce": true}, false},
		"private key":         {core.RepoHosted, map[string]any{"enforce": true, "keys": []any{string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: priv}))}}, false},
		"not PEM":             {core.RepoHosted, map[string]any{"enforce": true, "keys": []any{"ssh-ed25519 AAAA"}}, false},
		"group":               {core.RepoGroup, map[string]any{"enforce": true, "keys": []any{pub}}, false},
	} {
		repo := &core.Repository{Name: "r", Format: "docker", Type: tc.typ, Config: core.RepoConfig{Format: map[string]any{"signature_policy": tc.policy}}}
		err := f.Validate(repo)
		if (err == nil) != tc.ok {
			t.Errorf("%s: Validate = %v, want ok=%v", name, err, tc.ok)
		}
		if err != nil && !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%s: error %v is not ErrInvalid", name, err)
		}
	}
}
