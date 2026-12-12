import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, describe, expect, it } from 'vitest';
import { server } from '../mocks/node';
import { choose } from './choose';
import { renderApp } from './render';

function capture(method: string, path: RegExp) {
  const bodies: { path: string; body: unknown }[] = [];
  server.events.on('request:start', async ({ request }) => {
    const p = new URL(request.url).pathname;
    if (request.method === method && path.test(p)) {
      const text = await request.clone().text();
      bodies.push({ path: p, body: text ? JSON.parse(text) : null });
    }
  });
  return bodies;
}

afterEach(() => server.events.removeAllListeners());

describe('Projects', () => {
  it('lists the projects with their repositories, storage and members', async () => {
    renderApp('/projects');
    expect(await screen.findByRole('heading', { level: 1, name: 'Projects' })).toBeInTheDocument();
    const table = await screen.findByRole('table', { name: 'Projects' });
    const row = (await within(table).findByText('payments')).closest('tr')!;
    expect(within(row).getByText('maven-releases')).toBeInTheDocument();
    expect(within(row).getByText('2 repositories')).toBeInTheDocument();
    expect(within(row).getByRole('meter', { name: 'payments storage' })).toHaveAttribute('aria-valuenow', '62');
    expect(within(row).getByText('3')).toBeInTheDocument();
  });

  it('creates a project with patterns and a quota', async () => {
    const posts = capture('POST', /\/api\/v1\/projects$/);
    const user = userEvent.setup({ delay: null });
    renderApp('/projects');
    await user.click(await screen.findByRole('button', { name: 'New project' }));
    const dialog = await screen.findByRole('dialog', { name: 'New project' });
    await user.click(within(dialog).getByRole('button', { name: 'Create project' }));
    expect(within(dialog).getByText('2 to 40 lower-case letters, digits and dashes')).toBeInTheDocument();
    await user.type(within(dialog).getByLabelText('Name'), 'data');
    await user.type(within(dialog).getByLabelText('Repositories'), 'dwh-*{Enter}');
    await user.type(within(dialog).getByLabelText(/^Storage quota/), '100');
    await user.click(within(dialog).getByRole('button', { name: 'Create project' }));
    await waitFor(() => expect(screen.queryByRole('dialog', { name: 'New project' })).not.toBeInTheDocument());
    expect(posts[0]?.body).toEqual({ name: 'data', description: '', repositories: ['dwh-*'], quota_bytes: 100 * 1024 ** 3 });
    expect(await within(await screen.findByRole('table', { name: 'Projects' })).findByText('data')).toBeInTheDocument();
  });

  it('manages the members of a project', async () => {
    const puts = capture('PUT', /\/members\//);
    const user = userEvent.setup({ delay: null });
    renderApp('/projects');
    await user.click(await screen.findByRole('button', { name: 'Members of payments' }));
    const dialog = await screen.findByRole('dialog', { name: 'Members of payments' });
    const list = await within(dialog).findByRole('list', { name: 'Members' });
    expect(await within(list).findByText('j.karimov')).toBeInTheDocument();
    await choose(user, within(dialog).getByLabelText('Role of s.aliyev'), 'developer');
    await waitFor(() => expect(puts).toHaveLength(1));
    expect(puts[0]).toEqual({ path: '/api/v1/projects/payments/members/s.aliyev', body: { role: 'developer' } });

    await user.type(within(dialog).getByLabelText('Username'), 'nobody');
    await user.click(within(dialog).getByRole('button', { name: 'Add member' }));
    expect(await within(dialog).findByText('There is no user with this username.')).toBeInTheDocument();
    await user.clear(within(dialog).getByLabelText('Username'));
    await user.type(within(dialog).getByLabelText('Username'), 'argo-cd');
    await choose(user, within(dialog).getByLabelText('Role'), 'viewer');
    await user.click(within(dialog).getByRole('button', { name: 'Add member' }));
    expect(await within(list).findByText('argo-cd')).toBeInTheDocument();
    expect(puts.at(-1)).toEqual({ path: '/api/v1/projects/payments/members/argo-cd', body: { role: 'viewer' } });
  });
});
