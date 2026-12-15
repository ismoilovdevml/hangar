# Signature policies: signed images only

A Docker repository can refuse to serve images that your pipeline has not
signed. With a signature policy enforced, an image manifest is served only
when the image carries a [cosign](https://github.com/sigstore/cosign)
signature that one of the repository's public keys verifies, or a keyless
signature from one of its trusted signers. Deployments and
cluster nodes pulling with read-only credentials then get signed images only.

## Set it up

1. Create a key pair for your pipeline and keep `cosign.key` in its secret
   store:

   ```sh
   cosign generate-key-pair
   ```

2. Give the repository the public key, in the web UI (repository
   **Settings → Serve only images signed by these keys or signers**) or as code:

   ```yaml
   name: docker-prod
   format: docker
   type: hosted
   config:
     format:
       signature_policy:
         enforce: true
         keys:
           - |
             -----BEGIN PUBLIC KEY-----
             MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAE...
             -----END PUBLIC KEY-----
   ```

   ECDSA (cosign's default), RSA and Ed25519 keys are accepted; list several
   keys to rotate.

3. Sign each image after pushing it, by digest:

   ```sh
   docker push registry.example.com/docker-prod/team/app:1.4.0
   cosign sign --key cosign.key registry.example.com/docker-prod/team/app@sha256:...
   ```

   With [promotion](promotion.md), sign in the dev or staging repository and
   promote: the signature travels with the image.

## Keyless signatures

A pipeline can sign without a key: `cosign sign` gets a short-lived Fulcio
certificate for its OIDC identity (a GitHub Actions workflow, a GitLab CI
job, a person's email) and logs the signature in Rekor. List the identities
you trust instead of keys:

```yaml
config:
  format:
    signature_policy:
      enforce: true
      identities:
        - issuer: https://token.actions.githubusercontent.com
          subject_regexp: ^https://github\.com/acme/[^/]+/\.github/workflows/release\.yml@refs/heads/main$
        - issuer: https://gitlab.example.com
          subject: https://gitlab.example.com/platform/app//.gitlab-ci.yml@refs/heads/main
```

In the web UI, write one signer per line in **Keyless signers**: the issuer,
a space, then the identity; start either with `~` for a regular expression.

A regular expression matches anywhere in the value, as cosign's
`--certificate-identity-regexp` does, unless it is anchored: without `^`
and `$`, `https://github\.com/acme/` also matches
`https://github.com/evil/fork-of-https://github.com/acme/...`. Anchor both
ends, as above.

Hangar reads at most 32 signature referrers of an image, and 4 bundles in
each. A certificate of the public-good Sigstore must carry a signed certificate
timestamp (SCT), as cosign requires; with your own `trusted_root` (a
private Sigstore that may run without certificate transparency) none is
required.

```sh
cosign sign registry.example.com/docker-prod/team/app@sha256:...
```

- The certificate must chain to Fulcio, name a listed issuer and identity,
  and the signature must be in Rekor (its signed entry timestamp proves the
  certificate was valid when it signed).
- By default the public-good Sigstore (fulcio.sigstore.dev, rekor.sigstore.dev)
  is trusted; its trusted root is fetched through TUF from
  tuf-repo-cdn.sigstore.dev and cached. For a private Sigstore, or a server
  without that access, set `trusted_root` to the contents of a
  `trusted_root.json` (`cosign trusted-root create`).
- Keys and identities can be combined: a signature from either counts.

## What is checked

- cosign 2 stores the signature next to the image as the tag
  `sha256-<digest>.sig`: one layer per signature, whose payload must name the
  image's manifest digest and whose signature must verify with a listed key
  (or, keyless, with its certificate and Rekor entry). A signature copied from
  another image does not count.
- cosign 3 stores a Sigstore bundle as a referrer of the image, with a key
  or keyless: its DSSE
  statement must be cosign's signing predicate
  (`https://sigstore.dev/cosign/sign/v1`) for the image's digest. Other
  attestations (SLSA provenance, SBOMs) do not count as signatures.
- A multi-platform image is signed once, on its index: platform manifests
  pulled by digest are served when an index of the same image that lists
  them is signed.
- For a proxy repository, the signature is looked up on the remote as for
  any tag, so a proxy of a registry that publishes signatures enforces them.

Refused pulls get `403 DENIED` naming the policy:

```
DENIED: team/app:1.4.0 (sha256:...) has no signature from a trusted key: repository docker-prod requires signed images
```

## Who is not held to it

- **Accounts that may push to the repository.** `cosign sign` reads the
  image it signs, and a publisher has the bytes anyway. Give deployments
  read-only credentials (a token scoped to `repo:<name>:read`).
- HEAD requests, which reveal a digest but no content.
- The signature, attestation and SBOM tags (`sha256-<digest>.sig`, `.att`,
  `.sbom`) and referrers, so `cosign verify` keeps working.
- The vulnerability scanner.

Layers and configs (blobs) are not gated: a client cannot assemble an image
without its manifest. Clients that already hold an image's content may
resolve its tag with a HEAD request and use their local copy.

## Limits

- Keyed signatures are not looked up in Rekor: a key's signature counts
  whether or not it was logged.
- Keyless signatures need the public-good TUF repository to be reachable the
  first time, unless `trusted_root` is set.
- Verdicts are cached for ten minutes (unsigned: fifteen seconds) and dropped
  when a tag of the repository changes, on every node.
