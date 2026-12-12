/**
 * Settings → Authentication → SAML 2.0: Hangar as a service provider of
 * Okta, Microsoft Entra ID, ADFS, Keycloak or Google Workspace. The
 * administrator copies Hangar's URLs to the provider and gives Hangar the
 * provider's metadata (a URL, or the XML).
 */
import { useId, useState, type FormEvent } from 'react';
import { CopyButton } from '../../components/CopyButton';
import { Panel } from '../../components/Panel';
import { Field, Toggle } from './controls';
import { samlForm, validateSaml, type Errors, type SamlForm } from './model';
import { MappingSection } from './providerEditors';
import { errorMessage, fieldErrorsOf, useSamlSettings, useSaveSaml, type SAMLInput, type SAMLSettings } from './settingsApi';

function CopyRow({ label, value }: { label: string; value: string }) {
  return (
    <div className="redirect-uri">
      <span className="field__label">{label}</span>
      <span className="redirect-uri__value">
        <code>{value}</code>
        <CopyButton text={value} label={`Copy the ${label.toLowerCase()}`} />
      </span>
    </div>
  );
}

export function SamlPanel({ canEdit }: { canEdit: boolean }) {
  const q = useSamlSettings();
  if (q.isPending) {
    return (
      <Panel className="auth-editor" aria-busy="true" aria-label="SAML 2.0">
        <p className="meta">Loading the SAML settings…</p>
      </Panel>
    );
  }
  if (!q.data) {
    return (
      <Panel className="auth-editor" aria-label="SAML 2.0">
        <p className="form-error" role="alert">
          {errorMessage(q.error)}
        </p>
      </Panel>
    );
  }
  return <SamlEditor data={q.data} canEdit={canEdit} />;
}

