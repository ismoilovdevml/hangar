import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { describe, expect, it, vi } from 'vitest';
import { csrfToken } from '../api/client';
import { safeRedirect } from '../lib/redirect';
import { accessState, enableMockMfa, MOCK_WRONG_OTP } from '../mocks/access';
import { session } from '../mocks/data';
import { mockState } from '../mocks/handlers';
import { server } from '../mocks/node';
import { groupKey, recoveryCodesFile } from '../pages/access/model';
import { renderApp } from './render';

type User = ReturnType<typeof userEvent.setup>;

const twoFactorPanel = () => screen.findByRole('region', { name: 'Two-factor sign-in' });

/** Signs in from the sign-in page with the password; the second step follows when two-factor sign-in is on. */
async function signIn(user: User, path = '/login') {
  mockState.signedIn = false;
  const utils = renderApp(path);
  await user.type(await screen.findByLabelText('Username'), 'd.ismoilov');
  await user.type(screen.getByLabelText('Password'), 'correct-horse');
  await user.click(screen.getByRole('button', { name: 'Sign in' }));
  return utils;
}

/** Stubs the download of a file and returns what was saved. */
function captureDownloads() {
  const blobs: Blob[] = [];
  const create = vi.fn((b: Blob) => {
    blobs.push(b);
    return 'blob:recovery-codes';
  });
  Object.assign(URL, { createObjectURL: create, revokeObjectURL: vi.fn() });
  const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {});
  return { blobs, click };
}

