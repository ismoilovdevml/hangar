import { useEffect, useId, useRef, useState, type FormEvent } from 'react';
import { ApiRequestError } from '../../api/client';
import { useSession } from '../../api/hooks';
import { saveBlob } from '../../api/ops';
import { CopyButton } from '../../components/CopyButton';
import { Dialog } from '../../components/Dialog';
import { Panel } from '../../components/Panel';
import { Pill } from '../../components/Pill';
import { Time } from '../../components/Time';
import { errorText } from '../../lib/apiError';
import { copyText } from '../../lib/clipboard';
import { useConfirmTotp, useDisableMfa, useNewRecoveryCodes, useStartTotp, type TOTPSetup } from './api';
import { groupKey, recoveryCodesFile } from './model';
import { Field, Notice } from './ui';

/** Error code of a wrong, expired or already used code. */
const MFA_INVALID = 'mfa_invalid';

/** Only digits, at most six: a pasted "123 456" becomes "123456". */
const digitsOnly = (v: string) => v.replace(/\D/g, '').slice(0, 6);

function lockText(err: ApiRequestError): string {
  const mins = err.retryAfter ? Math.ceil(err.retryAfter / 60) : null;
  return `Your account is locked after repeated wrong passwords or codes. ${mins ? `Try again in ${mins} min` : 'Try again later'}, or ask an administrator to unlock it.`;
}

/** What went wrong with a code sent to the server. */
function codeError(err: unknown, action: string, recoveryAllowed = false): string {
  if (err instanceof ApiRequestError) {
    if (err.code === MFA_INVALID)
      return recoveryAllowed
        ? 'That code is not valid. Enter the code the app shows now, or an unused recovery code.'
        : 'That code is not valid. Enter the code the app shows now; a new one appears every 30 seconds.';
    if (err.status === 423) return lockText(err);
  }
  return errorText(err, { action });
}

interface RecoveryCodesViewProps {
  codes: string[];
  /** Named in the downloaded file: the username and the server. */
  account: string;
  doneLabel?: string;
  onDone: () => void;
}

/** The one-time view of new recovery codes: copy, download, then confirm they are saved. */
export function RecoveryCodesView({ codes, account, doneLabel = 'Done', onDone }: RecoveryCodesViewProps) {
  const [saved, setSaved] = useState(false);
  const [copied, setCopied] = useState(false);
  const ref = useRef<HTMLDivElement>(null);
  const listId = useId();
  // Start at the codes: the form this replaces may have been scrolled.
  useEffect(() => {
    ref.current?.querySelector<HTMLElement>('.mfa-codes__actions button')?.focus({ preventScroll: true });
    ref.current?.scrollIntoView({ block: 'nearest' });
  }, []);
  const text = codes.join('\n');
  return (
    <div className="mfa-codes" ref={ref}>
      <p className="warn-note" role="status">
        Save these recovery codes now. They are shown only once. Each one signs you in once if you cannot use your authenticator app.
      </p>
      <ul id={listId} className="mfa-codes__list" aria-label="Recovery codes" data-testid="recovery-codes">
        {codes.map((c) => (
          <li key={c}>{c}</li>
        ))}
      </ul>
      <div className="mfa-codes__actions">
        <button
          type="button"
          className="button button--secondary button--sm"
          onClick={async () => {
            if (await copyText(text)) setCopied(true);
          }}
        >
          {copied ? 'Copied' : 'Copy codes'}
        </button>
        <button
          type="button"
          className="button button--secondary button--sm"
          onClick={() => saveBlob(new Blob([recoveryCodesFile(codes, account)], { type: 'text/plain' }), 'hangar-recovery-codes.txt')}
        >
          Download .txt
        </button>
        <span className="visually-hidden" aria-live="polite">
          {copied ? 'Copied to clipboard' : ''}
        </span>
      </div>
      <label className="checkbox">
        <input type="checkbox" checked={saved} onChange={(e) => setSaved(e.target.checked)} />I have saved the recovery codes
      </label>
      <div className="dialog-actions">
        <button type="button" className="button button--primary" disabled={!saved} onClick={onDone}>
          {doneLabel}
        </button>
      </div>
    </div>
  );
}

interface CodeFieldProps {
  id: string;
  label: string;
  value: string;
  onChange: (v: string) => void;
  error?: string | null | false;
  autoFocus?: boolean;
}

