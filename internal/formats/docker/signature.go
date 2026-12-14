package docker

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// Signature policy
//
// A repository whose config.format.signature_policy is enforced serves an
// image manifest only when the image carries a cosign signature that one
// of the policy's public keys verifies. Signatures are the ones cosign
// stores as the tag sha256-<digest>.sig: an image manifest with a
// simplesigning layer per signature, the signature in the layer's
// dev.cosignproject.cosign/signature annotation, and the payload naming
// the signed manifest digest. A platform manifest pulled by digest is
// covered by a signed index of the same image that lists it.
//
// Accounts that may write to the repository (publishers: cosign sign reads
// the manifest it signs, with a pull token; they hold the bytes anyway),
// HEAD requests (which reveal only the digest), the signature, attestation
// and SBOM tags, referrers (manifests with a subject) and the
// vulnerability scanner are not held to the policy. What it guarantees is
// that read-only credentials, such as those of deployments and cluster
// nodes, get signed images only.
// Blobs are not either: without a manifest a client cannot assemble an
// image from them.

const (
	mediaSimpleSigning     = "application/vnd.dev.cosign.simplesigning.v1+json"
	annotationSignature    = "dev.cosignproject.cosign/signature"
	maxSignaturePayload    = 64 << 10
	signatureVerifiedTTL   = 10 * time.Minute
	signatureUnverifiedTTL = 15 * time.Second
	maxSignatureEntries    = 20000
)

// SignaturePolicy is config.format.signature_policy of docker repositories.
type SignaturePolicy struct {
	// Enforce refuses manifests of images no key has signed.
	Enforce bool `json:"enforce"`
	// Keys are PEM-encoded public keys (cosign generate-key-pair's
	// cosign.pub): ECDSA, RSA or Ed25519.
	Keys []string `json:"keys,omitempty"`
	// Identities are keyless signers (keyless.go): images signed with a
	// Fulcio certificate of one of them, logged in Rekor, count too.
	Identities []Identity `json:"identities,omitempty"`
	// TrustedRoot is a Sigstore trusted_root.json for keyless signatures;
	// empty means the public-good Sigstore's, read through TUF.
	TrustedRoot string `json:"trusted_root,omitempty"`
}

// Config is config.format of docker repositories.
type Config struct {
	SignaturePolicy *SignaturePolicy `json:"signature_policy,omitempty"`
	// Mirrors are registries a proxy asks, in order, when its remote is
	// rate limited (429), fails or cannot be reached: mirror.gcr.io for
	// Docker Hub, another site's Hangar. They are asked anonymously.
	Mirrors []string `json:"mirrors,omitempty"`
}

// maxMirrors bounds config.format.mirrors.
const maxMirrors = 5

// validateMirrors checks config.format.mirrors.
func validateMirrors(repo *core.Repository) error {
	var cfg Config
	if err := repo.Config.DecodeFormat(&cfg); err != nil {
		return fmt.Errorf("repository %q: %w", repo.Name, err)
	}
	if len(cfg.Mirrors) == 0 {
		return nil
	}
	if repo.Type != core.RepoProxy {
		return fmt.Errorf("repository %q: mirrors apply to proxy repositories: %w", repo.Name, core.ErrInvalid)
	}
	if len(cfg.Mirrors) > maxMirrors {
		return fmt.Errorf("repository %q: at most %d mirrors: %w", repo.Name, maxMirrors, core.ErrInvalid)
	}
	for _, m := range cfg.Mirrors {
		u, err := url.Parse(m)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("repository %q: mirror %q: use an http:// or https:// registry URL without credentials: %w", repo.Name, m, core.ErrInvalid)
		}
	}
	return nil
}

// signaturePolicy returns the repository's enforced policy and its keys,
// or nil when it has none.
func signaturePolicy(repo *core.Repository) (*SignaturePolicy, []crypto.PublicKey, error) {
	var cfg Config
	if err := repo.Config.DecodeFormat(&cfg); err != nil {
		return nil, nil, err
	}
	p := cfg.SignaturePolicy
	if p == nil || !p.Enforce {
		return nil, nil, nil
	}
	keys, err := parsePublicKeys(p.Keys)
	return p, keys, err
}

