/**
 * GET /security/posture of the mock server (system:security:read), computed
 * from the same fixtures the other pages read: the repositories, findings,
 * scanner status, offline OSV database, sign-in settings, audit forwarder
 * and the database backup task. So the demo's posture agrees with what the
 * Repositories, Vulnerabilities, Advisory database, Authentication, System
 * and Scheduled tasks pages show.
 */
import { http, HttpResponse } from 'msw';
import type { ApiError, Repository, SecurityPosture } from '../api/types';
import { allows } from '../lib/privileges';
import { catalogState } from './catalog';
import { integrations } from './data';
import { findingInUse, findingsState, IN_USE_DAYS, mockScanningStatus } from './findings';
import { opsMockState } from './ops';
import { osvState } from './osv';
import { mockSettings } from './settings';

const api = (path: string) => `*/api/v1${path}`;
type Guard = (request: Request, mutating?: boolean) => Response | null;
const DAY = 86_400_000;
const WAIVER_EXPIRY_DAYS = 14;
/** APT and RPM are scanned once their distribution release is known (internal/scanning IsDistroFormat). */
const DISTRO_FORMATS = ['apt', 'rpm'];

/** What the server would answer for these repositories. */
export function mockPosture(repos: readonly Repository[], now = Date.now()): SecurityPosture {
  const status = mockScanningStatus();
  const stored = repos.filter((r) => r.type === 'hosted' || r.type === 'proxy');
  const scannable = stored.filter((r) => status.supported_formats.includes(r.format) || DISTRO_FORMATS.includes(r.format));
  const hosted = stored.filter((r) => r.type === 'hosted');
  const docker = stored.filter((r) => r.format === 'docker');
  const signed = (r: Repository) => !!(r.config.format?.signature_policy as { enforce?: boolean } | undefined)?.enforce;

  const findings = findingsState.findings;
  const open = findings.filter((f) => f.status === 'open' || f.status === 'assigned');
  const waived = findings.filter((f) => f.status === 'waived');
  const count = (sev: string, inUse = false) => open.filter((f) => f.severity === sev && (!inUse || findingInUse(f))).length;

  const db = osvState.database;
  const imported = db.datasets.map((d) => Date.parse(d.imported_at));

  const backups = opsMockState.tasks.filter((t) => t.type === 'db_backup');
  const scheduled = backups.filter((t) => t.enabled && t.schedule);
  const lastRuns = backups.map((t) => t.last_run).filter((r) => !!r);
  const last = lastRuns.sort((a, b) => Date.parse(b.finished_at ?? b.created_at) - Date.parse(a.finished_at ?? a.created_at))[0];

  return {
    generated_at: new Date(Math.floor(now / 1000) * 1000).toISOString(),
    repositories: {
      total: stored.length,
      scannable: scannable.length,
      scan_on_arrival: scannable.filter((r) => r.config.scan_on_arrival).length,
      quarantine_critical: scannable.filter((r) => r.config.quarantine_critical).length,
      license_policy: stored.filter((r) => r.config.license_policy).length,
      docker: docker.length,
      signature_policy: docker.filter(signed).length,
      hosted: hosted.length,
      promotion_approval: hosted.filter((r) => r.config.hosted?.promotion_approval).length,
      immutable: hosted.filter((r) => r.config.hosted?.write_policy === 'allow_once' || r.config.hosted?.write_policy === 'deny').length,
      not_scanning: scannable
        .filter((r) => !r.config.scan_on_arrival)
        .map((r) => r.name)
        .sort(),
    },
    findings: {
      critical: count('critical'),
      high: count('high'),
      critical_in_use: count('critical', true),
      high_in_use: count('high', true),
      in_use_days: IN_USE_DAYS,
      waived: waived.length,
      waivers_expiring: waived.filter((f) => f.waiver_until && Date.parse(f.waiver_until) <= now + WAIVER_EXPIRY_DAYS * DAY).length,
      waiver_expiry_days: WAIVER_EXPIRY_DAYS,
      quarantined: catalogState.components.filter((c) => c.scan.state === 'quarantined').length,
    },
    scanning: {
      enabled: status.enabled,
      source: db.source,
      datasets: db.datasets.length,
      newest_import_at: imported.length ? new Date(Math.max(...imported)).toISOString() : null,
      image_scanning: !!status.images?.enabled,
      coverage: status.coverage,
    },
    sign_in: {
      local: true,
      oidc: mockSettings.oidc.enabled,
      ldap: mockSettings.ldap.enabled,
      saml: mockSettings.saml.enabled,
      kerberos: integrations.kerberos.enabled,
      scim: mockSettings.scim.enabled,
      password_min_length: 12,
      guessable_passwords_refused: true,
      lockout_attempts: 5,
    },
    audit: {
      syslog: integrations.syslog.enabled,
      ...(integrations.syslog.protocol ? { syslog_protocol: integrations.syslog.protocol } : {}),
      syslog_dropped: integrations.syslog.dropped,
      backups: {
        scheduled: scheduled.length,
        encrypted: scheduled.filter((t) => (t.config as { encrypt?: boolean }).encrypt !== false).length,
        last_run: last ? { status: last.status, at: last.finished_at ?? last.created_at } : null,
      },
    },
  };
}

export function postureHandlers(guard: Guard, repositories: () => readonly Repository[], privileges: () => readonly string[]) {
  return [
    http.get(api('/security/posture'), ({ request }) => {
      const denied = guard(request);
      if (denied) return denied;
      // As the server: security read or write.
      if (!allows(privileges(), 'system', 'security', 'read') && !allows(privileges(), 'system', 'security', 'write')) {
        return HttpResponse.json<ApiError>({ code: 'forbidden', message: 'forbidden: system:security:read' }, { status: 403 });
      }
      return HttpResponse.json(mockPosture(repositories()));
    }),
  ];
}
