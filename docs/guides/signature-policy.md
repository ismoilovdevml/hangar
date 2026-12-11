# Signature policies: signed images only

A Docker repository can refuse to serve images that your pipeline has not
signed. With a signature policy enforced, an image manifest is served only
when the image carries a [cosign](https://github.com/sigstore/cosign)
signature that one of the repository's public keys verifies. Deployments and
cluster nodes pulling with read-only credentials then get signed images only.

## Set it up

1. Create a key pair for your pipeline and keep `cosign.key` in its secret
   store:

   ```sh
   cosign generate-key-pair
   ```

2. Give the repository the public key, in the web UI (repository
   **Settings → Serve only images signed with these keys**) or as code:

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

## What is checked

- The signature is the one cosign stores next to the image as the tag
  `sha256-<digest>.sig`: one layer per signature, whose payload must name the
  image's manifest digest and whose signature must verify with a listed key.
  A signature copied from another image does not count.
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

- Keyed signatures only: keyless (Fulcio certificate and Rekor) verification
  is not done, and transparency log inclusion is not checked.
- Signatures stored with the referrers API (cosign's new bundle format) are
  not read; sign with the tag-based format (cosign 2's default).
- Verdicts are cached for ten minutes (unsigned: fifteen seconds) and dropped
  when a tag of the repository changes, on every node.
