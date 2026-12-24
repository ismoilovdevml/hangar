/**
 * The demo's numbers agree across pages: the Overview, Blob stores,
 * Repositories, Search, Vulnerabilities and the Security posture read the
 * same fixtures.
 */
import { describe, expect, it } from 'vitest';
import { catalogState } from './catalog';
import { blobStoreList, blobStores, overview, repositories } from './data';
import { findingInUse, mockScanningStatus, seedFindings } from './findings';
import { opsMockState } from './ops';
import { osvState } from './osv';
import { mockPosture } from './posture';
import { mockSettings } from './settings';

describe('demo data', () => {
  const repos = repositories();
  const stored = repos.filter((r) => r.type !== 'group');
  const m = overview('today');

  it('stores every hosted and proxy repository on a store that counts it', () => {
    for (const b of blobStores) {
      const on = stored.filter((r) => r.blob_store === b.name);
      expect(b.repository_count, b.name).toBe(on.length);
      expect(b.used_bytes, b.name).toBe(on.reduce((n, r) => n + r.size_bytes, 0));
    }
    expect(blobStores.reduce((n, b) => n + b.repository_count, 0)).toBe(stored.length);
  });

  it('gives the Overview the blob stores’ total and the repositories’ formats', () => {
    expect(m.storage.used_bytes).toBe(blobStoreList().totals.used_bytes);
    expect(m.storage_by_format.reduce((n, f) => n + f.bytes, 0)).toBe(m.storage.used_bytes);
    // Not every store has a quota, so there is no capacity, as the server reports it.
    expect(m.storage.capacity_bytes).toBeNull();
    expect(m.storage.added_bytes_24h).toBe(blobStoreList().totals.growth_bytes_per_day);
  });

  it('counts the findings the Vulnerabilities page lists and the packages Search calls quarantined', () => {
    const open = seedFindings().filter((f) => f.status === 'open' || f.status === 'assigned');
    expect(m.issues.critical).toBe(open.filter((f) => f.severity === 'critical').length);
    expect(m.issues.open_findings).toBe(open.length);
    expect(m.issues.quarantined).toBe(catalogState.components.filter((c) => c.scan.state === 'quarantined').length);
    expect(m.issues).toMatchObject({ critical: 1, packages_affected: 1, quarantined: 1 });
  });

  it('gives the Security posture the numbers the other pages show', () => {
    const p = mockPosture(repos);
    // Repositories: hosted and proxy, as the Repositories page lists them.
    expect(p.repositories.total).toBe(stored.length);
    expect(p.repositories.hosted).toBe(repos.filter((r) => r.type === 'hosted').length);
    expect(p.repositories.docker).toBe(stored.filter((r) => r.format === 'docker').length);
    expect(p.repositories.not_scanning).toEqual(['packagist-proxy', 'rubygems-proxy']);
    expect(p.repositories.scannable - p.repositories.scan_on_arrival).toBe(p.repositories.not_scanning.length);
    expect(p.repositories.license_policy).toBe(stored.filter((r) => r.config.license_policy).length);
    expect(p.repositories.signature_policy).toBe(1);
    // Findings: what the Overview and Vulnerabilities count, and the fix plan's "in use".
    expect(p.findings.critical).toBe(m.issues.critical);
    const open = seedFindings().filter((f) => f.status === 'open' || f.status === 'assigned');
    expect(p.findings.critical + p.findings.high).toBe(open.filter((f) => f.severity === 'critical' || f.severity === 'high').length);
    expect(p.findings.critical_in_use).toBe(open.filter((f) => f.severity === 'critical' && findingInUse(f)).length);
    expect(p.findings.waived).toBe(seedFindings().filter((f) => f.status === 'waived').length);
    expect(p.findings.quarantined).toBe(m.issues.quarantined);
    // Scanning: the scanner status and the Advisory database.
    const { scanned, failed, never, unsupported } = mockScanningStatus().coverage;
    expect(p.scanning.coverage).toMatchObject({ scanned, failed, never, unsupported });
    expect(p.scanning.source).toBe(osvState.database.source);
    expect(p.scanning.datasets).toBe(osvState.database.datasets.length);
    // Sign-in: the Authentication settings.
    expect(p.sign_in).toMatchObject({ oidc: mockSettings.oidc.enabled, ldap: mockSettings.ldap.enabled, saml: mockSettings.saml.enabled, scim: mockSettings.scim.enabled });
    // Backups: the scheduled backup task of the Tasks page.
    const backup = opsMockState.tasks.find((t) => t.type === 'db_backup')!;
    expect(p.audit.backups).toMatchObject({ scheduled: 1, encrypted: 1, last_run: { status: backup.last_run!.status, at: backup.last_run!.finished_at } });
  });
});
