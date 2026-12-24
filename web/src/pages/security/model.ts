/**
 * The Security posture page in words: one fact per line, grouped by area,
 * each saying whether it needs attention. Pure, so the wording is tested
 * without rendering.
 */
import type { SecurityPosture } from '../../api/types';
import { formatCount, relativeTime } from '../../lib/format';

/** ok: in order; info: worth knowing; warn and bad: needs attention. */
export type FactTone = 'ok' | 'info' | 'warn' | 'bad';

/** Where a problem is fixed. */
export type FixPage = 'repositories' | 'vulnerabilities' | 'advisory-database' | 'authentication' | 'system-about' | 'tasks';

export interface Fact {
  id: string;
  label: string;
  value: string;
  tone: FactTone;
  /** Why it needs attention, or what it means, in one sentence. */
  note?: string;
  /** Repositories the note is about, each linked to its settings. */
  repositories?: string[];
}

export interface Area {
  id: 'repositories' | 'findings' | 'scanning' | 'sign-in' | 'audit';
  title: string;
  facts: Fact[];
  /** The pages where its settings are changed, in order. */
  fix: FixPage[];
}

export interface Headline {
  tone: 'ok' | 'warn' | 'bad';
  title: string;
  sub: string;
}

/** An offline advisory database older than this misses recent advisories. */
export const STALE_IMPORT_DAYS = 30;
/** Shorter passwords than this need attention (the server's default is 12). */
export const MIN_PASSWORD_LENGTH = 12;

const DAY = 86_400_000;

export const needsAttention = (f: Fact) => f.tone === 'warn' || f.tone === 'bad';

/** "1 repository", "3 repositories". */
function count(n: number, one: string, many: string): string {
  return `${formatCount(n)} ${n === 1 ? one : many}`;
}

/** "2 of 5". */
function share(n: number, of: number): string {
  return `${formatCount(n)} of ${formatCount(of)}`;
}

function repositoryFacts(p: SecurityPosture): Fact[] {
  const r = p.repositories;
  if (r.total === 0) return [{ id: 'none', label: 'Repositories', value: 'None yet', tone: 'info', note: 'Hosted and proxy repositories are counted here once you create them.' }];
  const facts: Fact[] = [];
  if (r.scannable === 0) {
    facts.push({ id: 'scan', label: 'Scan new packages', value: 'No repository of a scanned format', tone: 'info' });
  } else {
    const missing = r.scannable - r.scan_on_arrival;
    facts.push({
      id: 'scan',
      label: 'Scan new packages',
      value: `${share(r.scan_on_arrival, r.scannable)} ${r.scannable === 1 ? 'repository' : 'repositories'} of a scanned format`,
      tone: missing > 0 ? 'warn' : 'ok',
      note: missing > 0 ? `${count(missing, 'repository serves', 'repositories serve')} packages nobody checked on arrival:` : undefined,
      repositories: missing > 0 ? r.not_scanning : undefined,
    });
    const open = r.scannable - r.quarantine_critical;
    facts.push({
      id: 'quarantine',
      label: 'Block versions with a critical finding',
      value: `${share(r.quarantine_critical, r.scannable)} ${r.scannable === 1 ? 'repository' : 'repositories'}`,
      tone: open > 0 ? 'warn' : 'ok',
      note: open > 0 ? `${count(open, 'repository still serves', 'repositories still serve')} a version with a known critical vulnerability.` : undefined,
    });
  }
  facts.push({
    id: 'license',
    label: 'License policy',
    value: `${share(r.license_policy, r.total)} ${r.total === 1 ? 'repository' : 'repositories'}`,
    tone: r.license_policy > 0 ? 'ok' : 'info',
    note: r.license_policy === 0 ? 'Packages of any license are served.' : undefined,
  });
  if (r.docker > 0) {
    facts.push({
      id: 'signatures',
      label: 'Signed images only',
      value: `${share(r.signature_policy, r.docker)} Docker ${r.docker === 1 ? 'repository' : 'repositories'}`,
      tone: r.signature_policy === r.docker ? 'ok' : r.signature_policy === 0 ? 'warn' : 'info',
      note: r.signature_policy === 0 ? 'Images nobody signed are pulled like signed ones.' : undefined,
    });
  }
  if (r.hosted > 0) {
    facts.push({
      id: 'approval',
      label: 'Second approval to promote',
      value: `${share(r.promotion_approval, r.hosted)} hosted ${r.hosted === 1 ? 'repository' : 'repositories'}`,
      tone: r.promotion_approval > 0 ? 'ok' : 'info',
    });
    facts.push({
      id: 'immutable',
      label: 'Published versions cannot be replaced',
      value: `${share(r.immutable, r.hosted)} hosted ${r.hosted === 1 ? 'repository' : 'repositories'}`,
      tone: r.immutable === r.hosted ? 'ok' : 'info',
      note: r.immutable < r.hosted ? `In the others a version can be uploaded again with different content.` : undefined,
    });
  }
  return facts;
}