/** The six-digit code from the app: a numeric keyboard on phones, filled in by password managers. */
function CodeField({ id, label, value, onChange, error, autoFocus }: CodeFieldProps) {
  return (
    <Field id={id} label={label} error={error}>
      <input
        className="input input--mono mfa-code"
        type="text"
        inputMode="numeric"
        autoComplete="one-time-code"
        pattern="[0-9]*"
        spellCheck={false}
        value={value}
        onChange={(e) => onChange(digitsOnly(e.target.value))}
        data-autofocus={autoFocus || undefined}
      />
    </Field>
  );
}

function ScanStep({ setup, onConfirmed, onCancel }: { setup: TOTPSetup; onConfirmed: (codes: string[]) => void; onCancel?: () => void }) {
  const [code, setCode] = useState('');
  const [submitted, setSubmitted] = useState(false);
  const confirm = useConfirmTotp();
  const codeId = useId();
  const src = `data:image/svg+xml;charset=utf-8,${encodeURIComponent(setup.qr_svg)}`;
  const missing = code.length !== 6 ? 'Enter the six digits the app shows.' : null;
  const submit = (e: FormEvent) => {
    e.preventDefault();
    setSubmitted(true);
    if (missing || confirm.isPending) return;
    confirm.mutate(code, {
      onSuccess: (r) => onConfirmed(r.recovery_codes),
      onError: () => setCode(''),
    });
  };
  return (
    <form className="mfa-setup" onSubmit={submit} noValidate>
      <div className="mfa-step">
        <p className="mfa-step__title">
          <span className="mfa-step__number" aria-hidden="true">
            1
          </span>
          Scan the QR code with an authenticator app on your phone
        </p>
        <div className="mfa-scan">
          <span className="mfa-qr">
            <img src={src} width={168} height={168} alt={`QR code to add ${setup.account} to an authenticator app`} />
          </span>
          <div className="mfa-scan__key">
            <p className="meta">Cannot scan it? Type this key into the app instead:</p>
            <div className="secret-box mfa-key">
              <code className="secret-box__value mfa-key__value" data-testid="totp-key">
                {groupKey(setup.secret)}
              </code>
              <CopyButton text={setup.secret} label="Copy key" />
            </div>
            <p className="meta">
              Account <span className="mono">{setup.account}</span>, time-based, {setup.digits} digits every {setup.period} seconds.
            </p>
          </div>
        </div>
      </div>
      <div className="mfa-step">
        <p className="mfa-step__title">
          <span className="mfa-step__number" aria-hidden="true">
            2
          </span>
          Enter the code the app shows
        </p>
        <CodeField id={codeId} label="Six-digit code" value={code} onChange={setCode} error={submitted && !confirm.isError && missing} />
        {confirm.isError && (
          <p className="form-error" role="alert">
            {codeError(confirm.error, 'turn on two-factor sign-in')}
          </p>
        )}
      </div>
      <div className="dialog-actions">
        {onCancel && (
          <button type="button" className="button button--secondary" onClick={onCancel} disabled={confirm.isPending}>
            Cancel
          </button>
        )}
        <button type="submit" className="button button--primary" disabled={confirm.isPending}>
          {confirm.isPending ? 'Checking…' : 'Turn on two-factor sign-in'}
        </button>
      </div>
    </form>
  );
}

interface TwoFactorSetupProps {
  /** After the recovery codes are saved. */
  onDone: () => void;
  onCancel?: () => void;
  doneLabel?: string;
}

/**
 * Setting up an authenticator app: a new key as a QR code and as text, a
 * code from the app to confirm it, then the recovery codes, shown once. Used
 * on My account and on the set-up page the server's policy sends users to.
 */