// validateSignaturePolicy checks config.format.signature_policy.
func validateSignaturePolicy(repo *core.Repository) error {
	var cfg Config
	if err := repo.Config.DecodeFormat(&cfg); err != nil {
		return fmt.Errorf("repository %q: %w", repo.Name, err)
	}
	p := cfg.SignaturePolicy
	if p == nil {
		return nil
	}
	if repo.Type == core.RepoGroup {
		return fmt.Errorf("repository %q: signature_policy applies to hosted and proxy repositories (a group serves its members' content under their policies): %w", repo.Name, core.ErrInvalid)
	}
	keys, err := parsePublicKeys(p.Keys)
	if err != nil {
		return fmt.Errorf("repository %q: signature_policy: %w", repo.Name, err)
	}
	if err := validateIdentities(p); err != nil {
		return fmt.Errorf("repository %q: signature_policy: %w", repo.Name, err)
	}
	if p.Enforce && len(keys) == 0 && len(p.Identities) == 0 {
		return fmt.Errorf("repository %q: signature_policy: enforce needs at least one public key or identity: %w", repo.Name, core.ErrInvalid)
	}
	return nil
}

// parsePublicKeys reads PEM public keys; one string may hold several.
func parsePublicKeys(pems []string) ([]crypto.PublicKey, error) {
	var out []crypto.PublicKey
	for _, s := range pems {
		rest := []byte(s)
		found := false
		for {
			var b *pem.Block
			b, rest = pem.Decode(rest)
			if b == nil {
				break
			}
			found = true
			if b.Type != "PUBLIC KEY" {
				return nil, fmt.Errorf("a %s block is not a public key (paste cosign.pub): %w", b.Type, core.ErrInvalid)
			}
			k, err := x509.ParsePKIXPublicKey(b.Bytes)
			if err != nil {
				return nil, fmt.Errorf("public key: %w: %w", err, core.ErrInvalid)
			}
			switch k.(type) {
			case *ecdsa.PublicKey, *rsa.PublicKey, ed25519.PublicKey:
				out = append(out, k)
			default:
				return nil, fmt.Errorf("public key type %T is not supported (ECDSA, RSA, Ed25519): %w", k, core.ErrInvalid)
			}
		}
		if !found && strings.TrimSpace(s) != "" {
			return nil, fmt.Errorf("not a PEM public key: %w", core.ErrInvalid)
		}
	}
	return out, nil
}

// verifySignature checks sig over payload with key, as cosign signs:
// SHA-256 digests for ECDSA (ASN.1) and RSA (PKCS #1 v1.5), the payload
// itself for Ed25519.
func verifySignature(key crypto.PublicKey, payload, sig []byte) bool {
	sum := sha256.Sum256(payload)
	switch k := key.(type) {
	case *ecdsa.PublicKey:
		return ecdsa.VerifyASN1(k, sum[:], sig)
	case *rsa.PublicKey:
		return rsa.VerifyPKCS1v15(k, crypto.SHA256, sum[:], sig) == nil
	case ed25519.PublicKey:
		return ed25519.Verify(k, payload, sig)
	}
	return false
}

// policyID identifies a policy's keys, identities and root in cache keys.
func policyID(p *SignaturePolicy) string {
	h := sha256.New()
	for _, k := range p.Keys {
		h.Write([]byte(k))
		h.Write([]byte{0})
	}
	for _, id := range p.Identities {
		h.Write([]byte(id.Issuer + "\x00" + id.IssuerRegexp + "\x00" + id.Subject + "\x00" + id.SubjectRegexp + "\x01"))
	}
	h.Write([]byte(p.TrustedRoot))
	return hex.EncodeToString(h.Sum(nil)[:8])
}

type signatureCache struct {
	mu      sync.Mutex
	entries map[string]signatureEntry
}

type signatureEntry struct {
	ok      bool
	expires time.Time
}

func (c *signatureCache) get(key string, now time.Time) (bool, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, found := c.entries[key]
	if !found || now.After(e.expires) {
		return false, false
	}
	return e.ok, true
}