function findingFacts(p: SecurityPosture): Fact[] {
  const f = p.findings;
  const pair = (c: number, h: number) => (c === 0 && h === 0 ? 'None' : `${formatCount(c)} critical, ${formatCount(h)} high`);
  return [
    {
      id: 'open',
      label: 'Open critical and high',
      value: pair(f.critical, f.high),
      tone: f.critical > 0 ? 'bad' : f.high > 0 ? 'warn' : 'ok',
    },
    {
      id: 'in-use',
      label: `In packages downloaded in the last ${f.in_use_days} days`,
      value: pair(f.critical_in_use, f.high_in_use),
      tone: f.critical_in_use > 0 ? 'bad' : f.high_in_use > 0 ? 'warn' : 'ok',
      note: f.critical_in_use + f.high_in_use > 0 ? 'These versions are in use: upgrade them first.' : undefined,
    },
    {
      id: 'waivers',
      label: 'Waived',
      value: f.waived === 0 ? 'None' : count(f.waived, 'finding', 'findings'),
      tone: f.waivers_expiring > 0 ? 'warn' : 'info',
      note:
        f.waivers_expiring > 0
          ? `${count(f.waivers_expiring, 'waiver ends', 'waivers end')} within ${f.waiver_expiry_days} days; then the findings count as open again.`
          : undefined,
    },
    {
      id: 'quarantined',
      label: 'Blocked from download',
      value: f.quarantined === 0 ? 'None' : count(f.quarantined, 'version', 'versions'),
      tone: 'info',
      note: f.quarantined > 0 ? 'Quarantined for a vulnerability or a license.' : undefined,
    },
  ];
}