export function TwoFactorSetup({ onDone, onCancel, doneLabel }: TwoFactorSetupProps) {
  const start = useStartTotp();
  const { mutate: begin } = start;
  const session = useSession();
  const [codes, setCodes] = useState<string[] | null>(null);
  const started = useRef(false);
  // One key per set-up: the effect may run twice in development.
  useEffect(() => {
    if (started.current) return;
    started.current = true;
    begin();
  }, [begin]);

  if (codes) {
    const account = start.data?.account ?? session.data?.user.username ?? '';
    return <RecoveryCodesView codes={codes} account={account} doneLabel={doneLabel} onDone={onDone} />;
  }
  if (start.isError) {
    return (
      <div className="mfa-setup">
        <p className="form-error" role="alert">
          {errorText(start.error, { action: 'start setting up two-factor sign-in' })}
        </p>
        <div className="dialog-actions">
          {onCancel && (
            <button type="button" className="button button--secondary" onClick={onCancel}>
              Cancel
            </button>
          )}
          <button type="button" className="button button--primary" onClick={() => begin()}>
            Try again
          </button>
        </div>
      </div>
    );
  }
  if (!start.data) return <p className="meta">Preparing a new key…</p>;
  return <ScanStep setup={start.data} onConfirmed={setCodes} onCancel={onCancel} />;
}

/* ---------------------------------------------------------------- My account */

/** My account: turn two-factor sign-in on or off, and replace the recovery codes. */
export function TwoFactorPanel() {
  const s = useSession().data!;
  const mfa = s.mfa;
  const [mode, setMode] = useState<'idle' | 'setup'>('idle');
  const [dialog, setDialog] = useState<'codes' | 'off' | null>(null);
  const [notice, setNotice] = useState('');
  if (!mfa) return null;
  const left = mfa.recovery_codes_left;
  return (
    <Panel title="Two-factor sign-in" titleId="two-factor-title">
      <div className="dialog-form">
        {!mfa.available ? (
          <p className="meta">Two-factor sign-in is not available on this server. An administrator can turn it on by giving the server a secret key.</p>
        ) : mode === 'setup' ? (
          <TwoFactorSetup
            onCancel={() => setMode('idle')}
            onDone={() => {
              setMode('idle');
              setNotice('Two-factor sign-in is on. Your other devices were signed out.');
            }}
          />
        ) : (
          <>
            <dl className="summary__list">
              <dt>Status</dt>
              <dd>
                {mfa.enabled ? (
                  <span className="pill-row">
                    <Pill tone="ok">On</Pill>
                    {mfa.enabled_at && (
                      <span className="meta">
                        since <Time value={mfa.enabled_at} mode="date" />
                      </span>
                    )}
                  </span>
                ) : (
                  <Pill tone="neutral">Off</Pill>
                )}
              </dd>
              {mfa.enabled && (
                <>
                  <dt>Recovery codes</dt>
                  <dd>{left === 1 ? '1 left' : `${left} left`}</dd>
                </>
              )}
            </dl>
            {mfa.enabled && left <= 2 && (
              <p className="warn-note">
                {left === 0 ? 'You have no recovery codes left.' : `Only ${left === 1 ? 'one recovery code is' : `${left} recovery codes are`} left.`} Make new
                ones so you can still sign in without your phone.
              </p>
            )}
            {notice && <Notice message={notice} />}
            {mfa.enabled ? (
              <p className="meta">
                Signing in with your password also asks for a code from your authenticator app. Package clients and scripts need an access token: your
                password no longer works there.
              </p>
            ) : (
              <p className="meta">
                Ask for a code from an authenticator app on your phone each time you sign in with your password, so a stolen password is not enough.
                Package clients and scripts then need an access token.
              </p>
            )}
            {mfa.required && <p className="meta">Your organisation requires two-factor sign-in for your account, so it cannot be turned off.</p>}
            <div className="dialog-actions">
              {mfa.enabled ? (
                <>
                  {!mfa.required && (
                    <button type="button" className="button button--danger-ghost" onClick={() => setDialog('off')}>
                      Turn off
                    </button>
                  )}
                  <button type="button" className="button button--secondary" onClick={() => setDialog('codes')}>
                    New recovery codes
                  </button>
                </>
              ) : (
                <button
                  type="button"
                  className="button button--primary"
                  onClick={() => {
                    setNotice('');
                    setMode('setup');
                  }}
                >
                  Set up two-factor sign-in
                </button>
              )}
            </div>
          </>
        )}
      </div>
      {dialog === 'codes' && <NewCodesDialog onClose={() => setDialog(null)} onDone={() => setNotice('New recovery codes made. The old ones no longer work.')} />}
      {dialog === 'off' && <TurnOffDialog onClose={() => setDialog(null)} onDone={() => setNotice('Two-factor sign-in is off.')} />}
    </Panel>
  );
}

