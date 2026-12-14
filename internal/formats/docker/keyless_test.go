package docker_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	protobundle "github.com/sigstore/protobuf-specs/gen/pb-go/bundle/v1"
	protocommon "github.com/sigstore/protobuf-specs/gen/pb-go/common/v1"
	protodsse "github.com/sigstore/protobuf-specs/gen/pb-go/dsse"
	protorekor "github.com/sigstore/protobuf-specs/gen/pb-go/rekor/v1"
	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/root"
	sigca "github.com/sigstore/sigstore-go/pkg/testing/ca"
	"github.com/sigstore/sigstore-go/pkg/tlog"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/ismoilovdevml/hangar/internal/core"
)

const (
	ghIssuer   = "https://token.actions.githubusercontent.com"
	ghWorkflow = "https://github.com/acme/app/.github/workflows/release.yml@refs/heads/main"
)

// trustedRootJSON is the trusted_root.json of a test Sigstore.
func trustedRootJSON(t *testing.T, ca *sigca.VirtualSigstore) string {
	t.Helper()
	// The test Sigstore keys its Rekor log by the hex text of the log ID;
	// a trusted_root.json carries the raw ID.
	logs := map[string]*root.TransparencyLog{}
	for _, l := range ca.RekorLogs() {
		raw, err := hex.DecodeString(string(l.ID))
		if err != nil {
			raw = l.ID
		}
		c := *l
		c.ID = raw
		logs[hex.EncodeToString(raw)] = &c
	}
	tr, err := root.NewTrustedRoot(root.TrustedRootMediaType01, ca.FulcioCertificateAuthorities(), ca.CTLogs(), ca.TimestampingAuthorities(), logs)
	if err != nil {
		t.Fatal(err)
	}
	b, err := tr.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// legacySign pushes a cosign 2 keyless signature of digest: the .sig tag
// whose layer carries the Fulcio certificate and the Rekor bundle.
func (tr *testReg) legacySign(ca *sigca.VirtualSigstore, image string, d core.Digest, identity string) {
	tr.t.Helper()
	payload, _ := json.Marshal(map[string]any{"critical": map[string]any{
		"identity": map[string]any{"docker-reference": image}, "image": map[string]any{"docker-manifest-digest": string(d)},
		"type": "cosign container image signature"}, "optional": nil})
	e, err := ca.Sign(identity, ghIssuer, payload)
	if err != nil {
		tr.t.Fatal(err)
	}
	vc, _ := e.VerificationContent()
	cert := vc.(*bundle.Certificate).Certificate()
	sc, _ := e.SignatureContent()
	sig := sc.MessageSignatureContent().Signature()
	entries, _ := e.TlogEntries()
	tle := entries[0].TransparencyLogEntry()
	rp := tlog.RekorPayload{Body: base64.StdEncoding.EncodeToString(tle.GetCanonicalizedBody()), IntegratedTime: tle.GetIntegratedTime(),
		LogIndex: tle.GetLogIndex(), LogID: hex.EncodeToString(tle.GetLogId().GetKeyId())}
	// The test Sigstore keeps the entry's signed timestamp to itself: sign
	// the payload as Rekor does.
	set, err := ca.RekorSignPayload(rp)
	if err != nil {
		tr.t.Fatal(err)
	}
	rb, _ := json.Marshal(map[string]any{"SignedEntryTimestamp": base64.StdEncoding.EncodeToString(set), "Payload": rp})
	tr.pushBlob(image, payload, alice)
	cfg := []byte(`{"architecture":"","config":{},"os":"","rootfs":{"type":"layers","diff_ids":[]}}`)
	tr.pushBlob(image, cfg, alice)
	m, _ := json.Marshal(map[string]any{
		"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json",
		"config": map[string]any{"mediaType": "application/vnd.oci.image.config.v1+json", "digest": core.SHA256Of(cfg), "size": len(cfg)},
		"layers": []any{map[string]any{
			"mediaType": "application/vnd.dev.cosign.simplesigning.v1+json", "digest": core.SHA256Of(payload), "size": len(payload),
			"annotations": map[string]string{
				"dev.cosignproject.cosign/signature": base64.StdEncoding.EncodeToString(sig),
				"dev.sigstore.cosign/certificate":    string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})),
				"dev.sigstore.cosign/bundle":         string(rb),
			},
		}},
	})
	tag := strings.Replace(string(d), ":", "-", 1) + ".sig"
	resp, body := tr.do(http.MethodPut, "/v2/"+image+"/manifests/"+tag, m, alice, header("Content-Type", "application/vnd.oci.image.manifest.v1+json"))
	tr.expect(resp, body, http.StatusCreated)
}