function scanningFacts(p: SecurityPosture, now: Date): Fact[] {
  const s = p.scanning;
  const facts: Fact[] = [];
  facts.push(
    s.enabled
      ? { id: 'enabled', label: 'Vulnerability scanning', value: 'On', tone: 'ok' }
      : { id: 'enabled', label: 'Vulnerability scanning', value: 'Off', tone: 'bad', note: 'No package is checked for known vulnerabilities (scanning.enabled).' },
  );
  if (s.source === 'api') {
    facts.push({ id: 'source', label: 'Advisories', value: 'From the OSV API, always current', tone: 'ok' });
  } else if (s.datasets === 0 || !s.newest_import_at) {
    facts.push({ id: 'source', label: 'Advisories', value: 'Offline, but no dataset is imported', tone: 'bad', note: 'Nothing can be matched against known vulnerabilities.' });
  } else {
    const stale = now.getTime() - Date.parse(s.newest_import_at) > STALE_IMPORT_DAYS * DAY;
    facts.push({
      id: 'source',
      label: 'Advisories',
      value: `Offline, ${count(s.datasets, 'dataset', 'datasets')}, last imported ${relativeTime(s.newest_import_at, now).toLowerCase()}`,
      tone: stale ? 'warn' : 'ok',
      note: stale ? `Older than ${STALE_IMPORT_DAYS} days: advisories published since then are missed.` : undefined,
    });
  }
  if (p.repositories.docker > 0 || s.image_scanning) {
    facts.push(
      s.image_scanning
        ? { id: 'images', label: 'Container images', value: 'Scanned with Trivy', tone: 'ok' }
        : {
            id: 'images',
            label: 'Container images',
            value: 'Not scanned',
            tone: 'warn',
            note: `${count(p.repositories.docker, 'Docker repository is', 'Docker repositories are')} not checked (scanner.trivy_url).`,
          },
    );
  }
  if (s.coverage) {
    const c = s.coverage;
    facts.push({
      id: 'coverage',
      label: 'Packages scanned',
      value: count(c.scanned, 'package', 'packages'),
      tone: c.failed > 0 ? 'warn' : 'info',
      note:
        c.failed > 0 || c.never > 0
          ? [c.failed > 0 && `${formatCount(c.failed)} failed their last scan`, c.never > 0 && `${formatCount(c.never)} not scanned yet`].filter(Boolean).join(', ') + '.'
          : undefined,
    });
  }
  return facts;
}

function signInFacts(p: SecurityPosture): Fact[] {
  const s = p.sign_in;
  const sso = [s.oidc && 'OIDC', s.saml && 'SAML', s.ldap && 'LDAP', s.kerberos && 'Kerberos'].filter((x): x is string => !!x);
  const weakLength = s.password_min_length < MIN_PASSWORD_LENGTH;
  return [
    sso.length
      ? { id: 'sso', label: 'Single sign-on or directory', value: sso.join(', '), tone: 'ok' }
      : { id: 'sso', label: 'Single sign-on or directory', value: 'None', tone: 'warn', note: 'Every account has a password kept here, apart from the company directory.' },
    s.scim
      ? { id: 'scim', label: 'Provisioning (SCIM)', value: 'On: accounts follow the identity provider', tone: 'ok' }
      : { id: 'scim', label: 'Provisioning (SCIM)', value: 'Off', tone: 'info', note: 'People who leave keep their account here until someone disables it.' },
    {
      id: 'passwords',
      label: 'Local passwords',
      value: `At least ${s.password_min_length} characters${s.guessable_passwords_refused ? ', guessable ones refused' : ''}`,
      tone: weakLength || !s.guessable_passwords_refused ? 'warn' : 'ok',
      note: !s.guessable_passwords_refused
        ? 'Guessable passwords are accepted (auth.password.allow_weak).'
        : weakLength
          ? `Shorter than ${MIN_PASSWORD_LENGTH} characters is easy to guess (auth.password.min_length).`
          : undefined,
    },
    s.lockout_attempts > 0
      ? { id: 'lockout', label: 'Lockout', value: `After ${count(s.lockout_attempts, 'failed sign-in', 'failed sign-ins')} from one address`, tone: 'ok' }
      : { id: 'lockout', label: 'Lockout', value: 'Off', tone: 'warn', note: 'Password guessing is only slowed down (auth.lockout.max_attempts).' },
  ];
}