function SamlEditor({ data, canEdit }: { data: SAMLSettings; canEdit: boolean }) {
  const id = useId();
  const titleId = `${id}-title`;
  const [form, setForm] = useState<SamlForm>(() => samlForm(data));
  const [errors, setErrors] = useState<Errors>({});
  const [saved, setSaved] = useState<string | null>(null);
  const save = useSaveSaml();
  const set = <K extends keyof SamlForm>(k: K, v: SamlForm[K]) => setForm((f) => ({ ...f, [k]: v }));
  const locked = !canEdit;

  const onSubmit = (e: FormEvent) => {
    e.preventDefault();
    const found = validateSaml(form);
    setErrors(found);
    setSaved(null);
    if (Object.keys(found).length) return;
    const body: SAMLInput = { ...form, group_roles: form.group_roles.map((r) => ({ group: r.group.trim(), roles: r.roles })), preset: '' };
    save.mutate(body, {
      onSuccess: (s) => {
        setForm(samlForm(s));
        setSaved(s.enabled ? 'Saved. SAML sign-in is on.' : 'Saved. SAML sign-in is off.');
      },
      onError: (err) => setErrors(fieldErrorsOf(err)),
    });
  };

  return (
    <Panel className="auth-editor" aria-labelledby={titleId}>
      <form onSubmit={onSubmit} noValidate aria-labelledby={titleId}>
        <div className="auth-editor__head">
          <div>
            <h2 id={titleId} className="auth-editor__title">
              SAML 2.0
            </h2>
            <p className="meta">Okta, Microsoft Entra ID, ADFS, Keycloak, Google Workspace and other SAML identity providers.</p>
          </div>
          <Toggle checked={form.enabled} onChange={(v) => set('enabled', v)} label="Sign in with SAML" disabled={locked} />
        </div>

        <div className="auth-setup">
          <p className="meta">Register Hangar at your provider as an application with these values (or give it the metadata URL):</p>
          <CopyRow label="Entity ID" value={data.sp_entity_id} />
          <CopyRow label="Assertion consumer service URL" value={data.acs_url} />
          <CopyRow label="Metadata URL" value={data.metadata_url} />
          <p className="meta">The provider posts back to Hangar from its own site: SAML sign-in needs Hangar on https.</p>
        </div>

        <div className="form-grid">
          <Field id={`${id}-url`} label="Provider metadata URL" error={errors.idp_metadata_url} hint="Read when saved and once a day">
            {(a) => (
              <input {...a} className="input" value={form.idp_metadata_url} disabled={locked} placeholder="https://login.microsoftonline.com/<tenant>/federationmetadata/2007-06/federationmetadata.xml" onChange={(e) => set('idp_metadata_url', e.target.value)} />
            )}
          </Field>
          <Field id={`${id}-name`} label="Button label" error={errors.display_name} hint="Continue with …">
            {(a) => <input {...a} className="input" value={form.display_name} disabled={locked} onChange={(e) => set('display_name', e.target.value)} />}
          </Field>
          <Field id={`${id}-xml`} label="Or the metadata XML" optional wide error={errors.idp_metadata_xml} hint="Used instead of the URL when set">
            {(a) => (
              <textarea {...a} className="input input--mono textarea" rows={4} spellCheck={false} value={form.idp_metadata_xml} disabled={locked} placeholder="<EntityDescriptor …>" onChange={(e) => set('idp_metadata_xml', e.target.value)} />
            )}
          </Field>
        </div>

        <details className="auth-setup__steps">
          <summary className="auth-setup__summary">Attributes and entity ID</summary>
          <div className="form-grid">
            <Field id={`${id}-user`} label="Username attribute" optional hint="Empty: the NameID">
              {(a) => <input {...a} className="input input--mono" value={form.username_attribute} disabled={locked} onChange={(e) => set('username_attribute', e.target.value)} />}
            </Field>
            <Field id={`${id}-email`} label="Email attribute">
              {(a) => <input {...a} className="input input--mono" value={form.email_attribute} disabled={locked} onChange={(e) => set('email_attribute', e.target.value)} />}
            </Field>
            <Field id={`${id}-dn`} label="Display name attribute">
              {(a) => <input {...a} className="input input--mono" value={form.name_attribute} disabled={locked} onChange={(e) => set('name_attribute', e.target.value)} />}
            </Field>
            <Field id={`${id}-groups`} label="Groups attribute">
              {(a) => <input {...a} className="input input--mono" value={form.groups_attribute} disabled={locked} onChange={(e) => set('groups_attribute', e.target.value)} />}
            </Field>
            <Field id={`${id}-entity`} label="Entity ID" optional hint="Empty: the metadata URL above">
              {(a) => <input {...a} className="input input--mono" value={form.entity_id} disabled={locked} onChange={(e) => set('entity_id', e.target.value)} />}
            </Field>
          </div>
        </details>

        <MappingSection
          id={`${id}-map`}
          ff={[]}
          rows={form.group_roles}
          defaultRoles={form.default_roles}
          allowedGroups={form.allowed_groups}
          autoCreate={form.auto_create}
          errors={errors}
          locked={locked}
          groupPlaceholder="hangar-admins"
          onRows={(v) => set('group_roles', v)}
          onDefaultRoles={(v) => set('default_roles', v)}
          onAllowedGroups={(v) => set('allowed_groups', v)}
          onAutoCreate={(v) => set('auto_create', v)}
        />

        {saved && (
          <p className="form-success" role="status">
            {saved}
          </p>
        )}
        {save.isError && Object.keys(fieldErrorsOf(save.error)).length === 0 && (
          <p className="form-error" role="alert">
            {errorMessage(save.error)}
          </p>
        )}
        <div className="auth-editor__footer">
          {!canEdit && <p className="meta auth-editor__readonly">Read-only: changing sign-in needs system:settings:admin.</p>}
          {canEdit && (
            <button type="submit" className="button button--primary auth-editor__button" disabled={save.isPending}>
              {save.isPending ? 'Saving…' : 'Save SAML'}
            </button>
          )}
        </div>
      </form>
    </Panel>
  );
}