describe('two-factor sign-in on My account', () => {
  it('sets up an authenticator app and shows the recovery codes once', async () => {
    const user = userEvent.setup();
    const downloads = captureDownloads();
    const csrfBefore = mockState.csrf;
    renderApp('/account');
    const panel = await twoFactorPanel();
    expect(within(panel).getByText('Off')).toBeInTheDocument();
    await user.click(within(panel).getByRole('button', { name: 'Set up two-factor sign-in' }));

    const qr = await within(panel).findByRole('img', { name: /QR code to add d\.ismoilov@pkg\.acme\.io/ });
    expect(qr.getAttribute('src')).toMatch(/^data:image\/svg\+xml;charset=utf-8,%3Csvg/);
    const pending = accessState.mfa.pending!;
    expect(within(panel).getByTestId('totp-key')).toHaveTextContent(groupKey(pending));
    expect(within(panel).getByRole('button', { name: 'Copy key' })).toBeInTheDocument();
    const field = within(panel).getByLabelText('Six-digit code');
    expect(field).toHaveAttribute('inputmode', 'numeric');
    expect(field).toHaveAttribute('autocomplete', 'one-time-code');

    // Six digits are needed before anything is sent; a wrong code is explained.
    await user.click(within(panel).getByRole('button', { name: 'Turn on two-factor sign-in' }));
    expect(within(panel).getByText('Enter the six digits the app shows.')).toBeInTheDocument();
    await user.type(field, MOCK_WRONG_OTP);
    await user.click(within(panel).getByRole('button', { name: 'Turn on two-factor sign-in' }));
    expect(await within(panel).findByRole('alert')).toHaveTextContent('That code is not valid.');
    expect(accessState.mfa.enabledAt).toBeNull();

    // Letters and spaces are dropped: a pasted "123 456" is the code.
    await user.type(within(panel).getByLabelText('Six-digit code'), '123 456');
    expect(within(panel).getByLabelText('Six-digit code')).toHaveValue('123456');
    await user.click(within(panel).getByRole('button', { name: 'Turn on two-factor sign-in' }));

    const list = await within(panel).findByRole('list', { name: 'Recovery codes' });
    const codes = accessState.mfa.recoveryCodes;
    expect(codes).toHaveLength(10);
    expect(within(list).getAllByRole('listitem').map((li) => li.textContent)).toEqual(codes);
    expect(within(panel).getByText(/They are shown only once/)).toBeInTheDocument();
    // The session was replaced: the next request carries the new CSRF token.
    expect(mockState.csrf).not.toBe(csrfBefore);
    expect(csrfToken()).toBe(mockState.csrf);

    await user.click(within(panel).getByRole('button', { name: 'Download .txt' }));
    await waitFor(() => expect(downloads.click).toHaveBeenCalled());
    const text = await downloads.blobs[0]!.text();
    for (const c of codes) expect(text).toContain(c);
    expect(text).toContain('d.ismoilov@pkg.acme.io');
    downloads.click.mockRestore();

    const done = within(panel).getByRole('button', { name: 'Done' });
    expect(done).toBeDisabled();
    await user.click(within(panel).getByLabelText('I have saved the recovery codes'));
    await user.click(done);
    expect(await within(panel).findByText('Two-factor sign-in is on. Your other devices were signed out.')).toBeInTheDocument();
    expect(within(panel).getByText('On')).toBeInTheDocument();
    expect(within(panel).getByText('10 left')).toBeInTheDocument();
    expect(accessState.audit.some((e) => e.action === 'mfa.enable')).toBe(true);
  });

  it('makes new recovery codes with a current code', async () => {
    const old = enableMockMfa();
    const user = userEvent.setup();
    renderApp('/account');
    const panel = await twoFactorPanel();
    await user.click(within(panel).getByRole('button', { name: 'New recovery codes' }));
    const dialog = await screen.findByRole('dialog', { name: 'New recovery codes' });
    await user.type(within(dialog).getByLabelText('Six-digit code from the app'), MOCK_WRONG_OTP);
    await user.click(within(dialog).getByRole('button', { name: 'Make new codes' }));
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('That code is not valid.');
    await user.type(within(dialog).getByLabelText('Six-digit code from the app'), '654321');
    await user.click(within(dialog).getByRole('button', { name: 'Make new codes' }));

    const shown = await screen.findByRole('dialog', { name: 'Save your new recovery codes' });
    const fresh = accessState.mfa.recoveryCodes;
    expect(fresh).not.toEqual(old);
    expect(within(within(shown).getByRole('list', { name: 'Recovery codes' })).getAllByRole('listitem')).toHaveLength(10);
    await user.click(within(shown).getByLabelText('I have saved the recovery codes'));
    await user.click(within(shown).getByRole('button', { name: 'Done' }));
    expect(await within(panel).findByText('New recovery codes made. The old ones no longer work.')).toBeInTheDocument();
  });

  it('turns it off with the password and a code', async () => {
    enableMockMfa();
    const user = userEvent.setup();
    renderApp('/account');
    const panel = await twoFactorPanel();
    await user.click(within(panel).getByRole('button', { name: 'Turn off' }));
    const dialog = await screen.findByRole('dialog', { name: 'Turn off two-factor sign-in?' });
    await user.type(within(dialog).getByLabelText('Your password'), 'wrong');
    await user.type(within(dialog).getByLabelText('Code from the app or a recovery code'), '111111');
    await user.click(within(dialog).getByRole('button', { name: 'Turn off' }));
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('The password is wrong.');

    await user.clear(within(dialog).getByLabelText('Your password'));
    await user.type(within(dialog).getByLabelText('Your password'), 'password1234');
    await user.type(within(dialog).getByLabelText('Code from the app or a recovery code'), '111111');
    await user.click(within(dialog).getByRole('button', { name: 'Turn off' }));
    expect(await within(panel).findByText('Two-factor sign-in is off.')).toBeInTheDocument();
    expect(accessState.mfa.enabledAt).toBeNull();
    expect(await within(panel).findByRole('button', { name: 'Set up two-factor sign-in' })).toBeInTheDocument();
  });

  it('cannot be turned off while the policy requires it', async () => {
    enableMockMfa();
    mockState.mfaRequired = true;
    renderApp('/account');
    const panel = await twoFactorPanel();
    expect(within(panel).getByText(/requires two-factor sign-in for your account, so it cannot be turned off/)).toBeInTheDocument();
    expect(within(panel).queryByRole('button', { name: 'Turn off' })).not.toBeInTheDocument();
    expect(within(panel).getByRole('button', { name: 'New recovery codes' })).toBeInTheDocument();
  });

  it('is not offered to single sign-on accounts', async () => {
    server.use(
      http.get('*/api/v1/auth/session', () =>
        HttpResponse.json({ ...session, user: { ...session.user, source: 'oidc' }, mfa: { ...session.mfa!, available: false } }),
      ),
    );
    renderApp('/account');
    expect(await screen.findByRole('heading', { name: 'My account', level: 1 })).toBeInTheDocument();
    expect(screen.queryByRole('region', { name: 'Two-factor sign-in' })).not.toBeInTheDocument();
  });

  it('builds a readable key and recovery file', () => {
    expect(groupKey('JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP')).toBe('JBSW Y3DP EHPK 3PXP JBSW Y3DP EHPK 3PXP');
    const file = recoveryCodesFile(['abcde-fghjk', 'mnpqr-stuvw'], 'alice@pkg.example', new Date('2026-12-24T10:30:00Z'));
    expect(file).toContain('Account: alice@pkg.example');
    expect(file).toContain('Created: 2026-12-24 10:30 UTC');
    expect(file.trim().split('\n').slice(-2)).toEqual(['abcde-fghjk', 'mnpqr-stuvw']);
  });
});