function auditFacts(p: SecurityPosture, now: Date): Fact[] {
  const a = p.audit;
  const facts: Fact[] = [
    a.syslog
      ? { id: 'siem', label: 'Audit events to a SIEM', value: `Forwarded over ${(a.syslog_protocol ?? 'syslog').toUpperCase()}`, tone: 'ok' }
      : { id: 'siem', label: 'Audit events to a SIEM', value: 'Not forwarded', tone: 'warn', note: 'They are kept in Hangar only (audit.syslog).' },
  ];
  if (a.syslog && a.syslog_dropped > 0) {
    facts.push({
      id: 'dropped',
      label: 'Not forwarded',
      value: count(a.syslog_dropped, 'event', 'events'),
      tone: 'warn',
      note: 'Since this node started the forwarder queue was full; the audit log still has them.',
    });
  }
  const b = a.backups;
  if (b) {
    if (b.scheduled === 0) {
      facts.push({ id: 'backups', label: 'Database backups', value: 'None scheduled', tone: 'warn', note: 'Users, roles and settings cannot be restored from a recent copy.' });
    } else {
      const plain = b.scheduled - b.encrypted;
      facts.push({
        id: 'backups',
        label: 'Database backups',
        value: `${count(b.scheduled, 'scheduled task', 'scheduled tasks')}${plain === 0 ? ', encrypted' : ''}`,
        tone: plain > 0 ? 'warn' : 'ok',
        note: plain > 0 ? `${count(plain, 'task stores', 'tasks store')} backups unencrypted.` : undefined,
      });
    }
    const run = b.last_run;
    if (run) {
      const when = relativeTime(run.at, now).toLowerCase();
      facts.push(
        run.status === 'succeeded'
          ? { id: 'last-backup', label: 'Last backup', value: `Succeeded ${when}`, tone: 'ok' }
          : run.status === 'failed' || run.status === 'cancelled'
            ? { id: 'last-backup', label: 'Last backup', value: `${run.status === 'failed' ? 'Failed' : 'Cancelled'} ${when}`, tone: 'bad', note: 'The newest copy of the database is older than you think.' }
            : { id: 'last-backup', label: 'Last backup', value: 'Running now', tone: 'info' },
      );
    }
  }
  return facts;
}

/** The areas of the page, in order. */
export function postureAreas(p: SecurityPosture, now = new Date()): Area[] {
  return [
    { id: 'repositories', title: 'Repositories', facts: repositoryFacts(p), fix: ['repositories'] },
    { id: 'findings', title: 'Findings', facts: findingFacts(p), fix: ['vulnerabilities'] },
    { id: 'scanning', title: 'Scanning', facts: scanningFacts(p, now), fix: ['advisory-database', 'vulnerabilities'] },
    { id: 'sign-in', title: 'Sign-in', facts: signInFacts(p), fix: ['authentication'] },
    { id: 'audit', title: 'Audit and recovery', facts: auditFacts(p, now), fix: ['system-about', 'tasks'] },
  ];
}

/**
 * The one sentence at the top: the most serious gap, or that there is none.
 * Scanning off and critical findings in use come first; then repositories
 * that serve packages nobody scanned.
 */
export function postureHeadline(p: SecurityPosture, areas: Area[]): Headline {
  const attention = areas.flatMap((a) => a.facts.filter(needsAttention));
  const others = (shown: number) => {
    const n = attention.length - shown;
    return n <= 0 ? 'Nothing else needs attention.' : `${count(n, 'more point needs', 'more points need')} attention below.`;
  };
  const r = p.repositories;
  const f = p.findings;
  if (!p.scanning.enabled) {
    return { tone: 'bad', title: 'Vulnerability scanning is turned off', sub: others(1) };
  }
  if (f.critical_in_use > 0) {
    return {
      tone: 'bad',
      title: `${count(f.critical_in_use, 'critical finding is', 'critical findings are')} in packages downloaded in the last ${f.in_use_days} days`,
      sub: others(1),
    };
  }
  const unscanned = r.scannable - r.scan_on_arrival;
  if (unscanned > 0) {
    return { tone: 'warn', title: `${formatCount(unscanned)} of ${count(r.scannable, 'repository serves', 'repositories serve')} unscanned packages`, sub: others(1) };
  }
  if (attention.length > 0) {
    return {
      tone: attention.some((x) => x.tone === 'bad') ? 'bad' : 'warn',
      title: `${count(attention.length, 'point needs', 'points need')} attention`,
      sub: 'Every repository of a scanned format checks new packages.',
    };
  }
  return { tone: 'ok', title: 'Nothing needs attention', sub: 'Every repository of a scanned format checks new packages, and no critical finding is in use.' };
}