// bundleSign attaches a cosign 3 signature of digest: a Sigstore bundle
// (DSSE in-toto statement naming the digest) as a referrer.
func (tr *testReg) bundleSign(ca *sigca.VirtualSigstore, image string, d core.Digest, identity, predicate string) {
	tr.t.Helper()
	statement, _ := json.Marshal(map[string]any{"_type": "https://in-toto.io/Statement/v1",
		"subject": []any{map[string]any{"digest": map[string]string{"sha256": d.Hex()}}}, "predicateType": predicate, "predicate": map[string]any{}})
	e, err := ca.AttestAtTime(identity, ghIssuer, statement, time.Now(), true)
	if err != nil {
		tr.t.Fatal(err)
	}
	vc, _ := e.VerificationContent()
	cert := vc.(*bundle.Certificate).Certificate()
	sc, _ := e.SignatureContent()
	env := sc.EnvelopeContent().RawEnvelope()
	entries, _ := e.TlogEntries()
	payload, _ := base64.StdEncoding.DecodeString(env.Payload)
	// As public Rekor logs it: the entry's kind and a signed entry timestamp
	// next to the inclusion proof (the test Sigstore leaves both out).
	tle := entries[0].TransparencyLogEntry()
	tle.KindVersion = &protorekor.KindVersion{Kind: "dsse", Version: "0.0.1"}
	set, err := ca.RekorSignPayload(tlog.RekorPayload{Body: base64.StdEncoding.EncodeToString(tle.GetCanonicalizedBody()),
		IntegratedTime: tle.GetIntegratedTime(), LogIndex: tle.GetLogIndex(), LogID: hex.EncodeToString(tle.GetLogId().GetKeyId())})
	if err != nil {
		tr.t.Fatal(err)
	}
	tle.InclusionPromise = &protorekor.InclusionPromise{SignedEntryTimestamp: set}
	var sigs []*protodsse.Signature
	for _, s := range env.Signatures {
		raw, _ := base64.StdEncoding.DecodeString(s.Sig)
		sigs = append(sigs, &protodsse.Signature{Sig: raw, Keyid: s.KeyID})
	}
	pb := &protobundle.Bundle{
		MediaType: "application/vnd.dev.sigstore.bundle.v0.3+json",
		VerificationMaterial: &protobundle.VerificationMaterial{
			Content:     &protobundle.VerificationMaterial_Certificate{Certificate: &protocommon.X509Certificate{RawBytes: cert.Raw}},
			TlogEntries: []*protorekor.TransparencyLogEntry{tle},
		},
		Content: &protobundle.Bundle_DsseEnvelope{DsseEnvelope: &protodsse.Envelope{Payload: payload, PayloadType: env.PayloadType, Signatures: sigs}},
	}
	tr.pushBundle(image, d, pb)
}

// keyedBundleSign attaches to image manifest d a cosign 3 signature made
// with a key (cosign sign --key): a DSSE statement about named signed by k,
// its public key as a hint.
func (tr *testReg) keyedBundleSign(k *ecdsa.PrivateKey, image string, d, named core.Digest, predicate string) {
	tr.t.Helper()
	statement, _ := json.Marshal(map[string]any{"_type": "https://in-toto.io/Statement/v1",
		"subject": []any{map[string]any{"digest": map[string]string{"sha256": named.Hex()}}}, "predicateType": predicate, "predicate": map[string]any{}})
	const payloadType = "application/vnd.in-toto+json"
	pae := fmt.Sprintf("DSSEv1 %d %s %d %s", len(payloadType), payloadType, len(statement), statement)
	sum := sha256.Sum256([]byte(pae))
	sig, err := ecdsa.SignASN1(rand.Reader, k, sum[:])
	if err != nil {
		tr.t.Fatal(err)
	}
	tr.pushBundle(image, d, &protobundle.Bundle{
		MediaType: "application/vnd.dev.sigstore.bundle.v0.3+json",
		VerificationMaterial: &protobundle.VerificationMaterial{
			Content: &protobundle.VerificationMaterial_PublicKey{PublicKey: &protocommon.PublicKeyIdentifier{Hint: "cosign.pub"}},
		},
		Content: &protobundle.Bundle_DsseEnvelope{DsseEnvelope: &protodsse.Envelope{Payload: statement, PayloadType: payloadType,
			Signatures: []*protodsse.Signature{{Sig: sig}}}},
	})
}

