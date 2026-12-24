import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { describe, expect, it } from 'vitest';
import type { SecurityPosture } from '../api/types';
import { repositories, session } from '../mocks/data';
import { findingsState } from '../mocks/findings';
import { server } from '../mocks/node';
import { mockPosture } from '../mocks/posture';
import { needsAttention, postureAreas, postureHeadline } from '../pages/security/model';
import { renderApp } from './render';

const asUser = (privileges: string[]) => server.use(http.get('*/api/v1/auth/session', () => HttpResponse.json({ ...session, privileges })));

/** A registry with nothing to fix, to change one thing at a time. */
function clean(): SecurityPosture {
  return {
    generated_at: '2026-12-24T09:00:00Z',
    repositories: {
      total: 4, scannable: 3, scan_on_arrival: 3, quarantine_critical: 3, license_policy: 4, docker: 1, signature_policy: 1,
      hosted: 2, promotion_approval: 2, immutable: 2, not_scanning: [],
    },
    findings: { critical: 0, high: 0, critical_in_use: 0, high_in_use: 0, in_use_days: 30, waived: 0, waivers_expiring: 0, waiver_expiry_days: 14, quarantined: 0 },
    scanning: {
      enabled: true, source: 'api', datasets: 0, newest_import_at: null, image_scanning: true,
      coverage: { scanned: 40, failed: 0, never: 0, unsupported: 2, last_scan_at: '2026-12-24T08:00:00Z' },
    },
    sign_in: { local: true, oidc: true, ldap: false, saml: false, kerberos: false, scim: true, password_min_length: 12, guessable_passwords_refused: true, lockout_attempts: 5 },
    audit: { syslog: true, syslog_protocol: 'tls', syslog_dropped: 0, backups: { scheduled: 1, encrypted: 1, last_run: { status: 'succeeded', at: '2026-12-24T01:00:00Z' } } },
  };
}

const NOW = new Date('2026-12-24T10:00:00Z');
const attention = (p: SecurityPosture) => postureAreas(p, NOW).flatMap((a) => a.facts.filter(needsAttention).map((f) => `${a.id}/${f.id}`));

describe('security posture in words', () => {
  it('says nothing needs attention when nothing does', () => {
    const p = clean();
    expect(attention(p)).toEqual([]);
    expect(postureHeadline(p, postureAreas(p, NOW))).toMatchObject({ tone: 'ok', title: 'Nothing needs attention' });
  });

  it('leads with scanning turned off, then critical findings in use, then unscanned repositories', () => {
    const p = clean();
    p.repositories.scan_on_arrival = 1;
    p.repositories.not_scanning = ['npm-proxy', 'pypi-proxy'];
    expect(postureHeadline(p, postureAreas(p, NOW))).toEqual({ tone: 'warn', title: '2 of 3 repositories serve unscanned packages', sub: 'Nothing else needs attention.' });
    p.findings = { ...p.findings, critical: 3, critical_in_use: 2 };
    expect(postureHeadline(p, postureAreas(p, NOW))).toMatchObject({
      tone: 'bad',
      title: '2 critical findings are in packages downloaded in the last 30 days',
      sub: '2 more points need attention below.',
    });
    p.scanning.enabled = false;
    expect(postureHeadline(p, postureAreas(p, NOW)).title).toBe('Vulnerability scanning is turned off');
  });

  it('flags each gap in its area', () => {
    const p = clean();
    p.repositories.signature_policy = 0;
    p.findings.waivers_expiring = 1;
    p.findings.waived = 4;
    p.scanning = { ...p.scanning, source: 'offline', datasets: 3, newest_import_at: '2026-10-01T00:00:00Z', image_scanning: false };
    p.sign_in = { ...p.sign_in, oidc: false, lockout_attempts: 0, guessable_passwords_refused: false };
    p.audit = { syslog: false, syslog_dropped: 0, backups: { scheduled: 1, encrypted: 0, last_run: { status: 'failed', at: '2026-12-23T01:00:00Z' } } };
    expect(attention(p)).toEqual([
      'repositories/signatures',
      'findings/waivers',
      'scanning/source',
      'scanning/images',
      'sign-in/sso',
      'sign-in/passwords',
      'sign-in/lockout',
      'audit/siem',
      'audit/backups',
      'audit/last-backup',
    ]);
    const areas = postureAreas(p, NOW);
    const fact = (area: string, id: string) => areas.find((a) => a.id === area)!.facts.find((f) => f.id === id)!;
    expect(fact('scanning', 'source').note).toBe('Older than 30 days: advisories published since then are missed.');
    expect(fact('audit', 'last-backup')).toMatchObject({ value: 'Failed yesterday', tone: 'bad' });
    expect(fact('findings', 'waivers').note).toBe('1 waiver ends within 14 days; then the findings count as open again.');
    expect(postureHeadline(p, areas)).toMatchObject({ tone: 'bad', title: '10 points need attention' });
  });

  it('leaves out backups on a server without scheduled tasks and Docker without Docker repositories', () => {
    const p = clean();
    p.audit.backups = null;
    p.repositories.docker = 0;
    p.repositories.signature_policy = 0;
    p.scanning.image_scanning = false;
    const ids = postureAreas(p, NOW).flatMap((a) => a.facts.map((f) => f.id));
    expect(ids).not.toContain('backups');
    expect(ids).not.toContain('signatures');
    expect(ids).not.toContain('images');
  });
});