function NewCodesDialog({ onClose, onDone }: { onClose: () => void; onDone: () => void }) {
  const session = useSession();
  const [code, setCode] = useState('');
  const [submitted, setSubmitted] = useState(false);
  const [codes, setCodes] = useState<string[] | null>(null);
  const make = useNewRecoveryCodes();
  const id = useId();
  const missing = code.length !== 6 ? 'Enter the six digits the app shows.' : null;
  const account = `${session.data?.user.username ?? ''} (${window.location.host})`;
  return (
    <Dialog
      title={codes ? 'Save your new recovery codes' : 'New recovery codes'}
      description={codes ? undefined : 'Your old recovery codes stop working. Confirm with a code from your authenticator app.'}
      onClose={onClose}
      dismissible={!codes && !make.isPending}
    >
      {codes ? (
        <RecoveryCodesView
          codes={codes}
          account={account}
          onDone={() => {
            onDone();
            onClose();
          }}
        />
      ) : (
        <form
          className="dialog-form"
          noValidate
          onSubmit={(e) => {
            e.preventDefault();
            setSubmitted(true);
            if (missing || make.isPending) return;
            make.mutate(code, { onSuccess: (r) => setCodes(r.recovery_codes), onError: () => setCode('') });
          }}
        >
          <CodeField id={id} label="Six-digit code from the app" value={code} onChange={setCode} error={submitted && !make.isError && missing} autoFocus />
          {make.isError && (
            <p className="form-error" role="alert">
              {codeError(make.error, 'make new recovery codes')}
            </p>
          )}
          <div className="dialog-actions">
            <button type="button" className="button button--secondary" onClick={onClose} disabled={make.isPending}>
              Cancel
            </button>
            <button type="submit" className="button button--primary" disabled={make.isPending}>
              {make.isPending ? 'Making…' : 'Make new codes'}
            </button>
          </div>
        </form>
      )}
    </Dialog>
  );
}

function TurnOffDialog({ onClose, onDone }: { onClose: () => void; onDone: () => void }) {
  const [password, setPassword] = useState('');
  const [code, setCode] = useState('');
  const [submitted, setSubmitted] = useState(false);
  const off = useDisableMfa();
  const ids = { password: useId(), code: useId() };
  const errors = {
    password: !password ? 'Enter your password.' : null,
    code: !code.trim() ? 'Enter a code from the app or a recovery code.' : null,
  };
  const failure = (err: unknown): string => {
    if (err instanceof ApiRequestError) {
      if (err.status === 400 && (err.body?.message ?? '').includes('current password is incorrect')) return 'The password is wrong.';
      if (err.status === 403 && err.code === 'forbidden') return 'Your organisation requires two-factor sign-in for your account, so it cannot be turned off.';
    }
    return codeError(err, 'turn off two-factor sign-in', true);
  };
  return (
    <Dialog
      title="Turn off two-factor sign-in?"
      description="Signing in then needs only your password, and your recovery codes stop working."
      onClose={onClose}
      dismissible={!off.isPending}
    >
      <form
        className="dialog-form"
        noValidate
        onSubmit={(e) => {
          e.preventDefault();
          setSubmitted(true);
          if (errors.password || errors.code || off.isPending) return;
          off.mutate(
            { password, code: code.trim() },
            {
              onSuccess: () => {
                onDone();
                onClose();
              },
              onError: () => setCode(''),
            },
          );
        }}
      >
        <Field id={ids.password} label="Your password" error={submitted && errors.password}>
          <input type="password" className="input" value={password} onChange={(e) => setPassword(e.target.value)} autoComplete="current-password" data-autofocus />
        </Field>
        <Field id={ids.code} label="Code from the app or a recovery code" error={submitted && !off.isError && errors.code}>
          <input
            type="text"
            className="input input--mono"
            value={code}
            onChange={(e) => setCode(e.target.value)}
            autoComplete="one-time-code"
            autoCapitalize="off"
            spellCheck={false}
          />
        </Field>
        {off.isError && (
          <p className="form-error" role="alert">
            {failure(off.error)}
          </p>
        )}
        <div className="dialog-actions">
          <button type="button" className="button button--secondary" onClick={onClose} disabled={off.isPending}>
            Cancel
          </button>
          <button type="submit" className="button button--danger" disabled={off.isPending}>
            {off.isPending ? 'Turning off…' : 'Turn off'}
          </button>
        </div>
      </form>
    </Dialog>
  );
}
