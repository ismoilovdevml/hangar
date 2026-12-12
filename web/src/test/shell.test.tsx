import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { describe, expect, it } from 'vitest';
import * as data from '../mocks/data';
import { server } from '../mocks/node';
import { renderApp } from './render';

describe('app shell', () => {
  it('renders sidebar, top bar and system status', async () => {
    renderApp('/');
    const nav = await screen.findByRole('navigation', { name: 'Primary' });
    for (const label of ['Overview', 'Packages', 'Search', 'Repositories', 'Blob stores', 'Cleanup policies', 'Vulnerabilities', 'Access', 'Scheduled tasks', 'System']) {
      expect(within(nav).getByRole('link', { name: label })).toBeInTheDocument();
    }
    const crumbs = screen.getByRole('navigation', { name: 'Breadcrumb' });
    expect(await within(crumbs).findByText('acme-platform')).toBeInTheDocument();
    expect(within(crumbs).getByText('Overview')).toHaveAttribute('aria-current', 'page');
    // The mock cluster has a degraded and a silent node: the sidebar card says
    // what System status says, with the version, on the Overview too (once:
    // the Overview's header has neither a status nor a search button).
    const card = (await within(nav).findByText('1 check needs attention')).closest('a')!;
    expect(card).toHaveAttribute('href', '/system');
    expect(card).toHaveClass('system-card--warn');
    expect(within(card).getByText(/· v1\.0\.0$/)).toBeInTheDocument();
    expect(screen.getAllByText('1 check needs attention')).toHaveLength(1);
    expect(screen.queryByText('All systems normal')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /Search packages, digests, CVEs/ })).not.toBeInTheDocument();
  });

  it('lists the To do items in the bell', async () => {
    const user = userEvent.setup();
    renderApp('/');
    const todo = await screen.findByRole('region', { name: 'To do' });
    const titles = (root: HTMLElement) => [...root.querySelectorAll('.todo__item-title')].map((e) => e.textContent);
    await waitFor(() => expect(titles(todo)).toContain('Node hangar-3 is not responding'));
    const bell = await screen.findByRole('button', { name: /^Notifications, \d+ waiting$/ });
    await user.click(bell);
    const panel = screen.getByRole('region', { name: 'Notifications' });
    const panelTitles = [...panel.querySelectorAll('.notify-item__title')].map((e) => e.textContent);
    expect([...panelTitles].sort()).toEqual([...titles(todo)].sort());
    expect(within(panel).getByRole('region', { name: 'Needs attention' })).toBeInTheDocument();
    expect(within(panel).getByText(/needs? attention$/)).toBeInTheDocument();
  });

  it('is grey, not green, while the status loads', async () => {
    server.use(http.get('*/api/v1/system/status', () => new Promise<never>(() => {})));
    renderApp('/');
    const nav = await screen.findByRole('navigation', { name: 'Primary' });
    expect((await within(nav).findByText('Checking status…')).closest('a')).toHaveClass('system-card--neutral');
  });

  it('keeps the search button and status card on other pages, and shows a degraded system', async () => {
    server.use(
      http.get('*/api/v1/system/status', () =>
        HttpResponse.json({ ...data.systemStatus, state: 'degraded', message: 'Upstream proxies degraded', nodes_up: 2 }),
      ),
    );
    renderApp('/repositories');
    expect(await screen.findByRole('button', { name: /Search packages, digests, CVEs/ })).toBeInTheDocument();
    const nav = screen.getByRole('navigation', { name: 'Primary' });
    const card = (await within(nav).findByText('Upstream proxies degraded')).closest('a')!;
    expect(card).toHaveAttribute('href', '/system');
    expect(card).toHaveClass('system-card--warn');
    expect(within(card).getByText('2 of 3 nodes · v1.0.0')).toBeInTheDocument();
  });

  it('says when the system status cannot be read', async () => {
    server.use(http.get('*/api/v1/system/status', () => HttpResponse.json({ code: 'internal', message: 'boom' }, { status: 500 })));
    renderApp('/');
    const nav = await screen.findByRole('navigation', { name: 'Primary' });
    expect((await within(nav).findByText('Status unavailable', {}, { timeout: 4000 })).closest('a')).toHaveAttribute('href', '/system');
  });

  it('keeps the sidebar free of an instance badge; the breadcrumb names the instance', async () => {
    server.use(
      http.get('*/api/v1/auth/session', () =>
        HttpResponse.json({ ...data.session, organization: { slug: 'hangar', name: 'hangar', environment: '', region: '' } }),
      ),
    );
    renderApp('/');
    const nav = await screen.findByRole('navigation', { name: 'Primary' });
    expect(within(nav).queryByText('acme-platform')).not.toBeInTheDocument();
    expect(nav.querySelector('.instance-badge')).toBeNull();
    expect(await within(screen.getByRole('navigation', { name: 'Breadcrumb' })).findByText('Hangar')).toBeInTheDocument();
  });

  it('marks only the current section as active and follows navigation', async () => {
    const user = userEvent.setup();
    renderApp('/');
    const nav = await screen.findByRole('navigation', { name: 'Primary' });
    const overview = within(nav).getByRole('link', { name: 'Overview' });
    await waitFor(() => expect(overview).toHaveAttribute('aria-current', 'page'));
    const navLinks = within(nav).getAllByRole('listitem').map((li) => within(li).getByRole('link'));
    expect(navLinks.filter((a) => a.getAttribute('aria-current') === 'page')).toEqual([overview]);

    await user.click(within(nav).getByRole('link', { name: 'Blob stores' }));
    expect(await screen.findByRole('heading', { level: 1, name: 'Blob stores' })).toBeInTheDocument();
    expect(within(nav).getByRole('link', { name: 'Blob stores' })).toHaveAttribute('aria-current', 'page');
    expect(overview).not.toHaveAttribute('aria-current');
  });

  it('keeps the working pages in the sidebar; My account is in the account menu', async () => {
    renderApp('/');
    const nav = await screen.findByRole('navigation', { name: 'Primary' });
    for (const label of ['System', 'Audit log', 'Authentication', 'Proxies']) {
      expect(within(nav).getByRole('link', { name: label })).toBeInTheDocument();
    }
    expect(within(nav).getByRole('heading', { name: 'Settings' })).toBeInTheDocument();
    for (const gone of ['My account', 'Settings', 'Cluster', 'System status', 'System logs']) {
      expect(within(nav).queryByRole('link', { name: gone })).not.toBeInTheDocument();
    }
  });

  it('lights up System on every System tab', async () => {
    renderApp('/system/logs');
    const nav = await screen.findByRole('navigation', { name: 'Primary' });
    await waitFor(() => expect(within(nav).getByRole('link', { name: 'System' })).toHaveAttribute('aria-current', 'page'));
  });

  it('keeps Repositories active on the create-repository page', async () => {
    renderApp('/repositories/new');
    const nav = await screen.findByRole('navigation', { name: 'Primary' });
    await waitFor(() => expect(within(nav).getByRole('link', { name: 'Repositories' })).toHaveAttribute('aria-current', 'page'));
  });

  it('sends signed-out visitors to the login page', async () => {
    server.use(http.get('*/api/v1/auth/session', () => HttpResponse.json({ code: 'unauthenticated', message: 'no' }, { status: 401 })));
    const { history } = renderApp('/tasks');
    expect(await screen.findByRole('heading', { name: 'Welcome back' })).toBeInTheDocument();
    expect(history.location.pathname).toBe('/login');
  });
});