// forget drops the verdicts of the repository named repo; "" drops all.
func (c *signatureCache) forget(repo string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if repo == "" {
		clear(c.entries)
		return
	}
	for k := range c.entries {
		if strings.HasPrefix(k, repo+"\x00") {
			delete(c.entries, k)
		}
	}
}

func (c *signatureCache) put(key string, ok bool, now time.Time) {
	ttl := signatureUnverifiedTTL
	if ok {
		ttl = signatureVerifiedTTL
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil || len(c.entries) >= maxSignatureEntries {
		c.entries = map[string]signatureEntry{}
	}
	c.entries[key] = signatureEntry{ok: ok, expires: now.Add(ttl)}
}

// signatureExempt reports requests the policy does not apply to: other
// than GET (HEAD tells clients the digest), and the image scanner.
func signatureExempt(r *http.Request) bool {
	return r.Method != http.MethodGet || isScanner(r.Context())
}

// signatureArtifact reports a manifest the policy lets through unsigned
// because it is about an image rather than one: a cosign signature,
// attestation or SBOM (tag sha256-<hex>.sig, .att, .sbom, or a manifest
// with a subject) that carries no filesystem layer. An image tagged or
// shaped like one is still checked.
func (h *handler) signatureArtifact(ctx context.Context, repo *core.Repository, ref string, a *core.Asset) bool {
	tagged := strings.HasPrefix(ref, "sha256-") && (strings.HasSuffix(ref, ".sig") || strings.HasSuffix(ref, ".att") || strings.HasSuffix(ref, ".sbom"))
	if !tagged && attrString(a.Attributes, "subject") == "" {
		return false
	}
	return !h.runnable(ctx, repo, a)
}

// runnable reports whether a stored manifest is an image (or an index of
// images): it has a filesystem layer. Unreadable manifests count as images.
func (h *handler) runnable(ctx context.Context, repo *core.Repository, a *core.Asset) bool {
	if isIndex(a.ContentType) || isIndex(attrString(a.Attributes, "media_type")) {
		return true
	}
	bs, err := h.deps.Blobs.ForRepository(ctx, repo)
	if err != nil {
		return true
	}
	rc, err := bs.Get(ctx, a.BlobDigest)
	if err != nil {
		return true
	}
	defer func() { _ = rc.Close() }()
	var m manifest
	if json.NewDecoder(io.LimitReader(rc, maxManifestSize)).Decode(&m) != nil {
		return true
	}
	if len(m.Manifests) > 0 || isIndex(m.MediaType) {
		return true
	}
	// Only layers known to hold signatures, attestations or SBOMs make an
	// artifact; any other layer (a tar, a WASM module, a custom type) can
	// be run, so the manifest is checked.
	for _, l := range m.Layers {
		if !artifactLayers[strings.ToLower(strings.TrimSpace(l.MediaType))] {
			return true
		}
	}
	return false
}

// artifactLayers are the layer media types of signatures, attestations and
// SBOMs (cosign, notation, in-toto, SPDX, CycloneDX).
var artifactLayers = map[string]bool{
	"application/vnd.dev.cosign.simplesigning.v1+json":     true,
	"application/vnd.dsse.envelope.v1+json":                true,
	"application/vnd.in-toto+json":                         true,
	"application/vnd.dev.sigstore.bundle.v0.3+json":        true,
	"application/vnd.dev.sigstore.bundle+json;version=0.3": true,
	"application/vnd.cncf.notary.signature":                true,
	"application/spdx+json":                                true,
	"text/spdx":                                            true,
	"text/spdx+xml":                                        true,
	"application/vnd.cyclonedx+json":                       true,
	"application/vnd.cyclonedx+xml":                        true,
	"application/vnd.cyclonedx":                            true,
}

// allowSigned answers 403 DENIED (or 500) and returns false when the
// manifest hit may not be served under its repository's signature policy.
func (h *handler) allowSigned(w http.ResponseWriter, r *http.Request, rq *request, hit *manifestHit) bool {
	if signatureExempt(r) {
		return true
	}
	p, keys, err := signaturePolicy(hit.repo)
	if err != nil {
		h.internal(w, r, "signature policy", err)
		return false
	}
	if p == nil || h.signatureArtifact(r.Context(), hit.repo, rq.ref, hit.asset) {
		return true
	}
	who := rq.auth.p
	if rq.auth.claims != nil {
		who = rq.auth.claims.original() // the account, not the token's scope
	}
	if h.deps.AuthZ.Authorize(r.Context(), who, core.ActionWrite, core.RepoResource(hit.repo.Name)) == nil {
		return true // a publisher, who must read an image to sign it
	}
	ok, err := h.signed(r.Context(), hit.repo, rq.image, hit.digest, p, keys)
	if err != nil {
		h.internal(w, r, "signature check", err)
		return false
	}
	if !ok {
		writeError(w, http.StatusForbidden, codeDenied,
			fmt.Sprintf("%s:%s (%s) has no signature from a trusted key or identity: repository %s requires signed images", rq.name, rq.ref, hit.digest, hit.repo.Name))
		return false
	}
	return true
}

// signed reports whether image manifest d in repo, or an index of the
// image listing it, is signed by one of keys.
func (h *handler) signed(ctx context.Context, repo *core.Repository, image string, d core.Digest, p *SignaturePolicy, keys []crypto.PublicKey) (bool, error) {
	key := repo.Name + "\x00" + image + "\x00" + string(d) + "\x00" + policyID(p)
	if ok, found := h.signatures.get(key, h.now()); found {
		return ok, nil
	}
	var kv *keylessVerifier
	if len(p.Identities) > 0 {
		m, err := h.trust.material(p)
		if err != nil {
			// Keyless signatures cannot be checked: only keys count.
			h.log.WarnContext(ctx, "keyless signatures cannot be verified", "repository", repo.Name, "error", err)
		} else if kv, err = newKeylessVerifier(m, p); err != nil {
			return false, err
		}
	}
	ok, err := h.verifyDigest(ctx, repo, image, d, keys, kv)
	if err != nil {
		return false, err
	}
	if !ok {
		parents, err := h.parentIndexes(ctx, repo, image, d)
		if err != nil {
			return false, err
		}
		for _, p := range parents {
			if ok, err = h.verifyDigest(ctx, repo, image, p, keys, kv); err != nil || ok {
				break
			}
		}
		if err != nil {
			return false, err
		}
	}
	h.signatures.put(key, ok, h.now())
	return ok, nil
}

// parentIndexes lists the stored indexes of image that reference d.
func (h *handler) parentIndexes(ctx context.Context, repo *core.Repository, image string, d core.Digest) ([]core.Digest, error) {
	assets, err := h.listAllAssets(ctx, core.AssetQuery{RepositoryID: repo.ID, PathPrefix: manifestPrefix(image)})
	if err != nil {
		return nil, err
	}
	var out []core.Digest
	for _, a := range assets {
		img, kind, ref, ok := parseAssetPath(a.Path)
		if !ok || img != image || kind != "manifest" || !isDigest(ref) || !isIndex(a.ContentType) {
			continue
		}
		if slices.Contains(attrDigests(a.Attributes, "manifests"), d) {
			out = append(out, core.Digest(ref))
		}
	}
	return out, nil
}

// verifyDigest reads the cosign signature tag of d and checks whether one
// of its signatures verifies with one of keys, or (kv, keyless) is by one
// of the trusted identities, and names d; then the cosign 3 bundles
// attached to d as referrers.
func (h *handler) verifyDigest(ctx context.Context, repo *core.Repository, image string, d core.Digest, keys []crypto.PublicKey, kv *keylessVerifier) (bool, error) {
	ok, err := h.verifySigTag(ctx, repo, image, d, keys, kv)
	if err != nil || ok || (kv == nil && len(keys) == 0) {
		return ok, err
	}
	return h.referrerSigned(ctx, repo, image, d, keys, kv)
}

func (h *handler) verifySigTag(ctx context.Context, repo *core.Repository, image string, d core.Digest, keys []crypto.PublicKey, kv *keylessVerifier) (bool, error) {
	tag := strings.Replace(string(d), ":", "-", 1) + ".sig"
	hit, err := h.findManifest(ctx, http.Header{}, repo, image, tag)
	if errors.Is(err, core.ErrNotFound) || errors.Is(err, core.ErrUpstream) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	body, err := h.readContent(ctx, hit.repo, hit.asset.BlobDigest, hit.digest, maxManifestSize)
	if err != nil {
		return false, err
	}
	var m manifest
	if json.Unmarshal(body, &m) != nil {
		return false, nil //nolint:nilerr // an unreadable signature manifest signs nothing
	}
	for _, l := range m.Layers {
		sigB64 := l.Annotations[annotationSignature]
		if l.MediaType != mediaSimpleSigning || sigB64 == "" || l.Size > maxSignaturePayload {
			continue
		}
		sig, err := base64.StdEncoding.DecodeString(sigB64)
		if err != nil {
			continue
		}
		ld, ok := parseOCIDigest(l.Digest)
		if !ok {
			continue
		}
		payload, err := h.blobContent(ctx, hit.repo, image, ld)
		if err != nil {
			if errors.Is(err, core.ErrNotFound) || errors.Is(err, core.ErrUpstream) {
				continue
			}
			return false, err
		}
		if !payloadNames(payload, d) {
			continue
		}
		for _, k := range keys {
			if verifySignature(k, payload, sig) {
				return true, nil
			}
		}
		if kv != nil {
			if e, ok := newLegacyEntity(l.Annotations, sig, payload); ok && kv.verifyPayload(e, payload, d) {
				return true, nil
			}
		}
	}
	return false, nil
}

// payloadNames reports whether a simplesigning payload signs manifest d.
func payloadNames(payload []byte, d core.Digest) bool {
	var p struct {
		Critical struct {
			Image struct {
				Digest string `json:"docker-manifest-digest"`
			} `json:"image"`
		} `json:"critical"`
	}
	return json.Unmarshal(payload, &p) == nil && p.Critical.Image.Digest == string(d)
}

// blobContent reads a small blob of image: stored in repo, or for a proxy
// from its remote (checked against d, not cached).
func (h *handler) blobContent(ctx context.Context, repo *core.Repository, image string, d core.Digest) ([]byte, error) {
	return h.blobContentLimit(ctx, repo, image, d, maxSignaturePayload)
}

// blobContentLimit is blobContent for blobs of at most limit bytes.
func (h *handler) blobContentLimit(ctx context.Context, repo *core.Repository, image string, d core.Digest, limit int64) ([]byte, error) {
	a, err := h.localBlob(ctx, repo, image, d)
	if err == nil {
		return h.readContent(ctx, repo, a.BlobDigest, d, limit)
	}
	if !errors.Is(err, core.ErrNotFound) || repo.Type != core.RepoProxy {
		return nil, err
	}
	remoteName := upstreamName(repo, image)
	resp, err := h.fetch(ctx, repo, http.MethodGet, "v2/"+remoteName+"/blobs/"+string(d), "", remoteName)
	if err != nil {
		return nil, err
	}
	defer closeBody(resp)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("blob %s: remote answered %d: %w", d, resp.StatusCode, core.ErrNotFound)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("blob %s: %w", d, core.ErrUpstream)
	}
	if int64(len(b)) > limit || !matches(b, d) {
		return nil, fmt.Errorf("blob %s: content does not match its digest: %w", d, core.ErrNotFound)
	}
	return b, nil
}

// readContent reads at most limit bytes of a stored blob and checks them
// against d when d is a sha256 digest.
func (h *handler) readContent(ctx context.Context, repo *core.Repository, stored, d core.Digest, limit int64) ([]byte, error) {
	bs, err := h.deps.Blobs.ForRepository(ctx, repo)
	if err != nil {
		return nil, err
	}
	rc, err := bs.Get(ctx, stored)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("content %s larger than %d bytes: %w", d, limit, core.ErrInvalid)
	}
	if !matches(b, d) {
		return nil, fmt.Errorf("content %s does not match its digest: %w", d, core.ErrInvalid)
	}
	return b, nil
}

// matches checks b against d (sha256 or sha512); a digest of another
// algorithm cannot be checked and does not match.
func matches(b []byte, d core.Digest) bool {
	h := d.NewDigester()
	if h == nil {
		return false
	}
	_, _ = h.Write(b)
	return hex.EncodeToString(h.Sum(nil)) == d.Hex()
}