// pushBundle pushes bundle pb as a referrer of image manifest d.
func (tr *testReg) pushBundle(image string, d core.Digest, pb *protobundle.Bundle) {
	tr.t.Helper()
	bj, err := protojson.Marshal(pb)
	if err != nil {
		tr.t.Fatal(err)
	}
	tr.pushBlob(image, bj, alice)
	empty := []byte(`{}`)
	tr.pushBlob(image, empty, alice)
	img, _ := tr.manifestOf(image, d)
	m, _ := json.Marshal(map[string]any{
		"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json", "artifactType": "application/vnd.dev.sigstore.bundle.v0.3+json",
		"config":  map[string]any{"mediaType": "application/vnd.oci.empty.v1+json", "digest": core.SHA256Of(empty), "size": len(empty)},
		"layers":  []any{map[string]any{"mediaType": "application/vnd.dev.sigstore.bundle.v0.3+json", "digest": core.SHA256Of(bj), "size": len(bj)}},
		"subject": map[string]any{"mediaType": "application/vnd.oci.image.manifest.v1+json", "digest": string(d), "size": len(img)},
	})
	resp, body := tr.do(http.MethodPut, "/v2/"+image+"/manifests/"+string(core.SHA256Of(m)), m, alice, header("Content-Type", "application/vnd.oci.image.manifest.v1+json"))
	tr.expect(resp, body, http.StatusCreated)
}

func (tr *testReg) manifestOf(image string, d core.Digest) ([]byte, int) {
	resp, body := tr.do(http.MethodGet, "/v2/"+image+"/manifests/"+string(d), nil, alice,
		header("Accept", "application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json"))
	return body, resp.StatusCode
}