describe('security posture page', () => {
  it('answers in one sentence, then by area, with what needs attention in words', async () => {
    const want = mockPosture(repositories());
    renderApp('/security');
    expect(await screen.findByRole('heading', { level: 1, name: 'Security posture' })).toBeInTheDocument();
    // The demo's most serious gap: a critical finding in a version downloaded last week.
    const summary = await screen.findByRole('region', { name: 'Summary' });
    expect(want.findings.critical_in_use).toBe(1);
    expect(within(summary).getByRole('heading', { name: '1 critical finding is in packages downloaded in the last 30 days' })).toBeInTheDocument();
    expect(within(summary).getByText(/^\d+ more points need attention below\.$/)).toBeInTheDocument();

    const repos = screen.getByRole('region', { name: 'Repositories' });
    expect(within(repos).getAllByText('Needs attention').length).toBeGreaterThan(0);
    expect(within(repos).getByText(/need attention$/)).toBeInTheDocument();
    expect(within(repos).getByRole('link', { name: 'rubygems-proxy' })).toHaveAttribute('href', '/repositories/rubygems-proxy/settings');
    expect(within(repos).getByRole('link', { name: 'packagist-proxy' })).toBeInTheDocument();
    expect(within(repos).getByRole('link', { name: /Repositories/ })).toHaveAttribute('href', '/repositories');

    const findings = screen.getByRole('region', { name: 'Findings' });
    expect(within(findings).getByText(`${want.findings.critical} critical, ${want.findings.high} high`)).toBeInTheDocument();
    expect(within(findings).getByRole('link', { name: /Vulnerabilities/ })).toHaveAttribute('href', '/vulnerabilities');

    const scanning = screen.getByRole('region', { name: 'Scanning' });
    expect(within(scanning).getByText(/^Offline, 4 datasets, last imported 3 days ago$/)).toBeInTheDocument();
    expect(within(scanning).getByText('Not scanned')).toBeInTheDocument();
    expect(within(scanning).getByRole('link', { name: /Advisory database/ })).toHaveAttribute('href', '/vulnerabilities/database');

    const signIn = screen.getByRole('region', { name: 'Sign-in' });
    expect(within(signIn).getByText('OIDC, LDAP')).toBeInTheDocument();
    expect(within(signIn).getByRole('link', { name: /Authentication/ })).toHaveAttribute('href', '/settings/authentication');

    const audit = screen.getByRole('region', { name: 'Audit and recovery' });
    expect(within(audit).getByText('Forwarded over TLS')).toBeInTheDocument();
    expect(within(audit).getByText('1 scheduled task, encrypted')).toBeInTheDocument();
    expect(within(audit).getByText(/^Succeeded 9 h ago$/)).toBeInTheDocument();
    expect(within(audit).getByRole('link', { name: /System › About/ })).toHaveAttribute('href', '/system/about');
  });

  it('turns away who may not read the security settings', async () => {
    asUser(['repo:*:read']);
    renderApp('/security');
    expect(await screen.findByText(/You don’t have access to the security posture/)).toBeInTheDocument();
  });

  it('links only to pages the user may open', async () => {
    asUser(['repo:*:read', 'system:security:read']);
    renderApp('/security');
    const signIn = await screen.findByRole('region', { name: 'Sign-in' });
    expect(within(signIn).queryByRole('link')).not.toBeInTheDocument();
    const audit = screen.getByRole('region', { name: 'Audit and recovery' });
    expect(within(audit).getByRole('link', { name: /System › About/ })).toBeInTheDocument();
    expect(within(audit).queryByRole('link', { name: /Scheduled tasks/ })).not.toBeInTheDocument();
    expect(within(screen.getByRole('region', { name: 'Scanning' })).getByRole('link', { name: /Advisory database/ })).toBeInTheDocument();
  });

  it('says so first when scanning is turned off', async () => {
    findingsState.enabled = false;
    renderApp('/security');
    const summary = await screen.findByRole('region', { name: 'Summary' });
    expect(within(summary).getByRole('heading', { name: 'Vulnerability scanning is turned off' })).toBeInTheDocument();
    expect(within(screen.getByRole('region', { name: 'Scanning' })).getByText('Off')).toBeInTheDocument();
  });

  it('explains a server without the endpoint', async () => {
    server.use(http.get('*/api/v1/security/posture', () => HttpResponse.json({ code: 'not_found', message: 'no such route' }, { status: 404 })));
    renderApp('/security');
    expect(await screen.findByText('This server does not report its security posture')).toBeInTheDocument();
  });

  it('is one search away in the command palette', async () => {
    const user = userEvent.setup();
    const { history } = renderApp('/repositories');
    await screen.findByRole('navigation', { name: 'Primary' });
    await user.keyboard('{Control>}k{/Control}');
    const dialog = await screen.findByRole('dialog', { name: 'Command palette' });
    await user.type(within(dialog).getByRole('combobox'), 'ciso');
    await user.click(within(dialog).getByRole('option', { name: 'Security posture' }));
    await waitFor(() => expect(history.location.pathname).toBe('/security'));
  });
});