describe('versions', () => {
  it('shows a server version that already starts with v once, everywhere', async () => {
    server.use(http.get('*/api/v1/system/status', () => HttpResponse.json({ ...data.systemStatus, version: 'v0.1.6' })));
    renderApp('/system/about');
    const nav = await screen.findByRole('navigation', { name: 'Primary' });
    expect(await within(nav).findByText(/nodes · v0\.1\.6$/)).toBeInTheDocument();
    const status = await screen.findByRole('region', { name: 'System status' });
    expect(await within(status).findByText('v0.1.6')).toBeInTheDocument();
    expect(document.body.textContent).not.toContain('vv0.1.6');
  });

  it('adds the v only where it is missing', async () => {
    const { versionText } = await import('../lib/format');
    expect(versionText('0.1.6')).toBe('v0.1.6');
    expect(versionText('v0.1.6')).toBe('v0.1.6');
    expect(versionText('V0.1.6')).toBe('v0.1.6');
    expect(versionText('dev')).toBe('dev');
    expect(versionText(' v1.0.0-rc.1 ')).toBe('v1.0.0-rc.1');
  });
});

describe('avatars', () => {
  it('tells prefixed usernames apart', async () => {
    const { initials } = await import('../lib/format');
    expect(['qa-bob', 'qa-help', 'qa-lead'].map(initials)).toEqual(['QB', 'QH', 'QL']);
    expect(initials('Dilshod Ismoilov')).toBe('DI');
    expect(initials('d.ismoilov@acme.example')).toBe('DI');
    expect(initials('admin')).toBe('AD');
  });
});

