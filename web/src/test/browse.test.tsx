import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { describe, expect, it, vi } from 'vitest';
import { catalogState, uiKitInfo } from '../mocks/catalog';
import { session } from '../mocks/data';
import { server } from '../mocks/node';
import { renderApp } from './render';

const search = (h: { location: { search: string } }) => new URLSearchParams(h.location.search);
const tree = () => screen.getByRole('tree', { name: 'Repositories' });
const item = async (name: RegExp | string) => within(await screen.findByRole('tree', { name: 'Repositories' })).findByRole('treeitem', { name });
const activeItem = () => document.getElementById(tree().getAttribute('aria-activedescendant') ?? '');
const activeName = () => activeItem()?.querySelector('.tree-row__name')?.textContent;

describe('package browser: tree', () => {
  it('lists repositories with format and type, and loads a repository’s content when expanded', async () => {
    const user = userEvent.setup();
    const { history } = renderApp('/browse');
    expect(await screen.findByRole('heading', { level: 1, name: 'Packages' })).toBeInTheDocument();
    const npm = await item(/^npm-internal/);
    expect(npm).toHaveTextContent('Hosted');
    expect(npm).toHaveAttribute('aria-expanded', 'false');
    expect(npm).toHaveAttribute('aria-level', '1');
    expect(npm.querySelector('svg.format-icon')).not.toBeNull();

    await user.click(npm);
    await waitFor(() => expect(search(history).get('repo')).toBe('npm-internal'));
    expect(await screen.findByRole('heading', { level: 1, name: 'npm-internal' })).toBeInTheDocument();
    expect(npm).toHaveAttribute('aria-expanded', 'true');
    // npm: scope, then packages, then the package's files.
    const scope = await item(/^@acme/);
    expect(scope).toHaveAttribute('aria-level', '2');
    await user.click(scope);
    await waitFor(() => expect(search(history).get('path')).toBe('@acme/'));
    expect(await screen.findByRole('table', { name: 'Contents of @acme/' })).toBeInTheDocument();
    await user.click(await item(/^ui-kit\s*package/));
    await waitFor(() => expect(search(history).get('name')).toBe('ui-kit'));
    expect(search(history).get('path')).toBe('@acme/ui-kit/');
    expect(await screen.findByRole('heading', { level: 1, name: '@acme/ui-kit' })).toBeInTheDocument();
    // A package opens to its versions, never to the files it is stored in.
    const v = await item(/^5\.3\.1/);
    expect(v).toHaveAttribute('aria-level', '4');
    expect(v).toHaveTextContent('newest');
    expect(within(tree()).queryByRole('treeitem', { name: /\.tgz/ })).toBeNull();
    expect(within(tree()).queryByRole('treeitem', { name: /^meta/ })).toBeNull();
    await user.click(await item(/^5\.3\.0/));
    await waitFor(() => expect(search(history).get('version')).toBe('5.3.0'));
    expect(search(history).get('path')).toBe('@acme/ui-kit/');
    expect(await item(/^5\.3\.0/)).toHaveAttribute('aria-selected', 'true');
    expect(document.querySelector('select')).toBeNull();
  });

  it('is keyboard navigable', async () => {
    const user = userEvent.setup();
    const { history } = renderApp('/browse');
    await item(/^docker-all/);
    tree().focus();
    // Repositories in name order: alpine-proxy, cran-proxy, crates-proxy, docker-all, ...
    expect(activeName()).toBe('alpine-proxy');
    await user.keyboard('{ArrowDown}{ArrowDown}{ArrowDown}');
    expect(activeName()).toBe('docker-all');
    await user.keyboard('{ArrowDown}');
    expect(activeName()).toBe('docker-dev');
    await user.keyboard('{ArrowDown}');
    const prod = activeItem()!;
    expect(activeName()).toBe('docker-prod');
    await user.keyboard('{ArrowRight}');
    await waitFor(() => expect(prod).toHaveAttribute('aria-expanded', 'true'));
    await item(/^payments-api/);
    await user.keyboard('{ArrowRight}');
    expect(activeName()).toBe('auth-gateway');
    await user.keyboard('{ArrowDown}');
    expect(activeName()).toBe('payments-api');
    await user.keyboard('{Enter}');
    await waitFor(() => expect(search(history).get('name')).toBe('payments-api'));
    expect(search(history).get('path')).toBe('payments-api/');
    expect(activeItem()).toHaveAttribute('aria-selected', 'true');
    expect(activeItem()).toHaveAttribute('aria-expanded', 'true');
    await user.keyboard('{ArrowLeft}'); // collapse
    expect(activeItem()).toHaveAttribute('aria-expanded', 'false');
    await user.keyboard('{ArrowLeft}'); // to the parent
    expect(activeName()).toBe('docker-prod');
    await user.keyboard('{ArrowLeft}');
    expect(activeItem()).toHaveAttribute('aria-expanded', 'false');
    await user.keyboard('{End}');
    expect(activeName()).toBe('terraform-proxy');
    await user.keyboard('{Home}');
    expect(activeName()).toBe('alpine-proxy');
  });

  it('opens the folders of a deep link and selects the node', async () => {
    // Search results and shared links name the package, not its folder.
    renderApp('/browse?repo=maven-releases&ns=com.acme&name=ledger-core&version=7.0.0');
    const version = await item(/^7\.0\.0/);
    expect(version).toHaveAttribute('aria-selected', 'true');
    expect(version).toHaveAttribute('aria-level', '5');
    expect(await item(/^ledger-core\s*package/)).toHaveAttribute('aria-expanded', 'true');
    expect(within(tree()).queryByRole('treeitem', { name: /maven-metadata\.xml/ })).toBeNull();
    expect(await screen.findByRole('heading', { level: 1, name: 'com.acme:ledger-core' })).toBeInTheDocument();
  });

  it('filters repositories and loaded folders', async () => {
    const user = userEvent.setup();
    renderApp('/browse?repo=npm-internal&path=@acme/');
    await item(/^ui-kit/);
    await user.type(screen.getByLabelText('Filter the tree'), 'eslint');
    await waitFor(() => expect(within(tree()).getAllByRole('treeitem').map((r) => r.querySelector('.tree-row__name')?.textContent)).toEqual(['npm-internal', '@acme', 'eslint-config']));
    await user.clear(screen.getByLabelText('Filter the tree'));
    await user.type(screen.getByLabelText('Filter the tree'), 'nothing-like-this');
    expect(await screen.findByText(/Nothing loaded matches/)).toBeInTheDocument();
    // What is not loaded yet is a search away.
    expect(screen.getByRole('link', { name: 'Search all packages for “nothing-like-this”' })).toHaveAttribute('href', '/search?q=nothing-like-this');
  });

  it('merges a group’s members and names the member that holds each entry', async () => {
    const user = userEvent.setup();
    const { history } = renderApp('/browse?repo=docker-all&path=payments-api/');
    expect(await item(/^payments-api/)).toBeInTheDocument();
    expect(within(tree()).queryByRole('treeitem', { name: /^manifests/ })).toBeNull();
    expect(within(tree()).queryByRole('treeitem', { name: /^blobs/ })).toBeNull();
    await user.click(await item(/^2\.13\.2/));
    await waitFor(() => expect(search(history).get('version')).toBe('2.13.2'));
    expect(search(history).get('repo')).toBe('docker-all');
    expect(search(history).get('member')).toBe('docker-prod');
    expect(await screen.findByRole('region', { name: 'payments-api 2.13.2' })).toBeInTheDocument();
  });

  it('shows the repository summary: members of a group, upstream of a proxy', async () => {
    renderApp('/browse?repo=npm-all');
    const members = await screen.findByRole('region', { name: 'Members' });
    expect(within(members).getByRole('link', { name: 'npm-internal' })).toBeInTheDocument();
    expect(within(members).getByText('Receives publishes')).toBeInTheDocument();
  });

  it('shows the upstream of a proxy', async () => {
    renderApp('/browse?repo=maven-central');
    expect(await screen.findByText('https://repo1.maven.org/maven2/')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Copy upstream URL of maven-central' })).toBeInTheDocument();
  });
});

describe('package browser: package', () => {
  it('shows a package: header, version card, set-me-up clients and a safely rendered README', async () => {
    // A README that tries scripts and javascript: URLs; the demo's own README has none.
    server.use(
      http.get('*/api/v1/components/c_311/info', () => {
        const info = uiKitInfo('c_311');
        const hostile = `<script>alert('never runs')</script>\n<img src="javascript:alert(1)" alt="blocked image">\n[Unsafe link](javascript:alert(1))\n`;
        return HttpResponse.json({ ...info, readme: info.readme && { ...info.readme, content: `${info.readme.content}\n${hostile}` } });
      }),
    );
    const user = userEvent.setup();
    renderApp('/browse?repo=npm-internal&ns=@acme&name=ui-kit');
    const head = await screen.findByRole('region', { name: '@acme/ui-kit 5.3.1' });
    expect(within(head).getByText('Newest')).toBeInTheDocument();
    expect(await within(head).findByRole('link', { name: /Download/ })).toHaveAttribute('href', '/repository/npm-internal/@acme/ui-kit/-/ui-kit-5.3.1.tgz');

    const card = screen.getByRole('region', { name: 'Version' });
    expect(await within(card).findByText('MIT')).toBeInTheDocument();
    expect(within(card).getByText(/8\.1K this version/)).toBeInTheDocument();
    expect(within(card).getByText(/10\.5K in total/)).toBeInTheDocument();
    expect(within(card).getByText('No known vulnerabilities')).toBeInTheDocument();
    expect(within(card).getByText('react')).toBeInTheDocument();

    const setup = screen.getByRole('region', { name: 'Set me up' });
    expect(within(setup).getByText('npm install @acme/ui-kit@5.3.1 --registry https://pkg.acme.io/repository/npm-internal/')).toBeInTheDocument();
    await user.click(within(setup).getByRole('radio', { name: 'pnpm' }));
    expect(within(setup).getByText('pnpm add @acme/ui-kit@5.3.1 --registry https://pkg.acme.io/repository/npm-internal/')).toBeInTheDocument();

    const readme = await screen.findByRole('article', { name: 'README' });
    expect(within(readme).getByRole('heading', { name: 'Acme UI kit' })).toBeInTheDocument();
    expect(within(readme).getByRole('link', { name: 'the design system' })).toHaveAttribute('rel', 'noopener noreferrer nofollow');
    expect(within(readme).getByRole('table')).toBeInTheDocument();
    expect(within(readme).getByText('npm install @acme/ui-kit')).toBeInTheDocument();
    expect(within(readme).queryByRole('link', { name: 'Unsafe link' })).toBeNull();
    expect(within(readme).getByText('Unsafe link')).toBeInTheDocument();
    // Badges load through the server and stay linked; an unresolved image is a chip.
    const ci = within(readme).getByRole('img', { name: 'Build' });
    expect(ci.getAttribute('src')).toMatch(/^\/api\/v1\/components\/c_311\/readme-images\/[^?]+\?u=https%3A%2F%2Fci\.example\.com/);
    expect(ci.closest('a')).toHaveAttribute('href', 'https://ci.example.com/acme/ui-kit');
    expect(ci.closest('p')).toBe(within(readme).getByRole('img', { name: 'npm' }).closest('p'));
    expect(within(readme).getByRole('img', { name: 'Screenshot' })).toHaveAttribute('width', '420');
    expect(within(readme).getByRole('img', { name: 'blocked image' })).toHaveClass('md-img-chip');
    expect(readme.querySelector('script')).toBeNull();
    expect(readme.textContent).not.toContain('alert');
    expect(readme.textContent).not.toContain('[image');
  });

  it('shows a NuGet package icon in the header, falling back to the format logo', async () => {
    renderApp('/browse?repo=nuget-internal&name=acme.core');
    const head = await screen.findByRole('region', { name: 'acme.core 1.2.0' });
    const icon = await waitFor(() => {
      const img = head.querySelector<HTMLImageElement>('.pkg-head__icon');
      expect(img).not.toBeNull();
      return img!;
    });
    expect(icon.getAttribute('src')).toMatch(/^\/api\/v1\/components\/c_nuget\/readme-images\/[^?]+\?p=icon\.svg$/);
    fireEvent.error(icon);
    expect(head.querySelector('.pkg-head__icon')).toBeNull();
    expect(head.querySelector('.pkg-head__mark svg')).not.toBeNull();
    const readme = await screen.findByRole('article', { name: 'README' });
    expect(within(readme).getByRole('img', { name: 'Acme.Core' }).getAttribute('src')).toContain('?p=docs%2Fimages%2Fbanner.svg');
  });

  it('promotes a version into another hosted repository of its format', async () => {
    const user = userEvent.setup();
    renderApp('/browse?repo=docker-prod&name=payments-api');
    const head = await screen.findByRole('region', { name: /payments-api 2\.14\.0/ });
    await user.click(await within(head).findByRole('button', { name: 'Promote' }));
    const dialog = await screen.findByRole('dialog', { name: 'Promote payments-api' });
    // Only other hosted docker repositories are offered.
    const target = await within(dialog).findByRole('combobox', { name: 'Target repository' });
    await user.click(target);
    const options = screen.getAllByRole('option').map((o) => o.textContent);
    expect(options).toContain('docker-staging');
    expect(options).not.toContain('docker-prod');
    expect(options).not.toContain('docker-all');
    await user.click(screen.getByRole('option', { name: 'docker-staging' }));
    await user.click(within(dialog).getByRole('button', { name: 'Promote' }));
    expect(await screen.findByText('Promoted payments-api to docker-staging (no bytes copied).')).toBeInTheDocument();
    expect(screen.queryByRole('dialog', { name: 'Promote payments-api' })).not.toBeInTheDocument();
  });

  it('lists the images that contain a package and who downloaded it', async () => {
    const user = userEvent.setup();
    renderApp('/browse?repo=npm-internal&ns=@acme&name=ui-kit');
    await user.click(await screen.findByRole('tab', { name: 'Used by' }));
    const images = await screen.findByRole('table', { name: 'Images that contain it' });
    expect(within(images).getAllByRole('link')).toHaveLength(2);
    expect(screen.getByText(/2 images contain @acme\/ui-kit 5\.3\.1/)).toBeInTheDocument();
    const who = screen.getByRole('table', { name: 'Who downloaded it' });
    expect(within(who).getByText('ci-publisher')).toBeInTheDocument();
  });

  it('saves the SBOM of a version', async () => {
    const urls: string[] = [];
    const create = vi.fn(() => 'blob:sbom');
    const revoke = vi.fn();
    Object.assign(URL, { createObjectURL: create, revokeObjectURL: revoke });
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) {
      urls.push(`${this.download} ${this.href}`);
    });
    const user = userEvent.setup();
    renderApp('/browse?repo=docker-prod&name=payments-api');
    const head = await screen.findByRole('region', { name: /payments-api 2\.14\.0/ });
    await user.click(within(head).getByRole('button', { name: 'SBOM' }));
    await waitFor(() => expect(urls).toEqual(['payments-api_2.14.0.cdx.json blob:sbom']));
    expect(create).toHaveBeenCalledOnce();
    click.mockRestore();
  });

  it('lists versions with the newest marked, sizes, and switches through the URL', async () => {
    const user = userEvent.setup();
    const { history } = renderApp('/browse?repo=docker-prod&name=payments-api');
    await screen.findByRole('heading', { level: 1, name: 'payments-api' });
    await user.click(screen.getByRole('button', { name: '3 versions' }));
    await waitFor(() => expect(search(history).get('tab')).toBe('versions'));
    const table = await screen.findByRole('table', { name: 'Versions' });
    await within(table).findByRole('link', { name: '2.13.1' });
    expect(within(table).getAllByRole('row')).toHaveLength(4);
    expect(within(table).getAllByText('Newest')).toHaveLength(1);
    expect(within(table).getByText('177 MiB')).toBeInTheDocument();
    await user.click(within(table).getByRole('link', { name: '2.13.1' }));
    await waitFor(() => expect(search(history).get('version')).toBe('2.13.1'));
    expect(await screen.findByRole('region', { name: 'payments-api 2.13.1' })).toBeInTheDocument();
    expect(screen.getByRole('region', { name: 'Version' })).toHaveTextContent('0 critical · 1 high · 0 medium · 2 low');

    screen.getByRole('tab', { name: /Versions/ }).focus();
    await user.keyboard('{ArrowLeft}');
    await waitFor(() => expect(search(history).get('tab')).toBeNull());
    expect(screen.getByRole('tab', { name: 'Readme' })).toHaveFocus();
    expect(await screen.findByText('No README was published with this version.')).toBeInTheDocument();
  });

  it('lists files with checksums and same-origin download links', async () => {
    renderApp('/browse?repo=npm-internal&ns=@acme&name=ui-kit&tab=files');
    const table = await screen.findByRole('table', { name: 'Files' });
    const link = await within(table).findByRole('link', { name: /ui-kit-5\.3\.1\.tgz/ });
    expect(link).toHaveAttribute('href', '/repository/npm-internal/@acme/ui-kit/-/ui-kit-5.3.1.tgz');
    expect(within(table).getByRole('button', { name: /Copy SHA-256 of/ })).toBeInTheDocument();
  });

  it('sizes a docker image by its layers, not its manifest', async () => {
    renderApp('/browse?repo=docker-prod&name=payments-api&version=2.14.0&tab=files');
    expect(await screen.findByRole('tab', { name: 'Layers' })).toHaveAttribute('aria-selected', 'true');
    const table = await screen.findByRole('table', { name: 'Layers' });
    expect(within(table).getByText('Image config')).toBeInTheDocument();
    expect(within(table).getAllByText(/^sha256:/)).toHaveLength(3);
    expect(screen.getByText('3 layers, 177 MiB compressed.')).toBeInTheDocument(); // single-platform image: no platform note
    expect(screen.getByRole('region', { name: 'Version' })).toHaveTextContent('Compressed size177 MiB');
  });

  it('deletes a whole package after typing its name', async () => {
    const user = userEvent.setup();
    const { history } = renderApp('/browse?repo=docker-prod&name=payments-api&tab=versions');
    const table = await screen.findByRole('table', { name: 'Versions' });
    await within(table).findByRole('link', { name: '2.13.1' });
    await user.click(screen.getByRole('button', { name: 'Delete package…' }));
    const dialog = screen.getByRole('alertdialog', { name: 'Delete payments-api?' });
    const confirm = within(dialog).getByRole('button', { name: 'Delete 3 versions' });
    expect(confirm).toBeDisabled();
    await user.type(within(dialog).getByRole('textbox'), 'payments-api');
    await user.click(confirm);
    await waitFor(() => expect(catalogState.components.some((c) => c.repository === 'docker-prod' && c.name === 'payments-api')).toBe(false));
    await waitFor(() => expect(search(history).get('name')).toBeNull());
    expect(search(history).get('repo')).toBe('docker-prod');
  });

  it('lists the repositories that hold the version and the groups that serve it', async () => {
    renderApp('/browse?repo=npm-internal&ns=@acme&name=ui-kit&tab=repositories');
    const table = await screen.findByRole('table', { name: 'Repositories with this version' });
    expect(within(table).getByRole('link', { name: 'npm-internal' })).toHaveAttribute('aria-current', 'page');
    expect(screen.getByRole('link', { name: 'npm-all' })).toBeInTheDocument();
  });

  it('deletes a version after confirmation and moves to the newest remaining one', async () => {
    const user = userEvent.setup();
    const { history } = renderApp('/browse?repo=docker-prod&name=payments-api&version=2.14.0');
    await screen.findByRole('heading', { level: 1, name: 'payments-api' });
    await user.click(screen.getByRole('button', { name: 'Delete version' }));
    const dialog = screen.getByRole('alertdialog', { name: 'Delete payments-api 2.14.0?' });
    expect(within(dialog).getByRole('button', { name: 'Cancel' })).toHaveFocus();
    await user.keyboard('{Escape}');
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument();
    expect(catalogState.components.some((c) => c.id === 'c_8812')).toBe(true);

    await user.click(screen.getByRole('button', { name: 'Delete version' }));
    await user.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Delete version' }));
    await waitFor(() => expect(catalogState.components.some((c) => c.id === 'c_8812')).toBe(false));
    await waitFor(() => expect(search(history).get('version')).toBeNull());
    expect(await screen.findByRole('region', { name: 'payments-api 2.13.2' })).toBeInTheDocument();
    expect(await screen.findByText(/^Deleted payments-api \S+ from \S+\.$/)).toBeInTheDocument();
  });

  it('disables deletion without delete rights on the repository', async () => {
    server.use(http.get('*/api/v1/auth/session', () => HttpResponse.json({ ...session, privileges: ['repo:*:read'] })));
    renderApp('/browse?repo=docker-prod&name=payments-api&tab=versions');
    await screen.findByRole('heading', { level: 1, name: 'payments-api' });
    expect(screen.getByRole('button', { name: 'Delete version' })).toBeDisabled();
    const table = await screen.findByRole('table', { name: 'Versions' });
    await within(table).findByRole('link', { name: '2.13.2' });
    for (const b of within(table).getAllByRole('button', { name: /Delete version/ })) expect(b).toBeDisabled();
  });

  it('shows vulnerabilities when the server reports them, and never asks for dependents', async () => {
    const asked: string[] = [];
    server.events.on('request:start', ({ request }) => void asked.push(new URL(request.url).pathname));
    server.use(
      http.get('*/api/v1/components/:id/findings', () =>
        HttpResponse.json({
          items: [{ id: 'f1', advisory_id: 'CVE-2026-0001', title: 'Heap overflow', severity: 'high', package: 'zlib', installed: '1.2.11', fixed_in: '1.2.12', status: 'open', affected_components: 1 }],
          next_cursor: null,
        }),
      ),
    );
    const user = userEvent.setup();
    renderApp('/browse?repo=docker-prod&name=payments-api');
    await user.click(await screen.findByRole('tab', { name: 'Vulnerabilities' }));
    expect(within(screen.getByRole('table', { name: 'Vulnerabilities' })).getByText('CVE-2026-0001')).toBeInTheDocument();
    expect(screen.getByRole('region', { name: 'Version' })).toHaveTextContent('1 high');
    // The server does not list dependents (501): no tab for them, and never asked for.
    expect(screen.queryByRole('tab', { name: /Dependents/ })).not.toBeInTheDocument();
    expect(asked.some((p) => p.endsWith('/dependents') || p.endsWith('/sbom'))).toBe(false);
    server.events.removeAllListeners();
  });

  it('scans a version now and reports the result', async () => {
    const user = userEvent.setup();
    renderApp('/browse?repo=npm-internal&ns=@acme&name=ui-kit');
    const head = await screen.findByRole('region', { name: '@acme/ui-kit 5.3.1' });
    await user.click(await within(head).findByRole('button', { name: 'Scan now' }));
    expect(await screen.findByText(/^Scan finished: /)).toBeInTheDocument();
  });

  it('offers no scan for formats without an advisory source', async () => {
    renderApp('/browse?repo=docker-prod&name=payments-api');
    const head = await screen.findByRole('region', { name: /^payments-api/ });
    await within(head).findByRole('button', { name: 'Delete version' });
    expect(within(head).queryByRole('button', { name: 'Scan now' })).not.toBeInTheDocument();
  });

  it('says when the server does not read READMEs', async () => {
    server.use(http.get('*/api/v1/components/:id/info', () => HttpResponse.json({ code: 'not_implemented', message: 'no' }, { status: 501 })));
    renderApp('/browse?repo=npm-internal&ns=@acme&name=ui-kit');
    expect(await screen.findByText('This server does not read package READMEs.')).toBeInTheDocument();
    expect(screen.getByRole('region', { name: 'Version' })).toHaveTextContent('MIT');
  });

  it('says when a version does not exist', async () => {
    renderApp('/browse?repo=docker-prod&name=payments-api&version=9.9.9');
    expect(await screen.findByRole('heading', { level: 1, name: 'Version not found' })).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Show the newest version of payments-api' })).toBeInTheDocument();
  });

  it('resolves the overview’s links, which carry no namespace', async () => {
    renderApp('/browse?repo=npm-internal&name=ui-kit&version=5.3.0');
    expect(await screen.findByRole('region', { name: '@acme/ui-kit 5.3.0' })).toBeInTheDocument();
  });
});