func TestKeylessSignaturePolicy(t *testing.T) {
	ca, err := sigca.NewVirtualSigstore()
	if err != nil {
		t.Fatal(err)
	}
	tr := newTestReg(t)
	tr.env.AddRepo(t, &core.Repository{Name: "docker-prod", Format: "docker", Type: core.RepoHosted,
		Config: core.RepoConfig{Format: map[string]any{"signature_policy": map[string]any{
			"enforce":      true,
			"identities":   []any{map[string]any{"issuer": ghIssuer, "subject_regexp": `^https://github\.com/acme/app/\.github/workflows/`}},
			"trusted_root": trustedRootJSON(t, ca)}}}})
	tr.env.AuthZ.Grant("bob", "repo:docker-prod:read")
	bob := basic("bob", "secret")
	get := func(ref string) int {
		resp, _ := tr.do(http.MethodGet, "/v2/docker-prod/app/manifests/"+ref, nil, bob,
			header("Accept", "application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json"))
		return resp.StatusCode
	}

	// cosign 2: the .sig tag with certificate and Rekor bundle.
	v1 := newImage("v1")
	tr.pushImage("docker-prod/app", "1.0", v1, alice)
	if code := get("1.0"); code != http.StatusForbidden {
		t.Fatalf("unsigned = %d", code)
	}
	tr.legacySign(ca, "docker-prod/app", v1.digest, ghWorkflow)
	if code := get("1.0"); code != http.StatusOK {
		t.Fatalf("cosign 2 keyless signature = %d, want 200", code)
	}

	// Another repository's workflow is not trusted.
	v2 := newImage("v2")
	tr.pushImage("docker-prod/app", "2.0", v2, alice)
	tr.legacySign(ca, "docker-prod/app", v2.digest, "https://github.com/evil/fork/.github/workflows/release.yml@refs/heads/main")
	if code := get("2.0"); code != http.StatusForbidden {
		t.Fatalf("an untrusted identity's signature = %d, want 403", code)
	}

	// cosign 3: a bundle referrer with a DSSE statement naming the digest.
	v3 := newImage("v3")
	tr.pushImage("docker-prod/app", "3.0", v3, alice)
	tr.bundleSign(ca, "docker-prod/app", v3.digest, ghWorkflow, "https://sigstore.dev/cosign/sign/v1")
	if code := get("3.0"); code != http.StatusOK {
		t.Fatalf("cosign 3 bundle = %d, want 200", code)
	}
	// An attestation of another predicate is no signature.
	v4 := newImage("v4")
	tr.pushImage("docker-prod/app", "4.0", v4, alice)
	tr.bundleSign(ca, "docker-prod/app", v4.digest, ghWorkflow, "https://slsa.dev/provenance/v1")
	if code := get("4.0"); code != http.StatusForbidden {
		t.Fatalf("a provenance attestation counted as a signature = %d", code)
	}
	// A root that is not the signer's: refused.
	other, _ := sigca.NewVirtualSigstore()
	tr.env.AddRepo(t, &core.Repository{Name: "docker-other", Format: "docker", Type: core.RepoHosted,
		Config: core.RepoConfig{Format: map[string]any{"signature_policy": map[string]any{
			"enforce": true, "identities": []any{map[string]any{"issuer": ghIssuer, "subject_regexp": ".*"}}, "trusted_root": trustedRootJSON(t, other)}}}})
	tr.env.AuthZ.Grant("bob", "repo:docker-other:read")
	v5 := newImage("v5")
	tr.pushImage("docker-other/app", "1.0", v5, alice)
	tr.legacySign(ca, "docker-other/app", v5.digest, ghWorkflow)
	if resp, _ := tr.do(http.MethodGet, "/v2/docker-other/app/manifests/1.0", nil, bob); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("signature from another Sigstore = %d, want 403", resp.StatusCode)
	}
}

// cosign 3 signs with a key into a bundle referrer too: it counts for the
// policy's keys, for cosign's signing predicate and the image's digest only.
func TestKeyedBundleSignature(t *testing.T) {
	trusted, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tr := newTestReg(t)
	tr.env.AddRepo(t, &core.Repository{Name: "docker-prod", Format: "docker", Type: core.RepoHosted,
		Config: core.RepoConfig{Format: map[string]any{"signature_policy": map[string]any{
			"enforce": true, "keys": []any{pemPublic(t, &trusted.PublicKey)}}}}})
	tr.env.AuthZ.Grant("bob", "repo:docker-prod:read")
	bob := basic("bob", "secret")
	get := func(ref string) int {
		resp, _ := tr.do(http.MethodGet, "/v2/docker-prod/app/manifests/"+ref, nil, bob)
		return resp.StatusCode
	}
	const sign = "https://sigstore.dev/cosign/sign/v1"
	for _, tc := range []struct {
		tag       string
		key       *ecdsa.PrivateKey
		predicate string
		other     bool // the statement names another image
		want      int
	}{
		{"1.0", trusted, sign, false, http.StatusOK},
		{"2.0", other, sign, false, http.StatusForbidden},
		{"3.0", trusted, "https://slsa.dev/provenance/v1", false, http.StatusForbidden},
		{"4.0", trusted, sign, true, http.StatusForbidden},
	} {
		img := newImage("keyed-" + tc.tag)
		tr.pushImage("docker-prod/app", tc.tag, img, alice)
		if code := get(tc.tag); code != http.StatusForbidden {
			t.Fatalf("%s unsigned = %d", tc.tag, code)
		}
		named := img.digest
		if tc.other {
			named = newImage("elsewhere").digest
		}
		tr.keyedBundleSign(tc.key, "docker-prod/app", img.digest, named, tc.predicate)
		if code := get(tc.tag); code != tc.want {
			t.Errorf("%s = %d, want %d", tc.tag, code, tc.want)
		}
	}
}
