/**
 * Format-specific settings (config.format and, for Helm proxies,
 * config.proxy.related_hosts), shown only for the format and type they apply to.
 */
import { Select } from '../../components/Select';
import { Combobox } from '../../components/Combobox';
import {
  APT_DEFAULT_ARCHITECTURES,
  DISTRO_RELEASES,
  formatSettingKeys,
  hasDistroSetting,
  RELATED_HOSTS_FORMATS,
  MAVEN_MAX_SNAPSHOT_BUILDS,
  RPM_MAX_REPODATA_DEPTH,
  type RepoForm,
  type RepoFormErrors,
  type RepoFormField,
  type SigningKeyChoice,
  type SumdbVia,
  type PicklePolicy,
} from '../../lib/repositories';
import { ListInput } from '../settings/controls';
import { FieldError, type Setter } from './RepoFormFields';
import { errorId, fieldId, invalidProps } from './repoFormHelpers';

const SIGNING_KEYS: { value: SigningKeyChoice; label: string; hint: string }[] = [
  { value: 'repository', label: 'Own key for this repository', hint: 'Generated on first use' },
  { value: 'shared', label: 'Shared server key', hint: 'One key for many repositories' },
];

const SUMDB_VIA: { value: SumdbVia; label: string; hint: string }[] = [
  { value: 'database', label: 'Directly to the database', hint: 'https://<name>/…' },
  { value: 'remote', label: 'Through the remote', hint: '<remote URL>/sumdb/<name>/…' },
];

const PICKLE: { value: PicklePolicy; label: string; hint: string }[] = [
  { value: 'allow', label: 'Serve them', hint: 'Like any file' },
  { value: 'scan', label: 'Scan them', hint: 'Refuse pickles that import more than tensors need' },
  { value: 'deny', label: 'Refuse them', hint: 'safetensors, GGUF and other formats without code only' },
];

/** MLflow checks files on upload: every one is scanned, and the policy decides which uploads are refused. */
const MLFLOW_PICKLE: { value: PicklePolicy; label: string; hint: string }[] = [
  { value: 'allow', label: 'Accept them', hint: 'Scanned; unsafe ones are marked on the package' },
  { value: 'scan', label: 'Refuse unsafe ones', hint: 'Refuse pickles that import more than tensors need' },
  { value: 'deny', label: 'Refuse them', hint: 'safetensors, ONNX and other formats without code only' },
];

const describedBy = (field: RepoFormField, errors: RepoFormErrors, hint: string) => (errors[field] ? errorId(field) : hint);

/** What the related hosts of a proxy are for, per format. */
const RELATED_HOSTS_COPY = {
  helm: { label: 'Chart hosts', what: 'chart archives', placeholder: 'charts.example.com or .example.com' },
  composer: { label: 'Archive hosts', what: 'package archives (dist URLs)', placeholder: 'codeload.example.com or .example.com' },
  rubygems: { label: 'Gem hosts', what: 'gem files', placeholder: 'gems.example.com or .example.com' },
} as const;

