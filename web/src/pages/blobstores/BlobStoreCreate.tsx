import { useState, type FormEvent, type JSX } from 'react';
import { useNavigate } from '@tanstack/react-router';
import { errorText } from '../../lib/apiError';
import { useCreateBlobStore } from '../../api/catalog';
import { Panel } from '../../components/Panel';
import { Segmented } from '../../components/Segmented';
import { Select } from '../../components/Select';
import {
  initialBlobStoreForm,
  QUOTA_UNITS,
  S3_PRESETS,
  s3Preset,
  toBlobStoreInput,
  validateBlobStoreForm,
  type BlobStoreErrors,
  type BlobStoreField,
  type BlobStoreForm,
  type QuotaUnit,
  type S3Server,
  type StoreKind,
} from '../../lib/blobStores';
import { TestOutcome } from './TestOutcome';
import { useConnectionTest } from './useConnectionTest';
import { RedirectFields } from './RedirectFields';

const FIELD_ORDER: BlobStoreField[] = ['name', 'quota', 'path', 'endpoint', 'bucket', 'accessKeyId', 'secretAccessKey'];
const id = (f: BlobStoreField) => `store-${f}`;
const errId = (f: BlobStoreField) => `store-${f}-error`;

/** Form for a new filesystem or S3 store. The secret key is write-only: sent once, never shown again. */
export function BlobStoreCreate({ onClose }: { onClose: () => void }) {
  const navigate = useNavigate();
  const [form, setForm] = useState<BlobStoreForm>(initialBlobStoreForm);
  const [submitted, setSubmitted] = useState(false);
  const create = useCreateBlobStore();
  const check = useConnectionTest();
  const errors = validateBlobStoreForm(form);
  const shown: BlobStoreErrors = submitted ? errors : {};

  const set = <K extends keyof BlobStoreForm>(k: K, v: BlobStoreForm[K]) => {
    if (create.isError) create.reset();
    setForm((f) => ({ ...f, [k]: v }));
  };

  const onSubmit = (e: FormEvent) => {
    e.preventDefault();
    setSubmitted(true);
    const first = FIELD_ORDER.find((f) => errors[f]);
    if (first) {
      document.getElementById(id(first))?.focus();
      return;
    }
    const input = toBlobStoreInput(form);
    const save = () => create.mutate(input, { onSuccess: (s) => void navigate({ to: '/blob-stores/$name', params: { name: s.name } }) });
    // S3 settings are tested before the store is added.
    if (form.kind === 's3') check.submit(input, save);
    else save();
  };
  // A server preset sets the addressing that server needs; the user can still change it.
  const setServer = (v: S3Server) => {
    if (create.isError) create.reset();
    setForm((f) => ({ ...f, server: v, usePathStyle: s3Preset(v).usePathStyle }));
  };
  const preset = s3Preset(form.server);
  const s3Input = form.kind === 's3' ? toBlobStoreInput(form) : null;
  const tested = s3Input ? check.resultFor(s3Input) : null;
  const onTest = () => {
    setSubmitted(true);
    const first = FIELD_ORDER.find((f) => errors[f]);
    if (first) {
      document.getElementById(id(first))?.focus();
      return;
    }
    if (s3Input) check.run(s3Input);
  };

  const field = (f: BlobStoreField, label: string, input: JSX.Element, hint?: string, wide = false) => (
    <div className={wide ? 'field field--wide' : 'field'}>
      <label htmlFor={id(f)} className="field__label">
        {label}
      </label>
      {input}
      {hint && (
        <span id={`${id(f)}-hint`} className="field__hint">
          {hint}
        </span>
      )}
      {shown[f] && (
        <span id={errId(f)} className="field__error">
          {shown[f]}
        </span>
      )}
    </div>
  );
  const a11y = (f: BlobStoreField, hint = false) => ({
    id: id(f),
    'aria-invalid': shown[f] ? true : undefined,
    'aria-describedby': [shown[f] ? errId(f) : '', hint ? `${id(f)}-hint` : ''].filter(Boolean).join(' ') || undefined,
  });
  const text = (f: 'name' | 'path' | 'endpoint' | 'bucket' | 'accessKeyId', placeholder?: string, hint = false) => (
    <input
      className="input input--mono"
      type="text"
      autoComplete="off"
      autoCapitalize="off"
      spellCheck={false}
      placeholder={placeholder}
      value={form[f]}
      onChange={(e) => set(f, e.target.value)}
      {...a11y(f, hint)}
    />
  );

  return (
    <Panel title="Add a blob store" titleId="add-store-title" className="store-create">
      <form onSubmit={onSubmit} noValidate aria-labelledby="add-store-title" className="store-create__form">
        <Segmented<StoreKind>
          label="Storage kind"
          options={[
            { value: 'fs', label: 'Filesystem' },
            { value: 's3', label: 'S3-compatible' },
          ]}
          value={form.kind}
          onChange={(k) => set('kind', k)}
          className="store-create__kind"
        />
        <div className="form-grid">
          {field('name', 'Name', text('name', 'e.g. s3-eu-primary', true), 'Lowercase letters, numbers and dashes. Cannot be changed later.')}
          {field(
            'quota',
            'Soft quota',
            <div className="quota-input">
              <input
                className="input"
                type="text"
                inputMode="decimal"
                autoComplete="off"
                placeholder="No quota"
                value={form.quota}
                onChange={(e) => set('quota', e.target.value)}
                {...a11y('quota', true)}
              />
              <label htmlFor="store-quota-unit" className="visually-hidden">
                Quota unit
              </label>
              <Select<QuotaUnit> id="store-quota-unit" value={form.quotaUnit} options={QUOTA_UNITS} onChange={(v) => set('quotaUnit', v)} />
            </div>,
            'A warning threshold, not a hard limit.',
          )}
          {form.kind === 'fs' ? (
            field('path', 'Directory on the server', text('path', '/var/lib/hangar/blobs', true), 'Absolute path; the hangar process needs write access.', true)
          ) : (
            <>
              <div className="field field--wide">
                <label htmlFor="store-server" className="field__label">
                  S3 server
                </label>
                <Select<S3Server> id="store-server" value={form.server} options={S3_PRESETS.map(({ value, label }) => ({ value, label }))} onChange={setServer} />
              </div>
              {field('bucket', 'Bucket', text('bucket', 'acme-artifacts'))}
              <div className="field">
                <label htmlFor="store-prefix" className="field__label">
                  Prefix <span className="field__optional">optional</span>
                </label>
                <input id="store-prefix" className="input input--mono" type="text" autoComplete="off" spellCheck={false} placeholder="hangar/" value={form.prefix} onChange={(e) => set('prefix', e.target.value)} />
              </div>
              {field('endpoint', 'Endpoint', text('endpoint', preset.endpoint || undefined, true), preset.hint)}
              <div className="field">
                <label htmlFor="store-region" className="field__label">
                  Region <span className="field__optional">optional</span>
                </label>
                <input id="store-region" className="input input--mono" type="text" autoComplete="off" spellCheck={false} placeholder="eu-central-1" value={form.region} onChange={(e) => set('region', e.target.value)} />
              </div>
              {field('accessKeyId', 'Access key id', text('accessKeyId', undefined, true), 'Leave both keys empty to use the environment or instance credentials.')}
              {field(
                'secretAccessKey',
                'Secret access key',
                <input
                  className="input"
                  type="password"
                  autoComplete="new-password"
                  value={form.secretAccessKey}
                  onChange={(e) => set('secretAccessKey', e.target.value)}
                  {...a11y('secretAccessKey', true)}
                />,
                'Write-only: stored encrypted and never shown again.',
              )}
              <label className="checkbox field--wide">
                <input type="checkbox" checked={form.usePathStyle} onChange={(e) => set('usePathStyle', e.target.checked)} />
                Path-style addressing (MinIO and most S3-compatible servers)
              </label>
              <RedirectFields id="store" d={form} set={(k, v) => set(k, v as never)} />
            </>
          )}
        </div>
        {submitted && Object.keys(errors).length > 0 && (
          <p className="form-error" role="alert">
            {Object.keys(errors).length === 1 ? 'One setting needs attention.' : `${Object.keys(errors).length} settings need attention.`}
          </p>
        )}
        {create.isError && (
          <p className="form-error" role="alert">
            {errorText(create.error, { action: 'add the blob store', status: { 409: 'A blob store with this name already exists.' } })}
          </p>
        )}
        {form.kind === 's3' && <TestOutcome result={tested} pending={check.pending} error={check.error} />}
        <div className="store-create__actions">
          <button type="button" className="button button--secondary" onClick={onClose}>
            Cancel
          </button>
          {form.kind === 's3' && (
            <button type="button" className="button button--secondary" onClick={onTest} disabled={check.pending || create.isPending}>
              Test connection
            </button>
          )}
          <button type="submit" className="button button--primary" disabled={create.isPending || check.pending}>
            {create.isPending ? 'Adding…' : tested && !tested.ok ? 'Add anyway' : 'Add blob store'}
          </button>
        </div>
      </form>
    </Panel>
  );
}
