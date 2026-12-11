/**
 * The repository's license policy (config.license_policy): versions whose
 * declared licenses it does not accept are quarantined after they arrive.
 */
import type { RepoForm, RepoFormErrors, RepoFormField } from '../../lib/repositories';
import { ListInput } from '../settings/controls';
import { FieldError, type Setter } from './RepoFormFields';
import { errorId, fieldId } from './repoFormHelpers';

const describedBy = (field: RepoFormField, errors: RepoFormErrors, hint: string) => (errors[field] ? errorId(field) : hint);

export function LicensePolicyFields({ form, set, errors, blur }: { form: RepoForm; set: Setter; errors: RepoFormErrors; blur: (f: RepoFormField) => () => void }) {
  return (
    <fieldset className="license-policy">
      <legend className="field__label">License policy</legend>
      <p className="field__hint">
        Versions whose declared licenses are not accepted are quarantined shortly after they are published or cached, and released when the
        policy changes. <code>MIT OR AGPL-3.0</code> is accepted when one alternative is; <code>*</code> matches any characters.
      </p>
      <div className="form-grid">
        <div className="field field--wide">
          <label htmlFor={fieldId('licenseDeny')} className="field__label">
            Never accept <span className="field__optional">optional</span>
          </label>
          <ListInput
            id={fieldId('licenseDeny')}
            values={form.licenseDeny}
            onChange={(v) => {
              set('licenseDeny', v);
              blur('licenseDeny')();
            }}
            placeholder="AGPL-* or SSPL-1.0"
            itemLabel="license"
            invalid={!!errors.licenseDeny}
            describedBy={describedBy('licenseDeny', errors, 'repo-licenseDeny-hint')}
          />
          {!errors.licenseDeny && (
            <span id="repo-licenseDeny-hint" className="field__hint">
              Wins over the allow list
            </span>
          )}
          <FieldError field="licenseDeny" errors={errors} />
        </div>
        <div className="field field--wide">
          <label htmlFor={fieldId('licenseAllow')} className="field__label">
            Accept only <span className="field__optional">optional</span>
          </label>
          <ListInput
            id={fieldId('licenseAllow')}
            values={form.licenseAllow}
            onChange={(v) => {
              set('licenseAllow', v);
              blur('licenseAllow')();
            }}
            placeholder="MIT, Apache-2.0 or BSD-*"
            itemLabel="license"
            invalid={!!errors.licenseAllow}
            describedBy={describedBy('licenseAllow', errors, 'repo-licenseAllow-hint')}
          />
          {!errors.licenseAllow && (
            <span id="repo-licenseAllow-hint" className="field__hint">
              Empty: every license not denied
            </span>
          )}
          <FieldError field="licenseAllow" errors={errors} />
        </div>
      </div>
      <label className="checkbox">
        <input type="checkbox" checked={form.licenseUnknownQuarantine} onChange={(e) => set('licenseUnknownQuarantine', e.target.checked)} />
        Quarantine packages that declare no license
      </label>
      <label className="checkbox">
        <input type="checkbox" checked={form.licenseCommercialOnly} onChange={(e) => set('licenseCommercialOnly', e.target.checked)} />
        Quarantine licenses that forbid commercial use (CC-BY-NC and research-only model licenses)
      </label>
    </fieldset>
  );
}
