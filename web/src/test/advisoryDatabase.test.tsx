import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { describe, expect, it } from 'vitest';
import { session } from '../mocks/data';
import { server } from '../mocks/node';
import { osvState } from '../mocks/osv';
import { ecosystemOfFile, importProblem } from '../pages/vulnerabilities/osvDatabaseApi';
import { renderApp } from './render';

const asUser = (privileges: string[]) => server.use(http.get('*/api/v1/auth/session', () => HttpResponse.json({ ...session, privileges })));
const zip = (name: string) => new File([new Uint8Array([0x50, 0x4b, 3, 4, 0, 0, 0, 0])], name, { type: 'application/zip' });

describe('advisory database (offline OSV)', () => {
  it('shows what the scanner reads and every imported dataset', async () => {
    renderApp('/vulnerabilities/database');
    expect(await screen.findByRole('heading', { level: 1, name: 'Advisory database' })).toBeInTheDocument();
    const source = screen.getByRole('region', { name: 'Source' });
    expect(await within(source).findByText('Offline database')).toBeInTheDocument();
    expect(within(source).getByText(/Not imported: NuGet, Go, crates\.io/)).toBeInTheDocument();
    const table = screen.getByRole('table', { name: 'Imported OSV datasets' });
    const pypi = within(table).getByText('PyPI').closest('tr')!;
    expect(pypi).toHaveTextContent('15,919');
    expect(pypi).toHaveTextContent('6,402 packages');
    expect(within(pypi).getByText(/d\.ismoilov/)).toBeInTheDocument();
  });

  it('says when the scanner asks the OSV API instead', async () => {
    osvState.source = 'api';
    renderApp('/vulnerabilities/database');
    const source = await screen.findByRole('region', { name: 'Source' });
    expect(await within(source).findByText('OSV API')).toBeInTheDocument();
    expect(within(source).getByText(/The scanner asks api\.osv\.dev/)).toBeInTheDocument();
  });

  it('imports an export, naming the ecosystem from the file, and replaces an existing dataset', async () => {
    const user = userEvent.setup();
    renderApp('/vulnerabilities/database');
    const form = await screen.findByRole('region', { name: 'Import an export' });
    await user.click(within(form).getByRole('button', { name: 'Import' }));
    expect(within(form).getByText(/Name the OSV ecosystem/)).toBeInTheDocument();
    expect(within(form).getByText(/Choose the all\.zip export/)).toBeInTheDocument();

    await user.upload(within(form).getByLabelText('Export file'), zip('Go.zip'));
    expect(within(form).getByLabelText('Ecosystem')).toHaveValue('Go');
    await user.click(within(form).getByRole('button', { name: 'Import' }));
    expect((await screen.findAllByText(/^Imported Go: [\d,]+ advisories for [\d,]+ packages\. Every repository is being rescanned\.$/)).length).toBeGreaterThan(0);
    await waitFor(() => expect(within(screen.getByRole('table', { name: 'Imported OSV datasets' })).getByText('Go')).toBeInTheDocument());
    expect(osvState.database.datasets.map((d) => d.name)).toContain('Go');

    // all.zip names no ecosystem: it is typed, and an existing one is replaced.
    await user.type(within(form).getByLabelText('Ecosystem'), 'PyPI');
    expect(within(form).getByText(/Replaces the PyPI dataset imported/)).toBeInTheDocument();
    await user.upload(within(form).getByLabelText('Export file'), zip('all.zip'));
    await user.click(within(form).getByRole('button', { name: 'Import' }));
    expect((await screen.findAllByText(/^Replaced PyPI:/)).length).toBeGreaterThan(0);
  });

  it('shows the server refusing an export that is not a zip', async () => {
    const user = userEvent.setup();
    renderApp('/vulnerabilities/database');
    const form = await screen.findByRole('region', { name: 'Import an export' });
    await user.type(within(form).getByLabelText('Ecosystem'), 'npm');
    await user.upload(within(form).getByLabelText('Export file'), new File(['not a zip'], 'npm.zip'));
    await user.click(within(form).getByRole('button', { name: 'Import' }));
    expect(await within(form).findByRole('alert')).toHaveTextContent(/not a zip archive/);
  });

  it('deletes a dataset after a confirmation that says what stops being checked', async () => {
    const user = userEvent.setup();
    renderApp('/vulnerabilities/database');
    await user.click(await screen.findByRole('button', { name: 'Delete Debian' }));
    const dialog = await screen.findByRole('alertdialog', { name: 'Delete the Debian dataset?' });
    expect(dialog).toHaveTextContent(/Debian packages are not checked for known vulnerabilities until the export is imported again/);
    await user.click(within(dialog).getByRole('button', { name: 'Delete dataset' }));
    expect((await screen.findAllByText('Deleted the Debian dataset.')).length).toBeGreaterThan(0);
    await waitFor(() => expect(osvState.database.datasets.map((d) => d.name)).not.toContain('Debian'));
  });

  it('lets a security reader look without import or delete', async () => {
    asUser(['repo:*:read', 'system:security:read']);
    renderApp('/vulnerabilities/database');
    expect(await screen.findByRole('table', { name: 'Imported OSV datasets' })).toBeInTheDocument();
    expect(await screen.findByText('PyPI')).toBeInTheDocument();
    expect(screen.queryByRole('region', { name: 'Import an export' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /^Delete / })).not.toBeInTheDocument();
  });

  it('turns away who may not read the security settings', async () => {
    asUser(['repo:*:read']);
    renderApp('/vulnerabilities/database');
    expect(await screen.findByText(/You don’t have access to the advisory database/)).toBeInTheDocument();
  });

  it('explains a server without the offline database', async () => {
    server.use(http.get('*/api/v1/scanning/osv-database', () => HttpResponse.json({ code: 'not_implemented', message: 'the offline OSV database is not configured' }, { status: 501 })));
    renderApp('/vulnerabilities/database');
    expect(await screen.findByText('No offline advisory database on this server')).toBeInTheDocument();
  });

  it('is linked from the Vulnerabilities page', async () => {
    renderApp('/vulnerabilities');
    const main = await screen.findByRole('main');
    expect(await within(main).findByRole('link', { name: 'Advisory database' })).toHaveAttribute('href', '/vulnerabilities/database');
  });
});

describe('import checks', () => {
  it('names the ecosystem of a downloaded export', () => {
    expect(ecosystemOfFile('PyPI.zip')).toBe('PyPI');
    expect(ecosystemOfFile('rocky linux.zip')).toBe('Rocky Linux');
    expect(ecosystemOfFile('all.zip')).toBe('');
  });

  it('wants an ecosystem name and a zip file', () => {
    const f = new File(['x'], 'all.zip');
    expect(importProblem('PyPI', f)).toBeNull();
    expect(importProblem('', f)?.dataset).toMatch(/Name the OSV ecosystem/);
    expect(importProblem('Py/PI', f)?.dataset).toMatch(/as OSV writes it/);
    expect(importProblem('PyPI', null)?.file).toMatch(/Choose the all\.zip/);
    expect(importProblem('PyPI', new File(['x'], 'all.tar.gz'))?.file).toMatch(/Choose a \.zip file/);
  });
});
