import type { Repository, RepositoryInput } from '../api/types';
import { clientLines, type ClientTarget, type CodeLine } from './clientSnippets';
import { shortGoDuration } from './format';
import {
  formatSettingKeys,
  GO_DEFAULT_SUMDBS,
  hasDistroSetting,
  initialRepoForm,
  signatureIdentitiesText,
  toRepositoryInput,
  type ProxyMode,
  type RepoForm,
} from './repositories';

const strings = (v: unknown): string[] | undefined =>
  Array.isArray(v) ? v.filter((x): x is string => typeof x === 'string') : undefined;

/** The settings form pre-filled from a repository as the API returns it (secrets are never returned). */
export function repoToForm(r: Repository): RepoForm {
  const c = r.config;
  const p = c.proxy;
  const http = p?.http;
  const proxyMode: ProxyMode = http?.proxy_name
    ? 'named'
    : !http?.proxy || http.proxy === 'inherit'
      ? 'inherit'
      : http.proxy === 'none'
        ? 'none'
        : 'url';
  return {
    ...initialRepoForm(r.format, r.type),
    name: r.name,
    description: r.description ?? '',
    blobStore: r.blob_store ?? '',
    writePolicy: c.hosted?.write_policy ?? 'allow',
    promotionApproval: !!c.hosted?.promotion_approval,
    quotaGiB: c.hosted?.quota_bytes ? String(Math.round((c.hosted.quota_bytes / 1024 ** 3) * 1000) / 1000) : '',
    remoteUrl: p?.remote_url ?? '',
    // The server answers Go's long form ("24h0m0s"); the form and YAML show what the wizard took ("24h").
    metadataTtl: shortGoDuration(p?.metadata_ttl ?? ''),
    contentTtl: shortGoDuration(p?.content_ttl ?? ''),
    negativeTtl: shortGoDuration(p?.negative_cache_ttl ?? ''),
    authKind: p?.auth?.kind ?? 'none',
    authUsername: p?.auth?.username ?? '',
    authHeader: p?.auth?.header_name ?? '',
    proxyMode,
    proxyName: http?.proxy_name ?? '',
    proxyUrl: proxyMode === 'url' ? (http?.proxy ?? '') : '',
    caBundle: (http?.ca_bundle ?? '').trimEnd(),
    members: c.group?.members ? [...c.group.members] : [],
    writeMember: c.group?.write_member ?? '',
    cleanupPolicy: c.cleanup_policies?.[0] ?? '',
    scanOnArrival: !!c.scan_on_arrival,
    quarantineCritical: !!c.quarantine_critical,
    licenseDeny: c.license_policy?.deny ? [...c.license_policy.deny] : [],
    licenseAllow: c.license_policy?.allow ? [...c.license_policy.allow] : [],
    licenseUnknownQuarantine: c.license_policy?.unknown === 'quarantine',
    licenseCommercialOnly: !!c.license_policy?.commercial_only,
    anonymousRead: !!c.anonymous_read,
    relatedHosts: p?.related_hosts ? [...p.related_hosts] : [],
    distro: c.scanning?.distro ?? '',
    ...formatFields(c.format ?? {}),
  };
}

/** The form's format settings from a stored config.format; absent keys get the server defaults. */
function formatFields(fmt: Record<string, unknown>): Partial<RepoForm> {
  const depth = fmt.repodata_depth;
  return {
    aptArchitectures: strings(fmt.architectures) ?? [],
    signingKey: fmt.signing_key === 'shared' ? 'shared' : 'repository',
    rpmRepodataDepth: typeof depth === 'number' ? String(depth) : '0',
    mavenSnapshotBuilds: typeof fmt.snapshot_builds_kept === 'number' ? String(fmt.snapshot_builds_kept) : '0',
    mavenVersionPolicy: fmt.version_policy === 'release' || fmt.version_policy === 'snapshot' ? fmt.version_policy : 'mixed',
    mavenLayout: fmt.layout_policy === 'permissive' ? 'permissive' : 'strict',
    mavenSnapshotMaxAge: typeof fmt.snapshot_max_age_days === 'number' ? String(fmt.snapshot_max_age_days) : '0',
    mavenSnapshotRemoveOnRelease: fmt.snapshot_remove_on_release === true,
    // Absent means the default database; an empty list means off.
    goSumdbs: strings(fmt.sumdbs) ?? [...GO_DEFAULT_SUMDBS],
    goSumdbVia: fmt.sumdb_via === 'remote' ? 'remote' : 'database',
    modelPickle: fmt.pickle === 'scan' || fmt.pickle === 'deny' ? fmt.pickle : 'allow',
    hfDenyRemoteCode: fmt.remote_code === 'deny',
    hfDenyGated: fmt.gated === 'deny',
    cargoDownloadUrl: typeof fmt.download_url === 'string' ? fmt.download_url : '',
    remoteKeys: (strings(fmt.remote_keys) ?? []).map((k) => k.trim()).join('\n\n'),
    ...signaturePolicyFields(fmt.signature_policy),
    dockerMirrors: strings(fmt.mirrors) ?? [],
  };
}

/**
 * The PUT body: the form's settings on top of the stored repository, so
 * settings this form does not edit (connector, format-specific options, TLS
 * and timeout overrides, circuit breaker, extra cleanup policies) survive.
 * Name, format, type and blob store are immutable and always sent as stored.
 * Empty secrets are left out: the server keeps the stored ones. Choosing no
 * authentication sends auth: null, which removes stored credentials.
 */
