import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
import { session } from '../mocks/data';
import { opsMockState } from '../mocks/ops';
import { server } from '../mocks/node';
import { renderApp } from './render';

const card = (name: RegExp) => screen.getByRole('link', { name });

const noRepositories = () =>
  server.use(http.get('*/api/v1/repositories', () => HttpResponse.json({ items: [], next_cursor: null, counts: { all: 0, hosted: 0, proxy: 0, group: 0 } })));

describe('first run', () => {
  it('leads an empty server with creating the first repository, above the To do reminders', async () => {
    noRepositories();
    renderApp('/');
    const onboard = await screen.findByRole('region', { name: 'Create your first repository' });
    expect(within(onboard).getByRole('link', { name: 'Create a hosted repository' })).toHaveAttribute('href', '/repositories/new?type=hosted');
    expect(within(onboard).getByRole('link', { name: 'Create a proxy repository' })).toHaveAttribute('href', '/repositories/new?type=proxy');
    expect(within(onboard).getByRole('link', { name: /Client setup guides/ })).toHaveAttribute('href', expect.stringMatching(/\/docs\/guides$/));
    const todo = screen.getByRole('region', { name: 'To do' });
    expect(onboard.compareDocumentPosition(todo) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it('points a reader without repositories at an administrator, without create links', async () => {
    noRepositories();
    server.use(http.get('*/api/v1/auth/session', () => HttpResponse.json({ ...session, privileges: ['repo:*:read'] }, { headers: { 'X-CSRF-Token': 'mock-csrf-0' } })));
    renderApp('/');
    const onboard = await screen.findByRole('region', { name: 'No repositories yet' });
    expect(within(onboard).queryByRole('link', { name: /Create a/ })).not.toBeInTheDocument();
    expect(within(onboard).getByRole('link', { name: /Client setup guides/ })).toBeInTheDocument();
  });

  it('is gone once there is a repository', async () => {
    renderApp('/');
    await screen.findByRole('region', { name: 'To do' });
    await screen.findByRole('region', { name: 'Most downloaded' });
    expect(screen.queryByRole('region', { name: 'Create your first repository' })).not.toBeInTheDocument();
  });
});

describe('overview', () => {
  afterEach(() => window.localStorage.clear());
  it('summarises the day from the metrics API', async () => {
    renderApp('/');
    const today = await screen.findByRole('region', { name: /^Today · / });
    expect(await within(today).findByText(/packages cached/)).toHaveTextContent(
      '18.4M requests, 1,120 packages cached, 186 published, 4 pushes rejected.',
    );
    expect(within(today).getByRole('img', { name: /^Requests per hour, busiest around \d\d:\d\d with / })).toBeInTheDocument();
    expect(within(today).getByRole('table', { name: 'Requests per hour' })).toBeInTheDocument();
    expect(within(today).getByRole('radio', { name: 'Today' })).toHaveAttribute('aria-checked', 'true');

    const outcomes = screen.getByRole('region', { name: 'Request outcomes' });
    // Authentication challenges count on neither side of the rate, and the note says so.
    expect(within(outcomes).getByRole('img', { name: '98.3 percent of requests succeeded' })).toBeInTheDocument();
    const note = within(outcomes).getByText(/^p95/);
    expect(note).toHaveTextContent('p95 41 ms · 173K denied · 38.6K server errors');
    expect(note).toHaveAttribute('title', '5.5M auth challenges not counted: clients ask without credentials first and retry with them');

    const storage = card(/^Storage/);
    expect(storage).toHaveAttribute('href', '/blob-stores');
    // The blob stores' total (see mocks/consistency.test.ts); fs-local has no quota, so there is no share of one.
    expect(within(storage).getByText('6.14 TiB')).toBeInTheDocument();
    expect(within(storage).getByText('Docker 56% · 21 formats · no quota on fs-local')).toBeInTheDocument();

    const security = card(/^Security(?! posture)/);
    expect(security).toHaveAttribute('href', '/vulnerabilities');
    // The one open critical finding the Vulnerabilities page lists, in the package it quarantined.
    expect(within(security).getByText('1 critical')).toBeInTheDocument();
    expect(within(security).getByText('In 1 package · 1 quarantined')).toBeInTheDocument();

    // The worst upstream comes first.
    const upstream = await waitFor(() => card(/^Upstream/));
    expect(upstream).toHaveAttribute('href', '/repositories?type=proxy');
    expect(within(upstream).getByText('ghcr.io')).toBeInTheDocument();
    expect(within(upstream).getByText('authentication failed (401) · cache hit 94% · 2 of 4 healthy · 1 not used yet')).toBeInTheDocument();
  });

  it('lists what needs attention, most urgent first, linking to where it is fixed', async () => {
    renderApp('/');
    const todo = await screen.findByRole('region', { name: 'To do' });
    const items = await within(todo).findAllByRole('link');
    expect(items.map((a) => a.querySelector('.todo__item-title')?.textContent)).toEqual([
      'ghcr-proxy: authentication failed (401)',
      '4 pushes rejected',
      'Review 1 critical vulnerability',
      // A promotion to docker-prod someone else asked for waits for a second person.
      'A promotion waits for your approval',
      // From the system health: the mock cluster has a silent node.
      'Node hangar-3 is not responding',
      'Renew the laptop CLI token',
      // fs-local has no quota, as the Blob stores page shows.
      'Set a storage quota',
    ]);
    expect(items.map((a) => a.getAttribute('href'))).toEqual([
      '/repositories/ghcr-proxy/settings',
      '/audit?action=component.publish',
      '/vulnerabilities',
      '/promotions',
      '/system/status',
      '/account#my-tokens-title',
      '/blob-stores/fs-local',
    ]);
    expect(todo.querySelector('.todo__count')).toHaveTextContent('7 items');
    expect(todo).toHaveTextContent('Blob store fs-local has no quota');
    // The backup task is scheduled: no reminder for that.
    expect(todo).not.toHaveTextContent(/backup/i);
  });

  it('points at the backup guide when the server has no backup task, until dismissed', async () => {
    server.use(http.get('*/api/v1/tasks', () => HttpResponse.json({ items: opsMockState.tasks.filter((t) => t.type !== 'db_backup'), running: [] })));
    const user = userEvent.setup();
    const first = renderApp('/');
    const todo = await screen.findByRole('region', { name: 'To do' });
    const reminder = (await within(todo).findByText('Back up the database')).closest('a')!;
    expect(reminder).toHaveAttribute('href', expect.stringContaining('docs/deploy/backup-restore.md'));
    expect(reminder).toHaveAttribute('target', '_blank');
    expect(within(todo).queryByText('Schedule a database backup')).not.toBeInTheDocument();

    await user.click(within(todo).getByRole('button', { name: 'Dismiss: Back up the database' }));
    expect(within(todo).queryByText('Back up the database')).not.toBeInTheDocument();

    // Remembered in this browser.
    first.unmount();
    renderApp('/');
    const again = await screen.findByRole('region', { name: 'To do' });
    await within(again).findByText('ghcr-proxy: authentication failed (401)');
    expect(within(again).queryByText('Back up the database')).not.toBeInTheDocument();

    // And can be brought back.
    await user.click(within(again).getByRole('button', { name: 'Show 1 hidden reminder' }));
    expect(await within(again).findByText('Back up the database')).toBeInTheDocument();
    expect(within(again).queryByRole('button', { name: /hidden reminder/ })).not.toBeInTheDocument();
    // Dismissing offers an Undo.
    await user.click(within(again).getByRole('button', { name: 'Dismiss: Back up the database' }));
    const note = await screen.findByText('Reminder hidden in this browser.');
    // Announced through the shell's live region, which was there before it.
    expect(note.closest('[role="status"]')).toHaveAttribute('aria-live', 'polite');
    expect(note.closest('.toast')).not.toHaveAttribute('role');
    await user.click(screen.getByRole('button', { name: 'Undo' }));
    expect(await within(again).findByText('Back up the database')).toBeInTheDocument();
    window.localStorage.removeItem('hangar.dismissed');
  });

  it('shows the most downloaded packages and fits the overview on one screen', async () => {
    renderApp('/');
    const top = await screen.findByRole('region', { name: 'Most downloaded' });
    const chips = await within(top).findAllByRole('link');
    // The Maven group and the npm scope stay in the name and the link.
    expect(chips[0]).toHaveTextContent('org.apache.logging.log4j:log4j-core84K downloads');
    expect(chips[0]).toHaveAttribute('href', '/browse?repo=maven-central&ns=org.apache.logging.log4j&name=log4j-core&version=2.24.1');
    const uiKit = chips.find((a) => a.textContent?.startsWith('@acme/ui-kit'));
    expect(uiKit).toHaveAttribute('href', '/browse?repo=npm-internal&ns=%40acme&name=ui-kit&version=5.3.1');
    expect(chips.length).toBeLessThanOrEqual(6);

    // Recent publications are on the Packages page; the overview stays one screen.
    expect(screen.queryByRole('table', { name: 'Recently published packages' })).not.toBeInTheDocument();
  });

  it('names the repository when the same package is popular in several', async () => {
    const hit = (component_id: string, name: string, repository: string, downloads: number) => ({
      component_id,
      name,
      coordinates: name,
      repository,
      format: 'helm',
      version: '1.0.0',
      downloads,
    });
    server.use(
      http.get('*/api/v1/search', () =>
        HttpResponse.json({
          items: [hit('c1', 'qachart', 'helm-a', 9), hit('c2', 'qachart', 'helm-b', 7), hit('c3', 'alpine', 'docker-hub', 5)],
          total: 3,
          next_cursor: null,
        }),
      ),
    );
    renderApp('/');
    const top = await screen.findByRole('region', { name: 'Most downloaded' });
    const chips = await within(top).findAllByRole('link');
    expect(chips.map((a) => a.textContent)).toEqual([' in helm-a9 downloads', ' in helm-b7 downloads', '5 downloads'].map((t, i) => `${i < 2 ? 'qachart' : 'alpine'}${t}`));
    expect(chips[0]).toHaveAttribute('title', 'qachart in helm-a');
  });

  it('searches from the box and offers qualifier examples', async () => {
    const user = userEvent.setup();
    const { history } = renderApp('/');
    const hero = await screen.findByRole('region', { name: 'What do you need today?' });
    expect(await within(hero).findByRole('link', { name: 'format:docker' })).toHaveAttribute('href', '/search?q=format%3Adocker');
    await user.type(within(hero).getByRole('searchbox', { name: 'Search packages' }), 'serilog{Enter}');
    await waitFor(() => expect(history.location.pathname).toBe('/search'));
    expect(history.location.search).toBe('?q=serilog');
  });

  it('offers quick actions that lead somewhere real', async () => {
    const user = userEvent.setup();
    renderApp('/');
    const actions = await screen.findByRole('list', { name: 'Quick actions' });
    expect(within(actions).getByRole('link', { name: /Create a token/ })).toHaveAttribute('href', '/account#my-tokens-title');
    expect(within(actions).getByRole('link', { name: /New repository/ })).toHaveAttribute('href', '/repositories/new');
    expect(within(actions).getByRole('link', { name: /Browse packages/ })).toHaveAttribute('href', '/browse');

    await user.click(within(actions).getByRole('button', { name: /Connect a client/ }));
    const dialog = await screen.findByRole('dialog', { name: 'Connect a client' });
    expect(await within(dialog).findByText("echo '<token>' | docker login cr.acme.io -u d.ismoilov --password-stdin")).toBeInTheDocument();
    await user.click(within(dialog).getByRole('radio', { name: 'npm' }));
    expect(within(dialog).getByText('registry=https://pkg.acme.io/repository/npm-all/')).toBeInTheDocument();
    await user.keyboard('{Escape}');
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(within(actions).getByRole('button', { name: /Connect a client/ })).toHaveFocus();
  });

  it('keeps the selected range in the URL', async () => {
    const user = userEvent.setup();
    const { history } = renderApp('/');
    const group = await screen.findByRole('radiogroup', { name: 'Time range' });
    await user.click(within(group).getByRole('radio', { name: '7d' }));
    await waitFor(() => expect(history.location.search).toContain('range=7d'));
    const range = await screen.findByRole('region', { name: 'Last 7 days' });
    expect(await within(range).findByText(/packages cached/)).toHaveTextContent(
      '121M requests, 7,400 packages cached, 1,310 published, 9 pushes rejected.',
    );
    expect(within(range).getByRole('img', { name: /^Requests per 6 hours/ })).toBeInTheDocument();
    // The to-do list counts rejected pushes over the same range.
    expect(await within(screen.getByRole('region', { name: 'To do' })).findByText('9 pushes rejected')).toBeInTheDocument();
  });
});