describe('package browser: files', () => {
  it('opens the stored files from the repository summary', async () => {
    const user = userEvent.setup();
    const { history } = renderApp('/browse?repo=nuget-internal');
    await user.click(await screen.findByRole('link', { name: 'Files' }));
    await waitFor(() => expect(search(history).get('files')).toBe('/'));
    const table = await screen.findByRole('table', { name: 'Files in nuget-internal' });
    await user.click(await within(table).findByRole('button', { name: /acme\.core/ }));
    await waitFor(() => expect(search(history).get('files')).toBe('acme.core/'));
    expect(await screen.findByRole('button', { name: 'Up one folder' })).toBeInTheDocument();
    // The tree marks the repository, whose stored files these are.
    expect(await item(/^nuget-internal/)).toHaveAttribute('aria-selected', 'true');
  });

  it('shows a file and deletes it after confirmation', async () => {
    const user = userEvent.setup();
    const { history } = renderApp('/browse?repo=nuget-internal&files=acme.core/1.2.0/');
    const table = await screen.findByRole('table', { name: 'Contents of acme.core/1.2.0/' });
    await user.click(await within(table).findByRole('button', { name: 'acme.core.1.2.0.nupkg' }));
    await waitFor(() => expect(search(history).get('asset')).toBe('c_nuget_a0'));
    const head = await screen.findByRole('region', { name: 'File acme.core.1.2.0.nupkg' });
    expect(within(head).getByText('v3-flatcontainer/acme.core/1.2.0/acme.core.1.2.0.nupkg', { selector: '.pkg-head__meta' })).toBeInTheDocument();
    expect(within(head).getByRole('link', { name: 'acme.core 1.2.0' })).toBeInTheDocument();
    expect(within(head).getByRole('link', { name: /Download/ })).toHaveAttribute('href', '/repository/nuget-internal/v3-flatcontainer/acme.core/1.2.0/acme.core.1.2.0.nupkg');
    expect(within(head).getByRole('button', { name: 'Copy sha256' })).toBeInTheDocument();
    expect(within(head).getByRole('button', { name: 'Copy sha1' })).toBeInTheDocument();

    await user.click(within(head).getByRole('button', { name: 'Delete file' }));
    const dialog = screen.getByRole('alertdialog', { name: 'Delete acme.core.1.2.0.nupkg?' });
    await user.click(within(dialog).getByRole('button', { name: 'Delete file' }));
    await waitFor(() => expect(catalogState.deletedAssets.has('c_nuget_a0')).toBe(true));
    await waitFor(() => expect(search(history).get('asset')).toBeNull());
    expect(search(history).get('files')).toBe('acme.core/1.2.0/');
    expect(await screen.findByText(/^Deleted \S*acme\.core\.1\.2\.0\.nupkg from \S+\.$/)).toBeInTheDocument();
    const after = await screen.findByRole('table', { name: 'Contents of acme.core/1.2.0/' });
    await waitFor(() => expect(within(after).queryByRole('button', { name: 'acme.core.1.2.0.nupkg' })).toBeNull());
  });

  it('never offers to delete one file of a docker image', async () => {
    const user = userEvent.setup();
    renderApp('/browse?repo=docker-prod&files=payments-api/manifests/');
    const table = await screen.findByRole('table', { name: 'Contents of payments-api/manifests/' });
    await user.click(await within(table).findByRole('button', { name: '2.14.0' }));
    expect(await screen.findByText(/Layers and manifests are shared/)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Delete file' })).toBeNull();
  });

  it('opens a raw file found by search as the file it is', async () => {
    const raw = catalogState.components.find((c) => c.format === 'raw')!;
    renderApp(`/browse?repo=${raw.repository}&ns=${encodeURIComponent(raw.namespace ?? '')}&name=${encodeURIComponent(raw.name)}`);
    expect(await screen.findByRole('button', { name: 'Delete file' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Delete version' })).toBeNull();
    expect(screen.queryByRole('tab', { name: 'Readme' })).toBeNull();
  });

  it('marks a cached file of a proxy and disables deletion without rights', async () => {
    server.use(http.get('*/api/v1/auth/session', () => HttpResponse.json({ ...session, privileges: ['repo:*:read'] })));
    renderApp('/browse?repo=maven-central&path=org/apache/logging/log4j/log4j-core/2.24.1/log4j-core-2.24.1.jar&asset=c_log4j_a0');
    const head = await screen.findByRole('region', { name: 'File log4j-core-2.24.1.jar' });
    expect(within(head).getByText('Cached from upstream')).toBeInTheDocument();
    expect(within(head).getByText('https://repo1.maven.org/maven2/')).toBeInTheDocument();
    expect(within(head).getByRole('button', { name: 'Delete file' })).toBeDisabled();
  });

  it('says when a file is gone', async () => {
    renderApp('/browse?repo=npm-internal&path=x/y.tgz&asset=missing');
    expect(await screen.findByText('This file no longer exists, or you cannot see it.')).toBeInTheDocument();
  });
});
