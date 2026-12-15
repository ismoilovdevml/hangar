package docker

import (
	"bytes"
	"context"
	"crypto"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	protocommon "github.com/sigstore/protobuf-specs/gen/pb-go/common/v1"
	protorekor "github.com/sigstore/protobuf-specs/gen/pb-go/rekor/v1"
	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/tlog"
	"github.com/sigstore/sigstore-go/pkg/tuf"
	"github.com/sigstore/sigstore-go/pkg/verify"
	sigsig "github.com/sigstore/sigstore/pkg/signature"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// Keyless signatures
//
// A signature policy may trust identities instead of (or besides) keys:
// images signed by cosign with a short-lived Fulcio certificate for a CI
// identity (GitHub Actions, GitLab CI, a person's OIDC account), logged in
// Rekor. A signature counts when its certificate chains to the trusted
// root's Fulcio CA, was valid when Rekor (or a timestamp authority)
// recorded it, names an issuer and subject the policy lists, and signs the
// image's digest. Both forms cosign writes are read:
//
//   - cosign 3 (the bundle format): a Sigstore bundle attached as a referrer
//     (artifactType application/vnd.dev.sigstore.bundle.v0.3+json), a DSSE
//     in-toto statement of predicate https://sigstore.dev/cosign/sign/v1
//     whose subject is the image digest;
//   - cosign 2: the sha256-<digest>.sig tag, the certificate, chain and
//     Rekor bundle in the layer annotations next to the signature.
//
// The trusted root is the public-good Sigstore's, read through TUF and
// refreshed daily, or the policy's own trusted_root (a private Sigstore, or
// an air-gapped server that cannot reach tuf-repo-cdn.sigstore.dev).

const (
	annotationCertificate = "dev.sigstore.cosign/certificate"
	annotationChain       = "dev.sigstore.cosign/chain"
	annotationRekorBundle = "dev.sigstore.cosign/bundle"
	mediaSigstoreBundle   = "application/vnd.dev.sigstore.bundle.v0.3+json"
	cosignSignPredicate   = "https://sigstore.dev/cosign/sign/v1"
	maxBundleSize         = 256 << 10
	maxIdentities         = 50
	// maxBundleReferrers and maxBundleLayers bound the signatures read for
	// one image: anyone who may push referrers could otherwise make every
	// pull check thousands of them.
	maxBundleReferrers = 32
	maxBundleLayers    = 4
)

// Identity is a signer a policy trusts: the certificate's OIDC issuer and
// subject (SAN: a workflow URI, an email), each exact or a regular
// expression.
type Identity struct {
	Issuer        string `json:"issuer,omitempty"`
	IssuerRegexp  string `json:"issuer_regexp,omitempty"`
	Subject       string `json:"subject,omitempty"`
	SubjectRegexp string `json:"subject_regexp,omitempty"`
}

func (id Identity) certificateIdentity() (verify.CertificateIdentity, error) {
	if id.Issuer == "" && id.IssuerRegexp == "" {
		return verify.CertificateIdentity{}, errors.New("issuer or issuer_regexp is required")
	}
	if id.Subject == "" && id.SubjectRegexp == "" {
		return verify.CertificateIdentity{}, errors.New("subject or subject_regexp is required")
	}
	for _, re := range []string{id.IssuerRegexp, id.SubjectRegexp} {
		if re != "" {
			if _, err := regexp.Compile(re); err != nil {
				return verify.CertificateIdentity{}, fmt.Errorf("regular expression %q: %w", re, err)
			}
		}
	}
	// Like cosign's --certificate-identity-regexp, a pattern matches anywhere
	// in the value unless it is anchored (^...$); the guide says so.
	return verify.NewShortCertificateIdentity(id.Issuer, id.IssuerRegexp, id.Subject, id.SubjectRegexp)
}

// validateIdentities checks the identities and trusted root of a policy.
func validateIdentities(p *SignaturePolicy) error {
	if len(p.Identities) > maxIdentities {
		return fmt.Errorf("at most %d identities: %w", maxIdentities, core.ErrInvalid)
	}
	for i, id := range p.Identities {
		if _, err := id.certificateIdentity(); err != nil {
			return fmt.Errorf("identities[%d]: %w: %w", i, err, core.ErrInvalid)
		}
	}
	if p.TrustedRoot != "" {
		if _, err := root.NewTrustedRootFromJSON([]byte(p.TrustedRoot)); err != nil {
			return fmt.Errorf("trusted_root: not a Sigstore trusted root (trusted_root.json): %w: %w", err, core.ErrInvalid)
		}
	}
	return nil
}

// trustRoots hands out the trusted material of keyless policies: the
// public-good root through TUF (one per process, refreshed daily), and
// parsed custom roots by content.
type trustRoots struct {
	mu      sync.Mutex
	public  root.TrustedMaterial
	lastTry time.Time
	lastErr error
	custom  map[string]root.TrustedMaterial
	// fetchPublic builds the public-good root (tests replace it).
	fetchPublic func() (root.TrustedMaterial, error)
}

func (t *trustRoots) material(p *SignaturePolicy) (root.TrustedMaterial, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if p.TrustedRoot != "" {
		sum := sha256.Sum256([]byte(p.TrustedRoot))
		k := hex.EncodeToString(sum[:])
		if m, ok := t.custom[k]; ok {
			return m, nil
		}
		m, err := root.NewTrustedRootFromJSON([]byte(p.TrustedRoot))
		if err != nil {
			return nil, err
		}
		if t.custom == nil || len(t.custom) > 100 {
			t.custom = map[string]root.TrustedMaterial{}
		}
		t.custom[k] = m
		return m, nil
	}
	if t.public != nil {
		return t.public, nil
	}
	if t.lastErr != nil && time.Since(t.lastTry) < time.Minute {
		return nil, t.lastErr
	}
	t.lastTry = time.Now()
	fetch := t.fetchPublic
	if fetch == nil {
		fetch = publicGoodRoot
	}
	m, err := fetch()
	if err != nil {
		t.lastErr = fmt.Errorf("the public Sigstore trusted root (TUF): %w", err)
		return nil, t.lastErr
	}
	t.public, t.lastErr = m, nil
	return m, nil
}

// publicGoodRoot is the public-good Sigstore trusted root through TUF,
// refreshed every 24 hours, cached under the temporary directory.
func publicGoodRoot() (root.TrustedMaterial, error) {
	opts := tuf.DefaultOptions()
	opts.CachePath = tufCacheDir()
	return root.NewLiveTrustedRoot(opts)
}

// tufCacheDir is the TUF cache: under the user's cache directory, or a
// directory of this process's own under the temporary one (0700, made
// here), never a fixed shared path another local user could prepare.
func tufCacheDir() string {
	if d, err := os.UserCacheDir(); err == nil {
		dir := filepath.Join(d, "hangar", "sigstore-tuf")
		if os.MkdirAll(dir, 0o700) == nil {
			return dir
		}
	}
	if dir, err := os.MkdirTemp("", "hangar-sigstore-tuf-*"); err == nil {
		return dir
	}
	return filepath.Join(os.TempDir(), "hangar-sigstore-tuf")
}

// keylessVerifier checks signed entities against a policy's identities.
type keylessVerifier struct {
	v   *verify.Verifier
	ids []verify.CertificateIdentity
}

func newKeylessVerifier(m root.TrustedMaterial, p *SignaturePolicy) (*keylessVerifier, error) {
	// The certificate must have been valid when the signature was logged
	// (Rekor's integrated time) or timestamped (a TSA).
	opts := []verify.VerifierOption{verify.WithTransparencyLog(1), verify.WithObserverTimestamps(1)}
	// A certificate of the public-good Fulcio carries the certificate
	// transparency log's promise (SCT) that it is logged, as cosign
	// requires. A private Sigstore given as trusted_root may run without
	// CT; its certificates are taken without one.
	if strings.TrimSpace(p.TrustedRoot) == "" && len(m.CTLogs()) > 0 {
		opts = append(opts, verify.WithSignedCertificateTimestamps(1))
	}
	v, err := verify.NewVerifier(m, opts...)
	if err != nil {
		return nil, err
	}
	kv := &keylessVerifier{v: v}
	for _, id := range p.Identities {
		ci, err := id.certificateIdentity()
		if err != nil {
			return nil, err
		}
		kv.ids = append(kv.ids, ci)
	}
	return kv, nil
}

// verifyStatement reports whether e is a cosign 3 signature of image
// manifest d by one of the identities.
func (kv *keylessVerifier) verifyStatement(e verify.SignedEntity, d core.Digest) bool {
	sum, err := hex.DecodeString(d.Hex())
	if err != nil || d.Algorithm() != "sha256" {
		return false
	}
	for _, id := range kv.ids {
		res, err := kv.v.Verify(e, verify.NewPolicy(verify.WithArtifactDigest("sha256", sum), verify.WithCertificateIdentity(id)))
		if err == nil && res.Statement != nil && res.Statement.GetPredicateType() == cosignSignPredicate {
			return true
		}
	}
	return false
}

// keyedStatement reports whether bundle b, signed with a key (cosign 3
// sign --key), is cosign's signature of image manifest d by one of keys.
// Rekor entries in it are not required: keyed .sig signatures are not
// checked against Rekor either.
func keyedStatement(b *bundle.Bundle, d core.Digest, keys []crypto.PublicKey) bool {
	if len(keys) == 0 || b.GetVerificationMaterial().GetPublicKey() == nil {
		return false
	}
	sum, err := hex.DecodeString(d.Hex())
	if err != nil || d.Algorithm() != "sha256" {
		return false
	}
	for _, k := range keys {
		sv, err := sigsig.LoadDefaultVerifier(k)
		if err != nil {
			continue
		}
		key := root.NewExpiringKey(sv, time.Time{}, time.Time{})
		m := root.NewTrustedPublicKeyMaterial(func(string) (root.TimeConstrainedVerifier, error) { return key, nil })
		v, err := verify.NewVerifier(m, verify.WithNoObserverTimestamps())
		if err != nil {
			continue
		}
		res, err := v.Verify(b, verify.NewPolicy(verify.WithArtifactDigest("sha256", sum), verify.WithKey()))
		if err == nil && res.Statement != nil && res.Statement.GetPredicateType() == cosignSignPredicate {
			return true
		}
	}
	return false
}

// verifyPayload reports whether e signs payload (a simplesigning payload
// naming d) by one of the identities.
func (kv *keylessVerifier) verifyPayload(e verify.SignedEntity, payload []byte, d core.Digest) bool {
	if !payloadNames(payload, d) {
		return false
	}
	for _, id := range kv.ids {
		if _, err := kv.v.Verify(e, verify.NewPolicy(verify.WithArtifact(bytes.NewReader(payload)), verify.WithCertificateIdentity(id))); err == nil {
			return true
		}
	}
	return false
}

// legacyEntity is a cosign 2 keyless signature read from the annotations
// of a .sig layer: the Fulcio certificate (and chain), the signature over
// the layer's payload, and the Rekor bundle (an inclusion promise).
type legacyEntity struct {
	cert    *x509.Certificate
	sig     []byte
	payload []byte
	entry   *tlog.Entry
}

var _ verify.SignedEntity = (*legacyEntity)(nil)

// rekorBundle is the dev.sigstore.cosign/bundle annotation.
type rekorBundle struct {
	SignedEntryTimestamp string `json:"SignedEntryTimestamp"`
	Payload              struct {
		Body           string `json:"body"`
		IntegratedTime int64  `json:"integratedTime"`
		LogIndex       int64  `json:"logIndex"`
		LogID          string `json:"logID"`
	} `json:"Payload"`
}

// newLegacyEntity reads the keyless signature of a layer; ok is false for
// a layer without a certificate (a key signature) or a malformed one.
func newLegacyEntity(annotations map[string]string, sig, payload []byte) (*legacyEntity, bool) {
	certPEM := annotations[annotationCertificate]
	rb := annotations[annotationRekorBundle]
	if certPEM == "" || rb == "" {
		return nil, false
	}
	block, _ := pem.Decode([]byte(certPEM))
	if block == nil {
		return nil, false
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, false
	}
	var b rekorBundle
	if json.Unmarshal([]byte(rb), &b) != nil {
		return nil, false
	}
	body, err := base64.StdEncoding.DecodeString(b.Payload.Body)
	if err != nil {
		return nil, false
	}
	set, err := base64.StdEncoding.DecodeString(b.SignedEntryTimestamp)
	if err != nil {
		return nil, false
	}
	// The entry's kind and version are in its body (hashedrekord 0.0.1 for cosign).
	var kv struct {
		Kind       string `json:"kind"`
		APIVersion string `json:"apiVersion"`
	}
	if json.Unmarshal(body, &kv) != nil || kv.Kind == "" {
		return nil, false
	}
	entry, err := tlog.NewTlogEntry(&protorekor.TransparencyLogEntry{
		LogIndex: b.Payload.LogIndex, LogId: &protocommon.LogId{KeyId: mustHex(b.Payload.LogID)},
		KindVersion:    &protorekor.KindVersion{Kind: kv.Kind, Version: kv.APIVersion},
		IntegratedTime: b.Payload.IntegratedTime, InclusionPromise: &protorekor.InclusionPromise{SignedEntryTimestamp: set},
		CanonicalizedBody: body,
	})
	if err != nil {
		return nil, false
	}
	return &legacyEntity{cert: cert, sig: sig, payload: payload, entry: entry}, true
}

func mustHex(s string) []byte {
	b, _ := hex.DecodeString(s)
	return b
}

func (e *legacyEntity) VerificationContent() (verify.VerificationContent, error) {
	return bundle.NewCertificate(e.cert), nil
}

func (e *legacyEntity) SignatureContent() (verify.SignatureContent, error) {
	sum := sha256.Sum256(e.payload)
	return bundle.NewMessageSignature(sum[:], "SHA2_256", e.sig), nil
}

func (e *legacyEntity) HasInclusionPromise() bool           { return true }
func (e *legacyEntity) HasInclusionProof() bool             { return false }
func (e *legacyEntity) Timestamps() ([][]byte, error)       { return nil, nil }
func (e *legacyEntity) TlogEntries() ([]*tlog.Entry, error) { return []*tlog.Entry{e.entry}, nil }
func (e *legacyEntity) Version() (string, error)            { return "v0.1", nil }

// parseBundle reads a Sigstore bundle (JSON).
func parseBundle(b []byte) (*bundle.Bundle, error) {
	var out bundle.Bundle
	if err := out.UnmarshalJSON(b); err != nil {
		return nil, err
	}
	return &out, nil
}

// keylessSigned reports whether image manifest d of repo has a keyless
// signature (cosign 3 referrer bundle) by one of the policy's identities.
// The cosign 2 form is checked with the key signatures (verifyDigest).
// referrerSigned reports whether a Sigstore bundle referrer of image
// manifest d (cosign 3) signs it, keyless by an identity of kv or with one
// of keys.
func (h *handler) referrerSigned(ctx context.Context, repo *core.Repository, image string, d core.Digest, keys []crypto.PublicKey, kv *keylessVerifier) (bool, error) {
	refs, err := h.localReferrers(ctx, repo, image, d)
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		return false, err
	}
	if repo.Type == core.RepoProxy {
		refs = append(refs, h.proxyReferrers(ctx, repo, image, d)...)
	}
	seen := 0
	for _, ref := range refs {
		if ref.ArtifactType != mediaSigstoreBundle {
			continue
		}
		if seen++; seen > maxBundleReferrers {
			break
		}
		md, ok := parseOCIDigest(ref.Digest)
		if !ok {
			continue
		}
		hit, err := h.findManifest(ctx, http.Header{}, repo, image, string(md))
		if err != nil {
			continue
		}
		body, err := h.readContent(ctx, hit.repo, hit.asset.BlobDigest, hit.digest, maxManifestSize)
		if err != nil {
			continue
		}
		var m manifest
		if json.Unmarshal(body, &m) != nil {
			continue
		}
		for i, l := range m.Layers {
			if i == maxBundleLayers {
				break
			}
			if !strings.HasPrefix(l.MediaType, "application/vnd.dev.sigstore.bundle") || l.Size > maxBundleSize {
				continue
			}
			ld, ok := parseOCIDigest(l.Digest)
			if !ok {
				continue
			}
			raw, err := h.blobContentLimit(ctx, hit.repo, image, ld, maxBundleSize)
			if err != nil {
				continue
			}
			b, err := parseBundle(raw)
			if err != nil {
				continue
			}
			if kv != nil && kv.verifyStatement(b, d) {
				return true, nil
			}
			if keyedStatement(b, d, keys) {
				return true, nil
			}
		}
	}
	return false, nil
}