export function FormatSettings({ form, set, errors, blur }: { form: RepoForm; set: Setter; errors: RepoFormErrors; blur: (f: RepoFormField) => () => void }) {
  const keys = formatSettingKeys(form.format, form.type);
  const relatedHosts = form.type === 'proxy' && !!form.format && RELATED_HOSTS_FORMATS.includes(form.format);
  const distro = hasDistroSetting(form.format, form.type);
  if (keys.length === 0 && !relatedHosts && !distro) return null;

  return (
    <>
      {distro && (
        <div className="field">
          <label htmlFor={fieldId('distro')} className="field__label">
            Distribution release <span className="field__optional">optional</span>
          </label>
          <Combobox
            className="input input--mono"
            type="text"
            spellCheck={false}
            placeholder={form.type === 'proxy' ? 'Detect from the remote' : form.format === 'apt' ? 'Debian:12' : 'Rocky Linux:9'}
            value={form.distro}
            options={form.format ? (DISTRO_RELEASES[form.format] ?? []) : []}
            onChange={(v) => set('distro', v)}
            onBlur={blur('distro')}
            {...invalidProps('distro', errors, 'repo-distro-hint')}
          />
          {!errors.distro && (
            <span id="repo-distro-hint" className="field__hint">
              {form.type === 'proxy'
                ? 'Vulnerability advisories apply to one release. Empty: detected for Debian, Ubuntu, Rocky Linux and AlmaLinux mirrors'
                : 'Vulnerability advisories apply to one release. Empty: packages are not scanned'}
            </span>
          )}
          <FieldError field="distro" errors={errors} />
        </div>
      )}

      {keys.includes('architectures') && (
        <div className="field">
          <label htmlFor={fieldId('aptArchitectures')} className="field__label">
            Architectures <span className="field__optional">optional</span>
          </label>
          <ListInput
            id={fieldId('aptArchitectures')}
            values={form.aptArchitectures}
            onChange={(v) => {
              set('aptArchitectures', v);
              blur('aptArchitectures')();
            }}
            placeholder={APT_DEFAULT_ARCHITECTURES.join(', ')}
            itemLabel="architecture"
            invalid={!!errors.aptArchitectures}
            describedBy={describedBy('aptArchitectures', errors, 'repo-aptArchitectures-hint')}
          />
          {!errors.aptArchitectures && (
            <span id="repo-aptArchitectures-hint" className="field__hint">
              Indexed even before a package for them is uploaded. Empty: {APT_DEFAULT_ARCHITECTURES.join(' and ')}
            </span>
          )}
          <FieldError field="aptArchitectures" errors={errors} />
        </div>
      )}

      {keys.includes('version_policy') && (
        <div className="field">
          <label htmlFor={fieldId('mavenVersionPolicy')} className="field__label">
            Versions
          </label>
          <Select
            id={fieldId('mavenVersionPolicy')}
            value={form.mavenVersionPolicy}
            options={[
              { value: 'mixed', label: 'Releases and snapshots' },
              { value: 'release', label: 'Releases only' },
              { value: 'snapshot', label: 'Snapshots only' },
            ]}
            onChange={(v) => set('mavenVersionPolicy', v)}
          />
        </div>
      )}

      {keys.includes('layout_policy') && (
        <label className="checkbox field--wide">
          <input type="checkbox" checked={form.mavenLayout === 'permissive'} onChange={(e) => set('mavenLayout', e.target.checked ? 'permissive' : 'strict')} />
          <span>
            Also files outside the Maven layout{' '}
            <span className="field__hint">sbt plugins and Ivy modules (ivys/ivy.xml), archetype catalogs; off: Maven paths only</span>
          </span>
        </label>
      )}

      {keys.includes('snapshot_builds_kept') && (
        <div className="field">
          <label htmlFor={fieldId('mavenSnapshotBuilds')} className="field__label">
            Snapshot builds kept
          </label>
          <input
            className="input input--mono"
            type="number"
            inputMode="numeric"
            min={0}
            max={MAVEN_MAX_SNAPSHOT_BUILDS}
            step={1}
            value={form.mavenSnapshotBuilds}
            onChange={(e) => set('mavenSnapshotBuilds', e.target.value)}
            onBlur={blur('mavenSnapshotBuilds')}
            {...invalidProps('mavenSnapshotBuilds', errors, 'repo-mavenSnapshotBuilds-hint')}
          />
          {!errors.mavenSnapshotBuilds && (
            <span id="repo-mavenSnapshotBuilds-hint" className="field__hint">
              Newest timestamped builds kept of each <code className="inline-code">-SNAPSHOT</code> version; deploying a newer build deletes older
              ones. 0 keeps every build
            </span>
          )}
          <FieldError field="mavenSnapshotBuilds" errors={errors} />
        </div>
      )}

      {keys.includes('snapshot_max_age_days') && (
        <div className="field">
          <label htmlFor={fieldId('mavenSnapshotMaxAge')} className="field__label">
            Snapshot builds older than (days)
          </label>
          <input
            className="input input--mono"
            type="number"
            inputMode="numeric"
            min={0}
            max={36500}
            step={1}
            value={form.mavenSnapshotMaxAge}
            onChange={(e) => set('mavenSnapshotMaxAge', e.target.value)}
            onBlur={blur('mavenSnapshotMaxAge')}
            {...invalidProps('mavenSnapshotMaxAge', errors, 'repo-mavenSnapshotMaxAge-hint')}
          />
          {!errors.mavenSnapshotMaxAge && (
            <span id="repo-mavenSnapshotMaxAge-hint" className="field__hint">
              Deleted when a newer build is deployed; the newest build always stays. 0: off
            </span>
          )}
          <FieldError field="mavenSnapshotMaxAge" errors={errors} />
        </div>
      )}

      {keys.includes('snapshot_remove_on_release') && (
        <label className="checkbox field--wide">
          <input type="checkbox" checked={form.mavenSnapshotRemoveOnRelease} onChange={(e) => set('mavenSnapshotRemoveOnRelease', e.target.checked)} />
          <span>
            Remove a SNAPSHOT once its release is deployed{' '}
            <span className="field__hint">1.4.0-SNAPSHOT goes when 1.4.0 lands in any hosted Maven repository</span>
          </span>
        </label>
      )}

      {keys.includes('repodata_depth') && (
        <div className="field">
          <label htmlFor={fieldId('rpmRepodataDepth')} className="field__label">Repodata depth</label>
          <input
            className="input input--mono"
            type="number"
            inputMode="numeric"
            min={0}
            max={RPM_MAX_REPODATA_DEPTH}
            step={1}
            value={form.rpmRepodataDepth}
            onChange={(e) => set('rpmRepodataDepth', e.target.value)}
            onBlur={blur('rpmRepodataDepth')}
            {...invalidProps('rpmRepodataDepth', errors, 'repo-rpmRepodataDepth-hint')}
          />
          <span id="repo-rpmRepodataDepth-hint" className="field__hint">
            0: one yum repository. 2: each <code className="inline-code">el9/x86_64/</code> gets its own repodata
          </span>
          <FieldError field="rpmRepodataDepth" errors={errors} />
        </div>
      )}

      {keys.includes('signing_key') && (
        <div className="field">
          <label htmlFor="repo-signingKey" className="field__label">Sign with</label>
          <Select<SigningKeyChoice>
            id="repo-signingKey"
            value={form.signingKey}
            options={SIGNING_KEYS}
            onChange={(v) => set('signingKey', v)}
            aria-describedby="repo-signingKey-hint"
          />
          <span id="repo-signingKey-hint" className="field__hint">Signs the metadata clients verify. The shared key is managed by system:repos admins</span>
        </div>
      )}

      {keys.includes('sumdbs') && (
        <div className="field">
          <label htmlFor={fieldId('goSumdbs')} className="field__label">Checksum databases</label>
          <ListInput
            id={fieldId('goSumdbs')}
            values={form.goSumdbs}
            onChange={(v) => {
              set('goSumdbs', v);
              blur('goSumdbs')();
            }}
            placeholder="sum.golang.org"
            itemLabel="checksum database"
            invalid={!!errors.goSumdbs}
            describedBy={describedBy('goSumdbs', errors, 'repo-goSumdbs-hint')}
          />
          {!errors.goSumdbs && (
            <span id="repo-goSumdbs-hint" className="field__hint">
              Passed through under sumdb/. Empty turns it off. Private modules belong in GOPRIVATE, which skips the database
            </span>
          )}
          <FieldError field="goSumdbs" errors={errors} />
        </div>
      )}

      {keys.includes('pickle') && (
        <div className="field">
          <label htmlFor="repo-modelPickle" className="field__label">Pickle files</label>
          <Select<PicklePolicy>
            id="repo-modelPickle"
            value={form.modelPickle}
            options={form.format === 'mlflow' ? MLFLOW_PICKLE : PICKLE}
            onChange={(v) => set('modelPickle', v)}
            aria-describedby="repo-modelPickle-hint"
          />
          {form.format === 'mlflow' ? (
            <span id="repo-modelPickle-hint" className="field__hint">
              Pickles, joblib files, PyTorch checkpoints and Keras models with Lambda layers run code when loaded. Every upload is scanned and
              what it imports is kept on the file. Scikit-learn and other models saved as pickles import more than tensors need, so the
              stricter choices refuse them too. Both also refuse ONNX models that read files outside their folder.
            </span>
          ) : (
            <span id="repo-modelPickle-hint" className="field__hint">
              .bin, .pt, .ckpt and .pkl checkpoints, and Keras models with Lambda layers, run code when loaded.
              Scan and deny also refuse ONNX models that read files outside their folder and chat templates that
              reach Python internals.
            </span>
          )}
        </div>
      )}

      {keys.includes('remote_code') && (
        <label className="checkbox field">
          <input type="checkbox" checked={form.hfDenyRemoteCode} onChange={(e) => set('hfDenyRemoteCode', e.target.checked)} />
          <span>Refuse model code (modeling_*.py) that trust_remote_code would run</span>
        </label>
      )}

      {keys.includes('gated') && (
        <label className="checkbox field">
          <input type="checkbox" checked={form.hfDenyGated} onChange={(e) => set('hfDenyGated', e.target.checked)} />
          <span>Refuse gated models (their terms must be accepted first)</span>
        </label>
      )}

      {keys.includes('sumdb_via') && (
        <div className="field">
          <label htmlFor="repo-goSumdbVia" className="field__label">Checksum requests go</label>
          <Select<SumdbVia>
            id="repo-goSumdbVia"
            value={form.goSumdbVia}
            options={SUMDB_VIA}
            onChange={(v) => set('goSumdbVia', v)}
            aria-describedby="repo-goSumdbVia-hint"
          />
          <span id="repo-goSumdbVia-hint" className="field__hint">Through the remote only if it proxies the database (Athens, another Hangar)</span>
        </div>
      )}

      {keys.includes('download_url') && (
        <div className="field field--wide">
          <label htmlFor={fieldId('cargoDownloadUrl')} className="field__label">
            Crate download URL <span className="field__optional">optional</span>
          </label>
          <input
            className="input input--mono"
            type="text"
            autoComplete="off"
            spellCheck={false}
            placeholder="https://static.crates.io/crates/{crate}/{crate}-{version}.crate"
            value={form.cargoDownloadUrl}
            onChange={(e) => set('cargoDownloadUrl', e.target.value)}
            onBlur={blur('cargoDownloadUrl')}
            {...invalidProps('cargoDownloadUrl', errors, 'repo-cargoDownloadUrl-hint')}
          />
          <span id="repo-cargoDownloadUrl-hint" className="field__hint">
            Empty: the &quot;dl&quot; of the remote&apos;s config.json. Markers {'{crate}'}, {'{version}'}, {'{prefix}'}, {'{lowerprefix}'}, {'{sha256-checksum}'}
          </span>
          <FieldError field="cargoDownloadUrl" errors={errors} />
        </div>
      )}

      {keys.includes('remote_keys') && (
        <div className="field field--wide">
          <label htmlFor={fieldId('remoteKeys')} className="field__label">
            Remote signing keys <span className="field__optional">optional</span>
          </label>
          <textarea
            className="input input--mono textarea"
            rows={5}
            spellCheck={false}
            autoComplete="off"
            placeholder="-----BEGIN PGP PUBLIC KEY BLOCK-----"
            value={form.remoteKeys}
            onChange={(e) => set('remoteKeys', e.target.value)}
            onBlur={blur('remoteKeys')}
            {...invalidProps('remoteKeys', errors, 'repo-remoteKeys-hint')}
          />
          {form.format === 'maven' ? (
            <span id="repo-remoteKeys-hint" className="field__hint">
              The release managers&apos; ASCII-armored OpenPGP public keys (the project&apos;s KEYS file). With keys set, an artifact is cached only when its{' '}
              <code className="inline-code">.asc</code> signature on the remote verifies with one of them; unsigned artifacts are refused
            </span>
          ) : (
            <span id="repo-remoteKeys-hint" className="field__hint">
              The remote&apos;s ASCII-armored OpenPGP public keys (<code className="inline-code">gpg --export --armor</code>). Needed to use this proxy in a group: the
              group merges the remote&apos;s metadata only after its {form.format === 'rpm' ? <code className="inline-code">repomd.xml.asc</code> : <code className="inline-code">Release</code>}{' '}
              signature verifies with one of them
            </span>
          )}
          <FieldError field="remoteKeys" errors={errors} />
        </div>
      )}

      {keys.includes('mirrors') && (
        <div className="field field--wide">
          <label htmlFor={fieldId('dockerMirrors')} className="field__label">
            Mirrors <span className="field__optional">optional</span>
          </label>
          <ListInput
            id={fieldId('dockerMirrors')}
            values={form.dockerMirrors}
            onChange={(v) => {
              set('dockerMirrors', v);
              blur('dockerMirrors')();
            }}
            placeholder="https://mirror.gcr.io"
            itemLabel="mirror"
            invalid={!!errors.dockerMirrors}
            describedBy={describedBy('dockerMirrors', errors, 'repo-dockerMirrors-hint')}
          />
          {!errors.dockerMirrors && (
            <span id="repo-dockerMirrors-hint" className="field__hint">
              Asked in order, without credentials, when the remote is rate limited (429), fails or cannot be reached
            </span>
          )}
          <FieldError field="dockerMirrors" errors={errors} />
        </div>
      )}

      {keys.includes('signature_policy') && (
        <div className="field field--wide">
          <label className="checkbox">
            <input type="checkbox" checked={form.dockerEnforceSignatures} onChange={(e) => set('dockerEnforceSignatures', e.target.checked)} />
            Serve only images signed by these keys or signers
          </label>
          <label htmlFor={fieldId('dockerSignatureKeys')} className="field__label">
            Cosign public keys {!form.dockerEnforceSignatures && <span className="field__optional">optional</span>}
          </label>
          <textarea
            className="input input--mono textarea"
            rows={5}
            spellCheck={false}
            autoComplete="off"
            placeholder="-----BEGIN PUBLIC KEY-----"
            value={form.dockerSignatureKeys}
            onChange={(e) => set('dockerSignatureKeys', e.target.value)}
            onBlur={blur('dockerSignatureKeys')}
            {...invalidProps('dockerSignatureKeys', errors, 'repo-dockerSignatureKeys-hint')}
          />
          <span id="repo-dockerSignatureKeys-hint" className="field__hint">
            <code className="inline-code">cosign.pub</code> of the keys your pipeline signs with (<code className="inline-code">cosign sign --key</code>). Pulls with
            read-only credentials get an image only when one of them verifies its signature; accounts that can push here are not held to it
          </span>
          <FieldError field="dockerSignatureKeys" errors={errors} />
          <label htmlFor={fieldId('dockerSignatureIdentities')} className="field__label">
            Keyless signers <span className="field__optional">optional</span>
          </label>
          <textarea
            className="input input--mono textarea"
            rows={3}
            spellCheck={false}
            autoComplete="off"
            placeholder="https://token.actions.githubusercontent.com ~^https://github.com/acme/.+@refs/heads/main$"
            value={form.dockerSignatureIdentities}
            onChange={(e) => set('dockerSignatureIdentities', e.target.value)}
            onBlur={blur('dockerSignatureIdentities')}
            {...invalidProps('dockerSignatureIdentities', errors, 'repo-dockerSignatureIdentities-hint')}
          />
          <span id="repo-dockerSignatureIdentities-hint" className="field__hint">
            For <code className="inline-code">cosign sign</code> without a key: one signer per line, the OIDC issuer, a space, then the certificate identity (a
            workflow URL or an email). Start either with <code className="inline-code">~</code> for a regular expression. Signatures must be logged in Rekor
          </span>
          <FieldError field="dockerSignatureIdentities" errors={errors} />
          <label htmlFor={fieldId('dockerTrustedRoot')} className="field__label">
            Sigstore trusted root <span className="field__optional">optional</span>
          </label>
          <textarea
            className="input input--mono textarea"
            rows={4}
            spellCheck={false}
            autoComplete="off"
            placeholder='{"mediaType": "application/vnd.dev.sigstore.trustedroot+json;version=0.1", …}'
            value={form.dockerTrustedRoot}
            onChange={(e) => set('dockerTrustedRoot', e.target.value)}
            onBlur={blur('dockerTrustedRoot')}
            {...invalidProps('dockerTrustedRoot', errors, 'repo-dockerTrustedRoot-hint')}
          />
          <span id="repo-dockerTrustedRoot-hint" className="field__hint">
            For keyless signers of a private Sigstore: paste its <code className="inline-code">trusted_root.json</code> (Fulcio, Rekor and CT log keys). Empty uses
            the public Sigstore, read through TUF
          </span>
          <FieldError field="dockerTrustedRoot" errors={errors} />
        </div>
      )}

      {relatedHosts && (
        <div className="field field--wide">
          <label htmlFor={fieldId('relatedHosts')} className="field__label">
            {RELATED_HOSTS_COPY[form.format as keyof typeof RELATED_HOSTS_COPY]?.label ?? 'Related hosts'} <span className="field__optional">optional</span>
          </label>
          <ListInput
            id={fieldId('relatedHosts')}
            values={form.relatedHosts}
            onChange={(v) => {
              set('relatedHosts', v);
              blur('relatedHosts')();
            }}
            placeholder={RELATED_HOSTS_COPY[form.format as keyof typeof RELATED_HOSTS_COPY]?.placeholder ?? 'files.example.com or .example.com'}
            itemLabel="host"
            invalid={!!errors.relatedHosts}
            describedBy={describedBy('relatedHosts', errors, 'repo-relatedHosts-hint')}
          />
          {!errors.relatedHosts && (
            <span id="repo-relatedHosts-hint" className="field__hint">
              Other hosts the index links {RELATED_HOSTS_COPY[form.format as keyof typeof RELATED_HOSTS_COPY]?.what ?? 'files'} to. The remote&apos;s own host
              and github.com are always allowed; credentials are never sent here
            </span>
          )}
          <FieldError field="relatedHosts" errors={errors} />
        </div>
      )}
    </>
  );
}
