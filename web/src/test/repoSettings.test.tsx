import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeAll, describe, expect, it } from 'vitest';
import type { RepositoryInput } from '../api/types';
import { session } from '../mocks/data';
import { mockState } from '../mocks/handlers';
import { server } from '../mocks/node';
import { renderApp } from './render';

function capturePuts() {
  const puts: RepositoryInput[] = [];
  server.events.on('request:start', async ({ request }) => {
    if (request.method === 'PUT') puts.push((await request.clone().json()) as RepositoryInput);
  });
  return puts;
}

afterEach(() => server.events.removeAllListeners());

// These tests type a lot; without a delay between keystrokes they stay
// fast on a loaded machine (the timeouts are in src/test/setup.ts).
const setupUser = () => userEvent.setup({ delay: null });

const repo = (name: string) => mockState.repositories.find((r) => r.name === name)!;

// The two pages are lazy routes. The first test to open them would also pay
// for compiling them cold, which on a loaded machine outlasts the wait for
// their first element; compile them here, under the hook's own budget.
beforeAll(async () => {
  await Promise.all([import('../pages/repositories/RepositoriesPage'), import('../pages/repositories/settings/RepoSettingsPage')]);
}, 60_000);

describe('repository settings', () => {
  it('opens from the repository list', async () => {
    const user = setupUser();
    const { history } = renderApp('/repositories?q=npmjs');
    await user.click(await screen.findByRole('link', { name: 'npmjs-proxy' }));
    // The form appears once the route has changed and the repository has loaded.
    expect(await screen.findByRole('form', { name: 'Settings of npmjs-proxy' })).toBeInTheDocument();
    expect(history.location.pathname).toBe('/repositories/npmjs-proxy/settings');
    expect(await screen.findByRole('link', { name: 'Browse packages' })).toHaveAttribute('href', '/browse?repo=npmjs-proxy');
  });

  it('invalidates the cache of a proxy and scans a repository', async () => {
    const user = setupUser();
    renderApp('/repositories/npmjs-proxy/settings');
    await screen.findByRole('form', { name: 'Settings of npmjs-proxy' });
    await user.click(await screen.findByRole('button', { name: 'Invalidate cache' }));
    const dialog = await screen.findByRole('alertdialog', { name: 'Invalidate the cache of npmjs-proxy?' });
    await user.click(within(dialog).getByRole('button', { name: 'Invalidate cache' }));
    expect(await screen.findByText(/3 remembered “not found” answers and 0 rate-limit holds dropped/)).toBeInTheDocument();

    await user.click(await screen.findByRole('button', { name: 'Scan now' }));
    expect(await screen.findByText('Scan queued for 12 package versions.')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Open vulnerabilities' })).toHaveAttribute('href', '/vulnerabilities?repo=npmjs-proxy&tab=all');
  });

  it('offers no cache invalidation on hosted repositories and no scan where nothing is scanned', async () => {
    renderApp('/repositories/docker-prod/settings');
    await screen.findByRole('form', { name: 'Settings of docker-prod' });
    await screen.findByRole('button', { name: 'Take offline' });
    expect(screen.queryByRole('button', { name: 'Invalidate cache' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Scan now' })).not.toBeInTheDocument();
  });

  it('edits with the New repository form, pre-filled, and saves only what changed', async () => {
    const puts = capturePuts();
    const user = setupUser();
    renderApp('/repositories/npmjs-proxy/settings');
    const form = await screen.findByRole('form', { name: 'Settings of npmjs-proxy' });
    // Name and blob store are shown, not editable.
    expect(within(form).queryByRole('textbox', { name: 'Name' })).not.toBeInTheDocument();
    expect(within(form).getByText('Cannot be changed after creation')).toBeInTheDocument();
    expect(within(form).getByLabelText('Remote URL')).toHaveValue('https://registry.npmjs.org');
    expect(within(form).getByLabelText('Metadata cached for')).toHaveValue('30m');
    const save = screen.getByRole('button', { name: 'Save changes' });
    expect(save).toBeDisabled();

    await user.clear(within(form).getByLabelText('Metadata cached for'));
    await user.type(within(form).getByLabelText('Metadata cached for'), '45m');
    await user.type(within(form).getByLabelText(/Description/), 'Cached npmjs.org');
    expect(save).toBeEnabled();
    await user.click(save);

    expect(await screen.findByRole('button', { name: 'Saved' })).toBeDisabled();
    // The request listener reads the body asynchronously.
    await waitFor(() => expect(puts).toHaveLength(1));
    expect(puts[0]).toMatchObject({ name: 'npmjs-proxy', format: 'npm', type: 'proxy', blob_store: 's3-eu-primary', description: 'Cached npmjs.org', online: true });
    expect(puts[0]!.config.proxy).toMatchObject({ remote_url: 'https://registry.npmjs.org', metadata_ttl: '45m', negative_cache_ttl: '10m' });
    expect(repo('npmjs-proxy').config.proxy?.metadata_ttl).toBe('45m');
  });

  it('puts a refused remote URL under the field, in words', async () => {
    server.use(
      http.put('*/api/v1/repositories/npmjs-proxy', () =>
        HttpResponse.json(
          {
            code: 'invalid_argument',
            message: 'repository "npmjs-proxy": remote url http://169.254.169.254/latest: address 169.254.169.254: blocked by outbound address policy',
          },
          { status: 400 },
        ),
      ),
    );
    const user = userEvent.setup();
    renderApp('/repositories/npmjs-proxy/settings');
    const form = await screen.findByRole('form', { name: 'Settings of npmjs-proxy' });
    const url = within(form).getByLabelText('Remote URL');
    await user.clear(url);
    await user.type(url, 'http://169.254.169.254/latest');
    await user.click(screen.getByRole('button', { name: 'Save changes' }));
    await waitFor(() => expect(url).toHaveAttribute('aria-invalid', 'true'));
    expect(url).toHaveAccessibleDescription(/169\.254\.169\.254 is blocked by the outbound address policy/);
    await waitFor(() => expect(url).toHaveFocus());
    expect(screen.getByText('The server refused a setting: see the highlighted field.')).toBeInTheDocument();
    expect(document.body).not.toHaveTextContent('invalid argument');
  });

  it('shows the YAML and copyable client configuration for the repository', async () => {
    renderApp('/repositories/npm-internal/settings');
    await screen.findByRole('form', { name: 'Settings of npm-internal' });
    const setup = screen.getByRole('button', { name: 'Copy npm set-up commands' }).parentElement!;
    expect(setup).toHaveTextContent('registry=https://pkg.acme.io/repository/npm-internal/');
    const publish = screen.getByRole('button', { name: 'Copy npm publish commands' }).parentElement!;
    expect(publish).toHaveTextContent('npm publish --registry https://pkg.acme.io/repository/npm-internal/');
    expect(screen.getByRole('button', { name: 'Copy repository configuration as YAML' }).parentElement).toHaveTextContent('name: npm-internal');
  });

  it('takes a repository offline and back online', async () => {
    const puts = capturePuts();
    const user = setupUser();
    renderApp('/repositories/docker-prod/settings');
    await user.click(await screen.findByRole('button', { name: 'Take offline' }));
    expect(await screen.findByRole('button', { name: 'Bring online' })).toHaveAttribute('aria-pressed', 'true');
    expect(screen.getByText('Offline')).toBeInTheDocument();
    expect(repo('docker-prod').online).toBe(false);
    await waitFor(() => expect(puts).toHaveLength(1));
    expect(puts[0]).toMatchObject({ online: false, config: { hosted: { write_policy: 'allow' } } });
    await user.click(screen.getByRole('button', { name: 'Bring online' }));
    await waitFor(() => expect(repo('docker-prod').online).toBe(true));
  });

  it('deletes only after the name is typed', async () => {
    const user = setupUser();
    const { history } = renderApp('/repositories/npm-sandbox/settings');
    await user.click(await screen.findByRole('button', { name: 'Delete npm-sandbox' }));
    const dialog = screen.getByRole('alertdialog', { name: 'Delete npm-sandbox?' });
    const confirm = within(dialog).getByRole('button', { name: 'Delete repository' });
    expect(confirm).toBeDisabled();
    await user.type(within(dialog).getByLabelText(/to confirm/), 'npm-sandbo');
    expect(confirm).toBeDisabled();
    await user.type(within(dialog).getByLabelText(/to confirm/), 'xx');
    expect(confirm).toBeDisabled();
    await user.clear(within(dialog).getByLabelText(/to confirm/));
    await user.type(within(dialog).getByLabelText(/to confirm/), 'npm-sandbox');
    await user.click(confirm);
    await waitFor(() => expect(history.location.pathname).toBe('/repositories'));
    expect(mockState.repositories.some((r) => r.name === 'npm-sandbox')).toBe(false);
    expect(await screen.findByText('Deleted npm-sandbox.')).toBeInTheDocument();
  });

  it('says a group delete leaves the members and their packages alone', async () => {
    renderApp('/repositories/npm-all/settings');
    const zone = await screen.findByRole('region', { name: 'Delete repository' });
    expect(zone).toHaveTextContent('Removes only the group and its URL. Its members (npm-internal, npmjs-proxy) and their packages are not touched.');
    expect(zone).not.toHaveTextContent(/package versions/);
  });

  it('asks before leaving with unsaved changes, and keeps them on Stay', async () => {
    const user = setupUser();
    const { history } = renderApp('/repositories/npmjs-proxy/settings');
    const form = await screen.findByRole('form', { name: 'Settings of npmjs-proxy' });
    await user.type(within(form).getByLabelText(/Description/), 'not saved yet');
    await user.click(screen.getAllByRole('link', { name: 'Repositories' })[0]!);
    const ask = await screen.findByRole('alertdialog', { name: 'Leave without saving?' });
    await user.click(within(ask).getByRole('button', { name: 'Stay' }));
    expect(history.location.pathname).toBe('/repositories/npmjs-proxy/settings');
    expect(within(form).getByLabelText(/Description/)).toHaveValue('not saved yet');

    await user.click(screen.getAllByRole('link', { name: 'Repositories' })[0]!);
    await user.click(within(await screen.findByRole('alertdialog', { name: 'Leave without saving?' })).getByRole('button', { name: 'Leave' }));
    await waitFor(() => expect(history.location.pathname).toBe('/repositories'));
  });

  it('leaves without asking when nothing changed', async () => {
    const user = setupUser();
    const { history } = renderApp('/repositories/npmjs-proxy/settings');
    await screen.findByRole('form', { name: 'Settings of npmjs-proxy' });
    await user.click(screen.getAllByRole('link', { name: 'Repositories' })[0]!);
    await waitFor(() => expect(history.location.pathname).toBe('/repositories'));
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument();
  });

  it('explains why a group member cannot be deleted', async () => {
    const user = setupUser();
    renderApp('/repositories/npm-internal/settings');
    await user.click(await screen.findByRole('button', { name: 'Delete npm-internal' }));
    const dialog = screen.getByRole('alertdialog');
    await user.type(within(dialog).getByLabelText(/to confirm/), 'npm-internal');
    await user.click(within(dialog).getByRole('button', { name: 'Delete repository' }));
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('is a member of group(s) npm-all');
    expect(mockState.repositories.some((r) => r.name === 'npm-internal')).toBe(true);
  });

  it('is read-only without admin rights on the repository', async () => {
    server.use(http.get('*/api/v1/auth/session', () => HttpResponse.json({ ...session, privileges: ['repo:*:read', 'repo:*:write'] })));
    renderApp('/repositories/docker-prod/settings');
    expect(await screen.findByText(/Changing them needs admin rights/)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Save changes' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Take offline' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Delete docker-prod' })).not.toBeInTheDocument();
    expect(screen.queryByRole('region', { name: 'Delete repository' })).not.toBeInTheDocument();
    expect(screen.getByLabelText(/Description/)).toBeDisabled();
  });

  it('says when the repository does not exist', async () => {
    renderApp('/repositories/missing-repo/settings');
    expect(await screen.findByRole('heading', { level: 1, name: 'Repository not found' })).toBeInTheDocument();
    expect(screen.getByText('missing-repo')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Back to repositories' })).toHaveAttribute('href', '/repositories');
  });
});
