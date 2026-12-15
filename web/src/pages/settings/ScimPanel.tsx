/**
 * Settings → Authentication → SCIM 2.0: the identity provider creates,
 * updates and deactivates users and keeps their groups in Hangar.
 */
import { useId, useState, type FormEvent } from 'react';
import { CopyButton } from '../../components/CopyButton';
import { Panel } from '../../components/Panel';
import { Select } from '../../components/Select';
import { Field, Toggle } from './controls';
import { errorMessage, useSaveScim, useScimSettings, type SCIMSettings } from './settingsApi';

type SignIn = SCIMSettings['sign_in'];

const SIGN_IN: { value: SignIn; label: string; hint: string }[] = [
  { value: 'saml', label: 'SAML 2.0', hint: 'Entra ID, Okta, ADFS' },
  { value: 'oidc', label: 'OpenID Connect', hint: 'Keycloak, Entra ID, Okta' },
  { value: 'ldap', label: 'LDAP directory', hint: 'Active Directory' },
];

export function ScimPanel({ canEdit }: { canEdit: boolean }) {
  const q = useScimSettings();
  if (!q.data) {
    return (
      <Panel className="auth-editor" aria-busy={q.isPending || undefined} aria-label="SCIM provisioning">
        <p className={q.isError ? 'form-error' : 'meta'}>{q.isError ? errorMessage(q.error) : 'Loading the SCIM settings…'}</p>
      </Panel>
    );
  }
  return <ScimEditor data={q.data} canEdit={canEdit} />;
}

function ScimEditor({ data, canEdit }: { data: SCIMSettings; canEdit: boolean }) {
  const id = useId();
  const [enabled, setEnabled] = useState(data.enabled);
  const [signIn, setSignIn] = useState<SignIn>(data.sign_in);
  const [saved, setSaved] = useState<string | null>(null);
  const save = useSaveScim();
  const onSubmit = (e: FormEvent) => {
    e.preventDefault();
    setSaved(null);
    save.mutate({ enabled, sign_in: signIn }, { onSuccess: (s) => setSaved(s.enabled ? 'Saved. SCIM provisioning is on.' : 'Saved. SCIM provisioning is off.') });
  };
  return (
    <Panel className="auth-editor" aria-labelledby={`${id}-title`}>
      <form onSubmit={onSubmit} noValidate aria-labelledby={`${id}-title`}>
        <div className="auth-editor__head">
          <div>
            <h2 id={`${id}-title`} className="auth-editor__title">
              SCIM provisioning
            </h2>
            <p className="meta">Your identity provider creates and deactivates Hangar accounts and keeps their groups, so leavers lose access at once.</p>
          </div>
          <Toggle checked={enabled} onChange={setEnabled} label="Accept SCIM provisioning" disabled={!canEdit} />
        </div>
        <div className="auth-setup">
          <div className="redirect-uri">
            <span className="field__label">Tenant URL (SCIM base URL)</span>
            <span className="redirect-uri__value">
              <code>{data.base_url}</code>
              <CopyButton text={data.base_url} label="Copy the SCIM base URL" />
            </span>
          </div>
          <p className="meta">
            Secret token: an access token of a service account that holds system:users:admin and every role the provisioned groups map to (Access →
            Service accounts → New token). Group names are matched by the group → role mapping of the sign-in chosen here.
          </p>
        </div>
        <div className="form-grid">
          <Field id={`${id}-signin`} label="Provisioned users sign in with">
            {(a) => <Select<SignIn> id={a.id} value={signIn} options={SIGN_IN} onChange={setSignIn} disabled={!canEdit} />}
          </Field>
        </div>
        {saved && (
          <p className="form-success" role="status">
            {saved}
          </p>
        )}
        {save.isError && (
          <p className="form-error" role="alert">
            {errorMessage(save.error)}
          </p>
        )}
        <div className="auth-editor__footer">
          {!canEdit && <p className="meta auth-editor__readonly">Read-only: changing sign-in needs system:settings:admin.</p>}
          {canEdit && (
            <button type="submit" className="button button--primary auth-editor__button" disabled={save.isPending}>
              {save.isPending ? 'Saving…' : 'Save SCIM'}
            </button>
          )}
        </div>
      </form>
    </Panel>
  );
}