export function toRepositoryUpdate(f: RepoForm, r: Repository, online: boolean = r.online ?? true): RepositoryInput {
  const base = toRepositoryInput({ ...f, name: r.name, format: r.format, type: r.type, blobStore: r.blob_store ?? '' });
  const old = r.config;
  const config = { ...base.config };
  if (old.connector) config.connector = old.connector;
  // The form edits the release of APT and RPM repositories; other settings under scanning stay as stored.
  const scanning = { ...(old.scanning ?? {}) };
  if (hasDistroSetting(r.format, r.type)) {
    delete scanning.distro;
    Object.assign(scanning, base.config.scanning ?? {});
  }
  if (Object.keys(scanning).length) config.scanning = scanning;
  else delete config.scanning;
  // Routing rules are edited in their own panel (PUT .../routing) and kept here.
  if (old.routing) config.routing = old.routing;
  // Keys the form edits for this format and type come from the form; the rest stay as stored.
  const managed = formatSettingKeys(r.format, r.type);
  const format: Record<string, unknown> = { ...(old.format ?? {}) };
  for (const k of managed) delete format[k];
  Object.assign(format, base.config.format ?? {});
  if (Object.keys(format).length) config.format = format;
  else delete config.format;

  const extraPolicies = (old.cleanup_policies ?? []).slice(1);
  const policies = [...new Set([...(f.cleanupPolicy ? [f.cleanupPolicy] : []), ...extraPolicies])];
  if (policies.length) config.cleanup_policies = policies;
  else delete config.cleanup_policies;

  if (config.proxy) {
    const p = { ...config.proxy };
    const op = old.proxy;
    if (op?.circuit_failures !== undefined) p.circuit_failures = op.circuit_failures;
    if (op?.circuit_open_for) p.circuit_open_for = op.circuit_open_for;
    if (op?.offline !== undefined) p.offline = op.offline;
    if (op?.max_concurrent_requests !== undefined) p.max_concurrent_requests = op.max_concurrent_requests;
    // The form edits the outbound proxy and the CA bundle; every other HTTP
    // setting stored (timeouts, connection limits, HTTP/2, TLS checks) stays
    // as it is, also those this form has no field for.
    const oh = op?.http;
    if (oh) {
      const formOwned = new Set(['proxy', 'proxy_name', 'ca_bundle']);
      const kept = Object.fromEntries(Object.entries(oh).filter(([k]) => !formOwned.has(k)));
      if (Object.keys(kept).length) p.http = { ...kept, ...(p.http ?? {}) };
    }
    if (p.auth) {
      const a = { ...p.auth };
      if (!a.password) delete a.password;
      if (!a.token) delete a.token;
      p.auth = a;
    } else if (op?.auth) {
      // A left-out auth keeps the stored credentials; null removes them.
      p.auth = null;
    }
    config.proxy = p;
  }

  const input: RepositoryInput = {
    name: r.name,
    format: r.format,
    type: r.type,
    description: f.description.trim(),
    online,
    config,
  };
  if (r.blob_store) input.blob_store = r.blob_store;
  return input;
}

/** The stored settings as an update body: what the online/offline switch sends. */
export const storedInput = (r: Repository, online: boolean) => toRepositoryUpdate(repoToForm(r), r, online);

/** Whether the form differs from the stored repository. */
export function isDirty(f: RepoForm, r: Repository): boolean {
  const a = toRepositoryUpdate(f, r);
  const b = toRepositoryUpdate(repoToForm(r), r);
  return JSON.stringify(a) !== JSON.stringify(b) || !!f.authPassword || !!f.authToken;
}

/** Whether clients can upload through this repository. */
export const acceptsUploads = (r: Repository) => r.type === 'hosted' || (r.type === 'group' && !!r.config.group?.write_member);

/** The client target for one repository, built from its server-provided URL. */
export const repoClientTarget = (r: Repository, username?: string): ClientTarget => ({
  format: r.format,
  repository: r.name,
  url: r.url,
  type: r.type,
  publishes: acceptsUploads(r),
  anonymousRead: r.config.anonymous_read,
  username,
  plainRegistry: r.format === 'docker' && !!r.config.connector?.http_port && !r.config.connector?.host,
});

/**
 * Copyable client configuration for one repository: how to read from it, and
 * for hosted repositories (and groups with a write member) how to publish.
 * Credentials are placeholders; tokens come from My account.
 */
export function repoClientConfig(r: Repository, username?: string): CodeLine[] {
  return clientLines(repoClientTarget(r, username));
}

/** The form's docker signature policy fields from a stored config.format.signature_policy. */
function signaturePolicyFields(
  v: unknown,
): Pick<RepoForm, 'dockerEnforceSignatures' | 'dockerSignatureKeys' | 'dockerSignatureIdentities' | 'dockerTrustedRoot'> {
  const p = (v && typeof v === 'object' ? v : {}) as { enforce?: unknown; keys?: unknown; identities?: unknown; trusted_root?: unknown };
  return {
    dockerEnforceSignatures: p.enforce === true,
    dockerSignatureKeys: (strings(p.keys) ?? []).map((k) => k.trim()).join('\n\n'),
    dockerSignatureIdentities: signatureIdentitiesText(p.identities),
    dockerTrustedRoot: typeof p.trusted_root === 'string' ? p.trusted_root : '',
  };
}