describe('two-factor sign-in at sign-in', () => {
  it('asks for the code after the password, then signs in', async () => {
    enableMockMfa();
    const user = userEvent.setup();
    const { history } = await signIn(user);
    const code = await screen.findByLabelText('Six-digit code');
    expect(code).toHaveFocus();
    expect(code).toHaveAttribute('autocomplete', 'one-time-code');
    expect(screen.getByText(/Two-factor sign-in is on for/)).toBeInTheDocument();
    expect(screen.getByText(/Lost your phone and your recovery codes\?/)).toBeInTheDocument();
    expect(screen.queryByText(/Forgot your password/)).not.toBeInTheDocument();
    // The password step is gone, but nothing was signed in yet.
    expect(screen.queryByLabelText('Password')).not.toBeInTheDocument();
    expect(mockState.signedIn).toBe(false);

    await user.click(screen.getByRole('button', { name: 'Verify' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('Enter the six digits your authenticator app shows.');
    await user.type(code, MOCK_WRONG_OTP);
    await user.click(screen.getByRole('button', { name: 'Verify' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('That code is not valid. Enter the code the app shows now. 4 attempts left before a 15-minute lock.');
    expect(screen.getByLabelText('Six-digit code')).toHaveValue('');

    await user.type(screen.getByLabelText('Six-digit code'), '246810');
    await user.click(screen.getByRole('button', { name: 'Verify' }));
    await waitFor(() => expect(history.location.pathname).toBe('/'));
    expect(mockState.signedIn).toBe(true);
  });

  it('signs in with a recovery code, once', async () => {
    const codes = enableMockMfa();
    const user = userEvent.setup();
    const { history } = await signIn(user);
    await screen.findByLabelText('Six-digit code');
    await user.click(screen.getByRole('button', { name: 'Use a recovery code' }));
    const field = screen.getByLabelText('Recovery code');
    expect(field).toHaveFocus();
    // Case, spaces and dashes do not matter.
    await user.type(field, ` ${codes[0]!.toUpperCase().replace('-', ' ')} `);
    await user.click(screen.getByRole('button', { name: 'Verify' }));
    await waitFor(() => expect(history.location.pathname).toBe('/'));
    expect(accessState.mfa.recoveryCodes).toHaveLength(9);
    expect(accessState.mfa.recoveryCodes).not.toContain(codes[0]);
  });

  it('refuses a spent recovery code and goes back to the password', async () => {
    const codes = enableMockMfa();
    const user = userEvent.setup();
    await signIn(user);
    await screen.findByLabelText('Six-digit code');
    await user.click(screen.getByRole('button', { name: 'Use a recovery code' }));
    await user.type(screen.getByLabelText('Recovery code'), codes[0]!);
    // Spent meanwhile, in another tab.
    server.use(
      http.post('*/api/v1/auth/login', () =>
        HttpResponse.json({ code: 'mfa_invalid', message: 'the code is not valid' }, { status: 401 }),
      ),
    );
    await user.click(screen.getByRole('button', { name: 'Verify' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('That recovery code is not valid, or it was used already.');

    await user.click(screen.getByRole('button', { name: 'Back' }));
    expect(screen.getByLabelText('Password')).toHaveValue('');
    expect(screen.getByLabelText('Password')).toHaveFocus();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
  });

  it('explains a lock on the code step', async () => {
    enableMockMfa();
    const user = userEvent.setup();
    await signIn(user);
    await screen.findByLabelText('Six-digit code');
    server.use(
      http.post('*/api/v1/auth/login', () =>
        HttpResponse.json({ code: 'locked', message: 'too many failed sign-ins', retry_after: 900 }, { status: 423, headers: { 'Retry-After': '900' } }),
      ),
    );
    await user.type(screen.getByLabelText('Six-digit code'), '123456');
    await user.click(screen.getByRole('button', { name: 'Verify' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('This sign-in is locked for 15 min after too many failed attempts.');
    expect(screen.getByRole('button', { name: /Try again in/ })).toBeDisabled();
  });

  it('sends the password again with the code', async () => {
    enableMockMfa();
    const bodies: Record<string, unknown>[] = [];
    server.events.on('request:start', async ({ request }) => {
      if (request.method === 'POST' && request.url.endsWith('/api/v1/auth/login')) bodies.push((await request.clone().json()) as Record<string, unknown>);
    });
    const user = userEvent.setup();
    await signIn(user);
    await user.type(await screen.findByLabelText('Six-digit code'), '135790');
    await user.click(screen.getByRole('button', { name: 'Verify' }));
    await waitFor(() => expect(bodies).toHaveLength(2));
    expect(bodies[0]).toEqual({ username: 'd.ismoilov', password: 'correct-horse', remember: false, realm: 'local' });
    expect(bodies[1]).toEqual({ username: 'd.ismoilov', password: 'correct-horse', remember: false, realm: 'local', otp: '135790' });
    server.events.removeAllListeners();
  });
});

describe('required two-factor set-up', () => {
  it('routes a user the policy covers to the set-up page, and nowhere else, then continues', async () => {
    mockState.mfaRequired = true;
    const user = userEvent.setup();
    const { history } = renderApp('/repositories');
    await waitFor(() => expect(history.location.pathname).toBe('/setup-two-factor'));
    expect(new URLSearchParams(history.location.search).get('redirect')).toBe('/repositories');
    expect(await screen.findByRole('heading', { name: 'Set up two-factor sign-in', level: 1 })).toBeInTheDocument();
    expect(screen.queryByRole('navigation', { name: /main/i })).not.toBeInTheDocument();
    expect(await screen.findByRole('img', { name: /QR code to add/ })).toBeInTheDocument();

    history.push('/blob-stores');
    await waitFor(() => expect(new URLSearchParams(history.location.search).get('redirect')).toBe('/blob-stores'));
    expect(history.location.pathname).toBe('/setup-two-factor');

    await user.type(await screen.findByLabelText('Six-digit code'), '112233');
    await user.click(screen.getByRole('button', { name: 'Turn on two-factor sign-in' }));
    await screen.findByRole('list', { name: 'Recovery codes' });
    expect(mockState.mfaSetupRequired).toBe(false);
    await user.click(screen.getByLabelText('I have saved the recovery codes'));
    await user.click(screen.getByRole('button', { name: 'Continue' }));
    await waitFor(() => expect(history.location.pathname).toBe('/blob-stores'));
    expect(await screen.findByRole('heading', { name: 'Blob stores', level: 1 })).toBeInTheDocument();
  });

  it('lets the user sign out instead', async () => {
    mockState.mfaRequired = true;
    const user = userEvent.setup();
    const { history } = renderApp('/setup-two-factor');
    await user.click(await screen.findByRole('button', { name: 'Sign out' }));
    await waitFor(() => expect(history.location.pathname).toBe('/login'));
    expect(mockState.signedIn).toBe(false);
  });

  it('sends an open tab to the set-up page when the server starts refusing', async () => {
    const { history } = renderApp('/repositories');
    await screen.findByRole('heading', { name: 'Repositories', level: 1 });
    // The policy changed meanwhile: every call is now refused with mfa_setup_required.
    mockState.mfaRequired = true;
    history.push('/blob-stores');
    await waitFor(() => expect(history.location.pathname).toBe('/setup-two-factor'));
    expect(await screen.findByRole('heading', { name: 'Set up two-factor sign-in', level: 1 })).toBeInTheDocument();
  });

  it('leaves the set-up page for a user who needs none', async () => {
    const { history } = renderApp('/setup-two-factor?redirect=%2Frepositories');
    await waitFor(() => expect(history.location.pathname).toBe('/repositories'));
  });

  it('never redirects back to a limited page', () => {
    expect(safeRedirect('/setup-two-factor?redirect=%2F')).toBe('/');
    expect(safeRedirect('/change-password')).toBe('/');
    expect(safeRedirect('/repositories?type=proxy')).toBe('/repositories?type=proxy');
  });
});

describe('turning off another user’s two-factor sign-in', () => {
  it('shows who has it on and lets a users administrator turn it off', async () => {
    const user = userEvent.setup();
    renderApp('/access');
    const table = await screen.findByRole('table', { name: 'Members' });
    expect(within(table).getByRole('columnheader', { name: 'Two-factor' })).toBeInTheDocument();
    const row = (await within(table).findByRole('button', { name: 'Open Malika Nazarova' })).closest('tr')!;
    expect(within(row).getByText('On')).toBeInTheDocument();
    const sso = within(table).getByRole('button', { name: 'Open Jasur Karimov' }).closest('tr')!;
    expect(within(sso).getByText('Identity provider')).toBeInTheDocument();

    await user.click(within(row).getByRole('button', { name: 'Open Malika Nazarova' }));
    const drawer = await screen.findByRole('dialog', { name: 'Malika Nazarova' });
    await user.click(within(drawer).getByRole('button', { name: 'Turn off two-factor' }));
    const confirm = await screen.findByRole('alertdialog', { name: 'Turn off two-factor sign-in for Malika Nazarova?' });
    expect(confirm).toHaveTextContent('signed out everywhere');
    expect(confirm).toHaveTextContent('Their access tokens keep working.');
    await user.click(within(confirm).getByRole('button', { name: 'Turn off two-factor' }));
    expect(await within(drawer).findByText('Two-factor sign-in turned off. They were signed out everywhere.')).toBeInTheDocument();
    expect(accessState.users.find((u) => u.id === 'u_03')?.mfa_enabled).toBe(false);
    expect(accessState.audit.some((e) => e.action === 'mfa.reset' && e.target === 'user:m.nazarova')).toBe(true);
    await waitFor(() => expect(within(drawer).queryByRole('button', { name: 'Turn off two-factor' })).not.toBeInTheDocument());
  });

  it('is offered only for users with it on, and only to a users administrator', async () => {
    renderApp('/access?user=u_09');
    const drawer = await screen.findByRole('dialog', { name: 'Bekzod Yusupov' });
    expect(within(drawer).getByRole('button', { name: 'Reset password' })).toBeInTheDocument();
    expect(within(drawer).queryByRole('button', { name: 'Turn off two-factor' })).not.toBeInTheDocument();
  });

  it('is not offered without system:users:admin', async () => {
    server.use(http.get('*/api/v1/auth/session', () => HttpResponse.json({ ...session, privileges: ['system:users:write', 'system:users:read'] })));
    renderApp('/access?user=u_03');
    const drawer = await screen.findByRole('dialog', { name: 'Malika Nazarova' });
    expect(within(drawer).getByRole('button', { name: 'Edit' })).toBeInTheDocument();
    expect(within(drawer).queryByRole('button', { name: 'Turn off two-factor' })).not.toBeInTheDocument();
  });
});
