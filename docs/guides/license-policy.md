# License policies

A repository's license policy decides which licenses it accepts. A version
whose declared licenses the policy does not accept is quarantined: clients get
`403` for its files, and the web UI shows why. When the policy changes to
accept it, the version is released again.

The policy applies to hosted repositories (uploads) and to proxy repositories
(versions cached from the remote), so a proxy of registry.npmjs.org or pypi.org
can keep copyleft or unlicensed packages out of your builds.

## Settings

```yaml
config:
  license_policy:
    deny: [AGPL-*, SSPL-1.0, GPL-3.0*]   # never accepted
    allow: [MIT, Apache-2.0, BSD-*, ISC] # when set, the only licenses accepted
    unknown: quarantine                  # versions declaring no license (default: allow)
    commercial_only: true                # licenses that forbid commercial use
```

In the web UI: repository **Settings → License policy**. Groups have no policy
of their own; the policies of their members apply.

- Patterns are SPDX identifiers, case-insensitive, with `*` for any run of
  characters. `deny` wins over `allow`.
- `commercial_only` refuses licenses that forbid commercial use: the
  Creative Commons NonCommercial family (`CC-BY-NC-4.0`, `CC-BY-NC-SA-4.0`,
  ...), which many AI models and datasets on the Hugging Face Hub use, and
  research licenses of models (`*-research`, `qwen-research`, the Mistral
  research and non-production licenses); `_` and spaces count as `-`.
  Licenses that allow commercial use with
  conditions (Llama, Gemma, OpenRAIL) are not refused by it; deny them by
  name if your legal team asks.
- Licenses are read as packages declare them: SPDX expressions are evaluated.
  `MIT OR AGPL-3.0` is accepted when one alternative is (you may choose MIT),
  `MIT AND AGPL-3.0` only when every part is, and in
  `GPL-2.0-only WITH Classpath-exception-2.0` the license before `WITH`
  decides. Several license entries (Maven `<licenses>`, PyPI classifiers,
  npm's legacy `licenses`) are alternatives of a dual license: the version is
  accepted when one of them is.
- Common license names that are not SPDX identifiers, such as the PyPI
  classifier `GNU Affero General Public License v3` or the Maven name
  `The Apache License, Version 2.0`, are mapped to their identifier. Other
  values (a URL, `License file: LICENSE.txt`) match no pattern: an allow list
  refuses them, a deny list lets them through.

## Where licenses come from

| Format | Read from |
|---|---|
| npm | `license` of `package.json` |
| PyPI | `License-Expression`, `License` and `License ::` classifiers of the metadata |
| Maven | `<licenses>` of the POM |
| NuGet | `<license>` or `<licenseUrl>` of the `.nuspec` |
| Cargo | `license` of the published manifest |
| Helm | the chart's `license` annotation |
| Ansible | `license` of the collection's `MANIFEST.json` |
| RPM | the package header (`License`) |
| Go | the module's `LICENSE` file, when its text is recognised |

Docker images, Terraform providers, Debian packages and raw files declare no
license: with
`unknown: quarantine` every version of such a repository is quarantined.

## When the check runs

The check runs as a background job a moment after a version is published or
cached, so the very first download of a proxied version can complete before
the quarantine applies; every later download is refused. Two paths do not
wait for it: a Hugging Face proxy checks a model's license (its card's,
else its `license:` tags; `other` counts as unknown) before it downloads a
file, and an offline bundle's import checks each version before it answers
(`quarantined` in its result counts the refused ones). Promotion checks the
target's policy before copying. It runs again for
the whole repository when its settings change (a burst of edits is checked
once), and for a version whose quarantine for another reason (vulnerability,
by hand) is lifted.

Only quarantines the license policy placed are lifted by it
(`quarantine_source: license`); quarantines from the vulnerability scanner or
set by hand stay. Every change is audited (`component.quarantine`,
`component.release` with `source: license`) and raises the
`component.quarantined` and `component.released` webhook events.

## Checking it

```sh
# What the version declares and why it is quarantined
curl -s -H "Authorization: Bearer $TOKEN" "$HANGAR/api/v1/components/$ID" | jq '{quarantined, quarantine_reason}'
```

The reason names the refused license: `License not accepted: AGPL-3.0-only`,
or `No license declared`.
