import type { ListRepositoriesQuery } from '../api/types';
import type {
  BlobStore,
  Format,
  Repository,
  RepositoryInput,
  RepositoryStatus,
  RepositoryType,
  UpstreamAuth,
  UpstreamBlockedReason,
  WritePolicy,
} from '../api/types';
import { formatBytes, type Tone } from './format';
import { ALL_FORMATS, FORMATS, formatsWith, formatTable } from './formatRegistry';
import { toYaml, YamlComment, type YamlValue } from './yaml';

export { ALL_FORMATS };

/** The repository types a format offers: Hugging Face repositories are Hub proxies only. */
export const typesFor = (format: Format | undefined): RepositoryType[] => (format && FORMATS[format].types) || REPO_TYPES;
export const REPO_TYPES: RepositoryType[] = ['hosted', 'proxy', 'group'];

export const isFormat = (v: unknown): v is Format => ALL_FORMATS.includes(v as Format);
export const isRepoType = (v: unknown): v is RepositoryType => REPO_TYPES.includes(v as RepositoryType);

/** Orders the repository list supports; a leading "-" reverses. */
export type RepoSort = NonNullable<ListRepositoriesQuery['sort']>;
const REPO_SORTS: RepoSort[] = ['name', '-name', 'type', '-type', 'format', '-format', 'last_activity', '-last_activity'];
export const isRepoSort = (v: unknown): v is RepoSort => REPO_SORTS.includes(v as RepoSort);

/** One-line hint under each format in the picker. */
export const FORMAT_HINT: Record<Format, string> = formatTable('hint');

/** Public upstream each proxy starts from; the user can change it. */
export const DEFAULT_REMOTE: Record<Format, string> = formatTable('remote');

/** Formats whose clients can publish through a group (it forwards writes to one hosted member). */
export const GROUP_WRITE_FORMATS: Format[] = formatsWith('groupWrite');

export const TYPE_META: Record<RepositoryType, { label: string; tone: Tone; explain: string; card: string }> = {
  hosted: {
    label: 'Hosted',
    tone: 'info',
    explain: 'Your team publishes here. Packages never leave your servers.',
    card: 'your own packages',
  },
  proxy: {
    label: 'Proxy',
    tone: 'peach',
    explain: 'Caches a public registry so builds stay fast and keep working offline.',
    card: 'cached upstreams',
  },
  group: {
    label: 'Group',
    tone: 'violet',
    explain: 'Combines several repositories behind one URL for clients.',
    card: 'one URL for many',
  },
};

export const STATUS_META: Record<RepositoryStatus, { label: string; tone: 'ok' | 'warn' | 'bad' | 'neutral' }> = {
  online: { label: 'Online', tone: 'ok' },
  slow_upstream: { label: 'Slow upstream', tone: 'warn' },
  blocked: { label: 'Blocked by policy', tone: 'bad' },
  offline: { label: 'Offline', tone: 'neutral' },
};

/** A remote that refuses the proxy's credentials (401 or 403), as opposed to one that cannot be reached. */
export function upstreamAuthProblem(reason: UpstreamBlockedReason | Repository['status_reason'] | undefined): { label: string; hint: string } | null {
  if (reason === 'auth_failed') return { label: 'authentication failed (401)', hint: 'check the proxy credentials' };
  if (reason === 'access_denied') return { label: 'access denied (403)', hint: 'check the proxy credentials' };
  return null;
}

/** The status badge of a repository; a credentials problem, a dead remote and a broken blob store are named as such. */
export function repoStatusMeta(r: Pick<Repository, 'status' | 'status_reason' | 'status_detail'>): {
  label: string;
  tone: 'ok' | 'warn' | 'bad' | 'neutral';
  hint?: string;
} {
  if (r.status === 'blocked') {
    const auth = upstreamAuthProblem(r.status_reason);
    if (auth) return { label: auth.label.charAt(0).toUpperCase() + auth.label.slice(1), tone: 'bad', hint: 'Check the proxy credentials.' };
  }
  if (r.status === 'offline' && r.status_reason === 'upstream_unreachable') {
    return { label: 'Upstream unreachable', tone: 'bad', hint: r.status_detail || 'The last request to the remote failed.' };
  }
  if (r.status === 'offline' && r.status_reason === 'blob_store_unavailable') {
    return { label: 'Storage unavailable', tone: 'bad', hint: r.status_detail || 'The blob store failed its last health check.' };
  }
  return STATUS_META[r.status];
}

export const WRITE_POLICY_LABEL: Record<WritePolicy, string> = {
  allow: 'Allow — re-uploads replace a version',
  allow_once: 'Block — versions are immutable',
  deny: 'Read-only — no uploads',
};

/** Second line under a repository name: its description, else what it points at. */
export function repoSubtitle(r: Repository): string {
  if (r.description) return r.description;
  if (r.type === 'proxy' && r.config.proxy?.remote_url) {
    try {
      return new URL(r.config.proxy.remote_url).host;
    } catch {
      return r.config.proxy.remote_url;
    }
  }
  if (r.type === 'group' && r.config.group?.members.length) return r.config.group.members.join(' + ');
  return '';
}

/** The repository URL as shown in the table: without scheme and host when it is this server's. */
export function displayUrl(url: string, here: string = typeof location !== 'undefined' ? location.host : ''): string {
  if (!/^https?:\/\//.test(url)) return url;
  try {
    const u = new URL(url);
    return u.host === here ? `${u.pathname}${u.search}` : url.replace(/^https?:\/\//, '');
  } catch {
    return url;
  }
}

export function blobStoreOption(b: BlobStore): string {
  const space =
    b.capacity_bytes !== null && b.capacity_bytes !== undefined
      ? `${formatBytes(Math.max(0, b.capacity_bytes - b.used_bytes))} free`
      : `${formatBytes(b.used_bytes)} used`;
  const state = b.state === 'ok' || b.state === 'unknown' ? '' : ` (${b.state.replace('_', ' ')})`;
  return `${b.name} · ${space}${state}`;
}

export const blobStoreWritable = (b: BlobStore) => b.state !== 'read_only' && b.state !== 'unavailable';

/* ---------------------------------------------------------------- form */

export type AuthKind = 'none' | UpstreamAuth['kind'];
/** inherit = platform default proxy; named = proxyName; none = direct; url = a proxy URL (stored before named proxies). */
export type ProxyMode = 'inherit' | 'named' | 'none' | 'url';

export interface RepoForm {
  format: Format | undefined;
  type: RepositoryType | undefined;
  name: string;
  description: string;
  blobStore: string;
  writePolicy: WritePolicy;
  /** Hosted: storage quota in GiB as typed (config.hosted.quota_bytes); empty = none. */
  quotaGiB: string;
  /** Hosted: promotions into it wait for a second person (config.hosted.promotion_approval). */
  promotionApproval: boolean;
  remoteUrl: string;
  metadataTtl: string;
  contentTtl: string;
  negativeTtl: string;
  authKind: AuthKind;
  authUsername: string;
  authPassword: string;
  authToken: string;
  authHeader: string;
  proxyMode: ProxyMode;
  proxyName: string;
  proxyUrl: string;
  caBundle: string;
  members: string[];
  writeMember: string;
  cleanupPolicy: string;
  scanOnArrival: boolean;
  quarantineCritical: boolean;
  /** License policy (config.license_policy): licenses never accepted. */
  licenseDeny: string[];
  /** License policy: when set, the only licenses accepted. */
  licenseAllow: string[];
  /** License policy: quarantine versions that declare no license. */
  licenseUnknownQuarantine: boolean;
  /** License policy: refuse licenses that forbid commercial use. */
  licenseCommercialOnly: boolean;
  anonymousRead: boolean;
  /** Proxy: other hosts the remote links to (config.proxy.related_hosts). */
  relatedHosts: string[];
  /* Format settings (config.format); each applies to one format and type, see formatSettingKeys. */
  /** APT hosted/group: architectures listed besides those of uploaded packages; empty = amd64, arm64. */
  aptArchitectures: string[];
  /** APT and RPM hosted/group: which key signs the metadata. */
  signingKey: SigningKeyChoice;
  /** RPM hosted/group: directory depth that holds repodata/ (0 to 4), as typed. */
  rpmRepodataDepth: string;
  /** Maven hosted: newest timestamped builds kept of each SNAPSHOT (config.format.snapshot_builds_kept), as typed; 0 = all. */
  mavenSnapshotBuilds: string;
  /** Maven: versions accepted (config.format.version_policy). */
  mavenVersionPolicy: 'mixed' | 'release' | 'snapshot';
  /** Maven: permissive also stores files outside the Maven layout, such as sbt plugins in the Ivy layout (config.format.layout_policy). */
  mavenLayout: 'strict' | 'permissive';
  /** Maven hosted: builds older than this many days are deleted (config.format.snapshot_max_age_days), as typed; 0 = off. */
  mavenSnapshotMaxAge: string;
  /** Maven hosted: a SNAPSHOT goes once its release is deployed (config.format.snapshot_remove_on_release). */
  mavenSnapshotRemoveOnRelease: boolean;
  /** Go proxy: checksum databases passed through under sumdb/; empty = off. */
  goSumdbs: string[];
  /** Go proxy: where checksum database requests are forwarded. */
  goSumdbVia: SumdbVia;
  /** Hugging Face and MLflow: model files that run code when loaded (config.format.pickle). */
  modelPickle: PicklePolicy;
  /** Hugging Face: refuse Python files trust_remote_code would run (config.format.remote_code). */
  hfDenyRemoteCode: boolean;
  /** Hugging Face: refuse gated models (config.format.gated). */
  hfDenyGated: boolean;
  /** Cargo proxy: crate download template; empty = the remote's config.json "dl". */
  cargoDownloadUrl: string;
  /** APT, RPM and Maven proxy: the remote's ASCII-armored public keys as pasted (config.format.remote_keys, one entry per block). */
  remoteKeys: string;
  /** Docker hosted/proxy: serve images only with a cosign signature (config.format.signature_policy.enforce). */
  dockerEnforceSignatures: boolean;
  /** Docker hosted/proxy: the cosign public keys (PEM) signatures must verify with. */
  dockerSignatureKeys: string;
  /** Docker hosted/proxy: keyless signers, one per line: the OIDC issuer, a space, the certificate identity; ~ marks a regular expression (signature_policy.identities). */
  dockerSignatureIdentities: string;
  /** Docker hosted/proxy: a custom Sigstore trusted_root.json for keyless signers, as pasted (signature_policy.trusted_root); empty = the public Sigstore. */
  dockerTrustedRoot: string;
  /** Docker proxy: registries asked when the remote is rate limited or down (config.format.mirrors). */
  dockerMirrors: string[];
  /** APT and RPM hosted/proxy: the distribution release advisories are checked in (config.scanning.distro); empty = unknown or detected. */
  distro: string;
}

export type SigningKeyChoice = 'repository' | 'shared';
export type SumdbVia = 'database' | 'remote';
export type PicklePolicy = 'allow' | 'scan' | 'deny';

/** Server defaults (internal/formats/apt, gomod). */
export const APT_DEFAULT_ARCHITECTURES = ['amd64', 'arm64'];
export const GO_DEFAULT_SUMDBS = ['sum.golang.org'];
/** internal/formats/rpm MaxRepodataDepth. */
export const RPM_MAX_REPODATA_DEPTH = 4;
/** Upper bound of a Maven repository's snapshot_builds_kept, as the server checks it. */
export const MAVEN_MAX_SNAPSHOT_BUILDS = 1000;
/** Formats whose hosted and group repositories sign their metadata. */
export const SIGNED_FORMATS: Format[] = ['apt', 'rpm'];

/**
 * The config.format keys the form edits for a format and type. Keys of other
 * types (a stored sumdbs on a hosted Go repository) are left as stored.
 */
export function formatSettingKeys(format: Format | undefined, type: RepositoryType | undefined): string[] {
  if (format === 'apt' && (type === 'hosted' || type === 'group')) return ['architectures', 'signing_key'];
  if (format === 'rpm' && (type === 'hosted' || type === 'group')) return ['repodata_depth', 'signing_key'];
  if (format === 'maven' && type === 'hosted')
    return ['version_policy', 'layout_policy', 'snapshot_builds_kept', 'snapshot_max_age_days', 'snapshot_remove_on_release'];
  if (format === 'maven' && type === 'proxy') return ['version_policy', 'layout_policy', 'remote_keys'];
  if ((format === 'apt' || format === 'rpm') && type === 'proxy') return ['remote_keys'];
  if (format === 'go' && type === 'proxy') return ['sumdbs', 'sumdb_via'];
  if (format === 'cargo' && type === 'proxy') return ['download_url'];
  if (format === 'docker' && type === 'proxy') return ['signature_policy', 'mirrors'];
  if (format === 'docker' && type === 'hosted') return ['signature_policy'];
  if (format === 'huggingface') return ['pickle', 'remote_code', 'gated'];
  if (format === 'mlflow') return ['pickle'];
  return [];
}

/** Formats scanned against the advisories of a distribution release (config.scanning.distro). */
export const DISTRO_FORMATS: Format[] = ['apt', 'rpm'];

/** Whether the form edits config.scanning.distro: APT and RPM repositories that hold packages. */
export function hasDistroSetting(format: Format | undefined, type: RepositoryType | undefined): boolean {
  return !!format && DISTRO_FORMATS.includes(format) && (type === 'hosted' || type === 'proxy');
}

/** OSV distribution ecosystems per format (internal/core DistroFamilies) and the common releases (internal/scanning Releases). */
export const DISTRO_FAMILIES: Partial<Record<Format, string[]>> = {
  apt: ['Debian', 'Ubuntu'],
  rpm: ['AlmaLinux', 'Mageia', 'openSUSE', 'Red Hat', 'Rocky Linux', 'SUSE'],
};
export const DISTRO_RELEASES: Partial<Record<Format, string[]>> = {
  apt: ['Debian:11', 'Debian:12', 'Debian:13', 'Ubuntu:20.04:LTS', 'Ubuntu:22.04:LTS', 'Ubuntu:24.04:LTS', 'Ubuntu:26.04:LTS'],
  rpm: [
    'AlmaLinux:8',
    'AlmaLinux:9',
    'AlmaLinux:10',
    'Rocky Linux:8',
    'Rocky Linux:9',
    'Rocky Linux:10',
    'Red Hat:enterprise_linux:8::baseos',
    'Red Hat:enterprise_linux:8::appstream',
    'Red Hat:enterprise_linux:9::baseos',
    'Red Hat:enterprise_linux:9::appstream',
  ],
};

/** Why a scanning.distro value is refused, as the server checks it; null when valid or empty. */
export function distroError(format: Format | undefined, d: string): string | null {
  if (!d) return null;
  const families = (format && DISTRO_FAMILIES[format]) || [];
  if (d.trim() !== d || d.length > 100 || !/^[A-Za-z][A-Za-z0-9 ._+-]*(:[A-Za-z0-9 ._+-]*)*$/.test(d)) {
    return 'Use an OSV ecosystem such as Debian:12 or Rocky Linux:9.';
  }
  const [base = '', ...rest] = d.split(':');
  if (!families.some((f) => f.toLowerCase() === base.toLowerCase())) return `Use one of ${families.join(', ')}.`;
  if (!rest.join(':').replace(/[: ]/g, '')) return `Add the release, e.g. ${base}:${base === 'Debian' ? '12' : '9'}.`;
  return null;
}

/** Formats whose proxies get the related hosts field (the others keep what is stored). */
export const RELATED_HOSTS_FORMATS: Format[] = formatsWith('relatedHosts');

export function initialRepoForm(format?: Format, type?: RepositoryType): RepoForm {
  return {
    format,
    type,
    name: '',
    description: '',
    blobStore: '',
    writePolicy: format === 'docker' ? 'allow' : 'allow_once',
    quotaGiB: '',
    promotionApproval: false,
    remoteUrl: format ? DEFAULT_REMOTE[format] : '',
    metadataTtl: '24h',
    contentTtl: '0s',
    negativeTtl: '10m',
    authKind: 'none',
    authUsername: '',
    authPassword: '',
    authToken: '',
    authHeader: '',
    proxyMode: 'inherit',
    proxyName: '',
    proxyUrl: '',
    caBundle: '',
    members: [],
    writeMember: '',
    cleanupPolicy: '',
    scanOnArrival: true,
    quarantineCritical: true,
    licenseDeny: [],
    licenseAllow: [],
    licenseUnknownQuarantine: false,
    licenseCommercialOnly: false,
    anonymousRead: false,
    relatedHosts: [],
    aptArchitectures: [],
    signingKey: 'repository',
    rpmRepodataDepth: '0',
    mavenSnapshotBuilds: '0',
    mavenVersionPolicy: 'mixed',
    mavenLayout: 'strict',
    mavenSnapshotMaxAge: '0',
    mavenSnapshotRemoveOnRelease: false,
    goSumdbs: [...GO_DEFAULT_SUMDBS],
    goSumdbVia: 'database',
    modelPickle: 'allow',
    hfDenyRemoteCode: false,
    hfDenyGated: false,
    cargoDownloadUrl: '',
    remoteKeys: '',
    dockerEnforceSignatures: false,
    dockerSignatureKeys: '',
    dockerSignatureIdentities: '',
    dockerTrustedRoot: '',
    dockerMirrors: [],
    distro: '',
  };
}

export const NAME_PATTERN = /^[a-z0-9][a-z0-9-]{1,62}$/;
/** Go duration strings as the server parses them ("24h", "1h30m", "90s", "0s"). */
const DURATION = /^(?:0|(?:\d+(?:\.\d+)?(?:ns|us|µs|ms|s|m|h))+)$/;

export type RepoFormField =
  | 'format'
  | 'type'
  | 'name'
  | 'blobStore'
  | 'remoteUrl'
  | 'metadataTtl'
  | 'contentTtl'
  | 'negativeTtl'
  | 'authUsername'
  | 'authPassword'
  | 'authToken'
  | 'authHeader'
  | 'proxyName'
  | 'proxyUrl'
  | 'caBundle'
  | 'members'
  | 'writeMember'
  | 'relatedHosts'
  | 'quotaGiB'
  | 'licenseDeny'
  | 'licenseAllow'
  | 'aptArchitectures'
  | 'rpmRepodataDepth'
  | 'mavenSnapshotBuilds'
  | 'mavenSnapshotMaxAge'
  | 'mavenVersionPolicy'
  | 'goSumdbs'
  | 'cargoDownloadUrl'
  | 'remoteKeys'
  | 'dockerSignatureKeys'
  | 'dockerSignatureIdentities'
  | 'dockerTrustedRoot'
  | 'dockerMirrors'
  | 'distro';

export type RepoFormErrors = Partial<Record<RepoFormField, string>>;

function isUrl(s: string, schemes: string[]): boolean {
  try {
    const u = new URL(s);
    return schemes.includes(u.protocol) && !!u.host;
  } catch {
    return false;
  }
}

/** Debian architecture names (internal/formats/apt archRE); "all" is not listed. */
const DEBIAN_ARCH = /^[a-z0-9][a-z0-9-]*$/;

/** A checksum database name as internal/formats/gomod validSumDBName accepts it. */
function validSumdbName(s: string): boolean {
  return s.length > 0 && s.length <= 253 && !s.startsWith('.') && !s.endsWith('.') && !s.includes('..') && /^[a-z0-9.-]+$/.test(s);
}

/** A related_hosts entry as core.ValidateHostPattern accepts it: host, host:port or .domain. */
export function validHostPattern(p: string): boolean {
  if (/[/?#@ *]/.test(p)) return false;
  let h = p.replace(/^\./, '');
  const m = /^(.*):([^:]*)$/.exec(h);
  if (m && !p.startsWith('.')) {
    const port = Number(m[2]);
    if (!/^\d+$/.test(m[2]!) || port < 1 || port > 65535) return false;
    h = m[1]!;
  }
  return h !== '' && !/[/?#@ *:]/.test(h) && !h.startsWith('.');
}

/** The cargo download_url markers (internal/formats/cargo dlMarkers). */
const CARGO_MARKERS = ['{crate}', '{version}', '{prefix}', '{lowerprefix}', '{sha256-checksum}'];

/** Whether a cargo download template expands to an absolute http(s) URL. */
function validDownloadTemplate(t: string): boolean {
  let probe = t;
  for (const m of CARGO_MARKERS) probe = probe.split(m).join('probe');
  return isUrl(probe, ['http:', 'https:']);
}

/** A URL's scheme, host and port (default port explicit); '' when it does not parse. */
function urlOrigin(s: string): string {
  try {
    const u = new URL(s.trim());
    return `${u.protocol}//${u.hostname}:${u.port || (u.protocol === 'https:' ? '443' : u.protocol === 'http:' ? '80' : '')}`;
  } catch {
    return '';
  }
}

/**
 * Whether the remote address moves to another scheme, host or port than the
 * stored one: the server then never reuses the stored secret.
 */
export function remoteMoved(f: RepoForm, storedRemoteUrl: string | undefined): boolean {
  return !!storedRemoteUrl && urlOrigin(f.remoteUrl) !== urlOrigin(storedRemoteUrl);
}

/**
 * Whether the server already holds the upstream secret for the form's
 * credentials: it keeps a stored password or token when an update leaves it
 * empty, the kind, username and header name are unchanged and the remote
 * stays on the same host.
 */
export function secretStored(f: RepoForm, stored: UpstreamAuth | null | undefined, storedRemoteUrl?: string): boolean {
  return (
    !!stored &&
    stored.kind === f.authKind &&
    (stored.username ?? '') === f.authUsername.trim() &&
    (stored.header_name ?? '') === f.authHeader.trim() &&
    !remoteMoved(f, storedRemoteUrl)
  );
}

/** Client-side checks that mirror the server's; the server stays the authority. */
export function validateRepoForm(
  f: RepoForm,
  ctx: {
    memberTypes?: ReadonlyMap<string, RepositoryType>;
    storedAuth?: UpstreamAuth | null;
    storedRemoteUrl?: string;
    /** The user cannot list blob stores: no store means the server's default one. */
    defaultBlobStore?: boolean;
  } = {},
): RepoFormErrors {
  const keepSecret = secretStored(f, ctx.storedAuth, ctx.storedRemoteUrl);
  // A stored secret is not sent to a new host: it must be entered again.
  const again = !!ctx.storedAuth && remoteMoved(f, ctx.storedRemoteUrl) ? ' again: it is not sent to a new host' : '';
  const e: RepoFormErrors = {};
  if (!f.format) e.format = 'Pick a format.';
  if (!f.type) e.type = 'Pick how the repository behaves.';
  if (!f.name) e.name = 'Enter a name.';
  else if (!NAME_PATTERN.test(f.name)) {
    e.name = 'Use 2–63 lowercase letters, digits and dashes, starting with a letter or digit.';
  }
  if (f.type && f.type !== 'group' && !f.blobStore && !ctx.defaultBlobStore) e.blobStore = 'Choose where the bytes are kept.';

  if (f.type === 'proxy') {
    if (!f.remoteUrl.trim()) e.remoteUrl = 'Enter the address of the registry to cache.';
    else if (!isUrl(f.remoteUrl.trim(), ['http:', 'https:'])) e.remoteUrl = 'Use an absolute http:// or https:// address.';
    for (const k of ['metadataTtl', 'contentTtl', 'negativeTtl'] as const) {
      if (f[k].trim() && !DURATION.test(f[k].trim())) e[k] = 'Use a duration like 30m, 24h or 1h30m.';
    }
    if (f.authKind === 'basic') {
      if (!f.authUsername.trim()) e.authUsername = 'Enter the upstream username.';
      if (!f.authPassword && !keepSecret) e.authPassword = `Enter the upstream password${again}.`;
    }
    if (f.authKind === 'bearer' && !f.authToken && !keepSecret) e.authToken = `Enter the token${again}.`;
    if (f.authKind === 'header') {
      if (!/^[A-Za-z0-9-]+$/.test(f.authHeader.trim())) e.authHeader = 'Enter a header name such as Private-Token.';
      if (!f.authToken && !keepSecret) e.authToken = `Enter the header value${again}.`;
    }
    if (f.proxyMode === 'named' && !f.proxyName) e.proxyName = 'Pick a proxy.';
    if (f.proxyMode === 'url' && !isUrl(f.proxyUrl.trim(), ['http:', 'https:', 'socks5:'])) {
      e.proxyUrl = 'Use an http://, https:// or socks5:// proxy address.';
    }
    if (f.caBundle.trim() && !f.caBundle.includes('-----BEGIN CERTIFICATE-----')) {
      e.caBundle = 'Paste PEM certificates (-----BEGIN CERTIFICATE----- …).';
    }
  }

  const badLicense = (l: string) => !l.trim() || /[\s()]/.test(l) || l.length > 256;
  if (f.type === 'hosted' && f.quotaGiB.trim()) {
    const gib = Number(f.quotaGiB.trim());
    // Above 8 EiB the byte count no longer fits the server's int64.
    if (!(gib > 0) || !Number.isFinite(gib) || gib * 1024 ** 3 > Number.MAX_SAFE_INTEGER) e.quotaGiB = 'Use a size in GiB, such as 500 or 0.5; leave it empty for no quota.';
  }
  // A group has no license policy (its members do): fields hidden for it
  // are not checked.
  if (f.type !== 'group' && f.licenseDeny.some(badLicense)) e.licenseDeny = 'Use SPDX identifiers such as AGPL-3.0-only; * matches any characters.';
  if (f.type !== 'group' && f.licenseAllow.some(badLicense)) e.licenseAllow = 'Use SPDX identifiers such as MIT or BSD-*; * matches any characters.';
  if (f.type === 'proxy' && f.relatedHosts.some((h) => !validHostPattern(h))) {
    e.relatedHosts = 'Use host names, host:port or .domain (no scheme or path).';
  }

  const keys = formatSettingKeys(f.format, f.type);
  if (keys.includes('architectures')) {
    if (f.aptArchitectures.includes('all')) {
      e.aptArchitectures = 'Leave out "all": Architecture: all packages are listed under every architecture.';
    } else if (f.aptArchitectures.some((a) => !DEBIAN_ARCH.test(a))) {
      e.aptArchitectures = 'Use Debian architecture names such as amd64, arm64 or i386.';
    }
  }
  if (keys.includes('repodata_depth')) {
    const d = f.rpmRepodataDepth.trim();
    if (!/^\d+$/.test(d) || Number(d) > RPM_MAX_REPODATA_DEPTH) e.rpmRepodataDepth = `Enter a whole number from 0 to ${RPM_MAX_REPODATA_DEPTH}.`;
  }
  if (keys.includes('snapshot_builds_kept')) {
    const n = f.mavenSnapshotBuilds.trim();
    if (!/^\d+$/.test(n) || Number(n) > MAVEN_MAX_SNAPSHOT_BUILDS) e.mavenSnapshotBuilds = `Enter a whole number from 0 (keep all) to ${MAVEN_MAX_SNAPSHOT_BUILDS}.`;
  }
  if (keys.includes('snapshot_max_age_days')) {
    const n = f.mavenSnapshotMaxAge.trim();
    if (!/^\d+$/.test(n) || Number(n) > 36500) e.mavenSnapshotMaxAge = 'Enter a whole number of days, 0 to turn it off.';
  }
  if (keys.includes('sumdbs') && f.goSumdbs.some((d) => !validSumdbName(d))) {
    e.goSumdbs = 'Use host names in lowercase, such as sum.golang.org.';
  }
  if (keys.includes('download_url') && f.cargoDownloadUrl.trim() && !validDownloadTemplate(f.cargoDownloadUrl.trim())) {
    e.cargoDownloadUrl = 'Use an absolute http:// or https:// address.';
  }
  if (keys.includes('signature_policy')) {
    const ids = signatureIdentities(f.dockerSignatureIdentities);
    const msg = signatureKeysError(f.dockerSignatureKeys, f.dockerEnforceSignatures && !(ids.identities.length > 0));
    if (msg) e.dockerSignatureKeys = msg;
    if (ids.error) e.dockerSignatureIdentities = ids.error;
    const root = trustedRootError(f.dockerTrustedRoot, ids.identities.length > 0);
    if (root) e.dockerTrustedRoot = root;
  }
  if (keys.includes('mirrors') && f.dockerMirrors.some((m) => !/^https?:\/\/[^/@\s?#]+(\/[^\s?#@]*)?$/.test(m))) {
    e.dockerMirrors = 'Use registry URLs such as https://mirror.gcr.io (no credentials).';
  }
  if (keys.includes('remote_keys')) {
    const msg = remoteKeysError(f.remoteKeys);
    if (msg) e.remoteKeys = msg;
  }

  if (hasDistroSetting(f.format, f.type)) {
    const msg = distroError(f.format, f.distro.trim());
    if (msg) e.distro = msg;
  }

  if (f.type === 'group') {
    if (f.members.length === 0) e.members = 'Add at least one member repository.';
    if (f.writeMember) {
      if (!f.members.includes(f.writeMember)) e.writeMember = 'The write member must be one of the members.';
      else if (ctx.memberTypes && ctx.memberTypes.get(f.writeMember) !== 'hosted') {
        e.writeMember = 'Writes can only go to a hosted member.';
      }
    }
  }
  return e;
}

/**
 * The config.format values the form sets for its format and type; defaults are
 * left out, so the server applies them (and an untouched form stays empty).
 */
export function formatSettings(f: RepoForm): Record<string, unknown> {
  const keys = formatSettingKeys(f.format, f.type);
  const out: Record<string, unknown> = {};
  if (keys.includes('architectures') && f.aptArchitectures.length) out.architectures = [...f.aptArchitectures];
  if (keys.includes('signing_key') && f.signingKey === 'shared') out.signing_key = 'shared';
  if (keys.includes('repodata_depth')) {
    const d = Number(f.rpmRepodataDepth.trim());
    if (Number.isInteger(d) && d > 0) out.repodata_depth = d;
  }
  if (keys.includes('snapshot_builds_kept')) {
    const n = Number(f.mavenSnapshotBuilds.trim());
    if (Number.isInteger(n) && n > 0) out.snapshot_builds_kept = n;
  }
  if (keys.includes('version_policy') && f.mavenVersionPolicy !== 'mixed') out.version_policy = f.mavenVersionPolicy;
  if (keys.includes('layout_policy') && f.mavenLayout === 'permissive') out.layout_policy = 'permissive';
  if (keys.includes('snapshot_max_age_days')) {
    const n = Number(f.mavenSnapshotMaxAge.trim());
    if (Number.isInteger(n) && n > 0) out.snapshot_max_age_days = n;
  }
  if (keys.includes('snapshot_remove_on_release') && f.mavenSnapshotRemoveOnRelease) out.snapshot_remove_on_release = true;
  if (keys.includes('sumdbs') && JSON.stringify(f.goSumdbs) !== JSON.stringify(GO_DEFAULT_SUMDBS)) out.sumdbs = [...f.goSumdbs];
  if (keys.includes('sumdb_via') && f.goSumdbVia === 'remote') out.sumdb_via = 'remote';
  if (keys.includes('pickle') && f.modelPickle !== 'allow') out.pickle = f.modelPickle;
  if (keys.includes('remote_code') && f.hfDenyRemoteCode) out.remote_code = 'deny';
  if (keys.includes('gated') && f.hfDenyGated) out.gated = 'deny';
  if (keys.includes('download_url') && f.cargoDownloadUrl.trim()) out.download_url = f.cargoDownloadUrl.trim();
  if (keys.includes('remote_keys')) {
    const blocks = armoredKeyBlocks(f.remoteKeys).blocks;
    if (blocks.length) out.remote_keys = blocks;
  }
  if (keys.includes('mirrors') && f.dockerMirrors.length) out.mirrors = [...f.dockerMirrors];
  if (keys.includes('signature_policy')) {
    const pems = pemPublicKeys(f.dockerSignatureKeys).blocks;
    const { identities } = signatureIdentities(f.dockerSignatureIdentities);
    const root = f.dockerTrustedRoot.trim();
    if (f.dockerEnforceSignatures || pems.length || identities.length) {
      out.signature_policy = {
        enforce: f.dockerEnforceSignatures,
        ...(pems.length ? { keys: pems } : {}),
        ...(identities.length ? { identities } : {}),
        ...(root && identities.length ? { trusted_root: root } : {}),
      };
    }
  }
  return out;
}

const PEM_PUBLIC_KEY = /-----BEGIN PUBLIC KEY-----[\s\S]*?-----END PUBLIC KEY-----/g;

/** The PEM public keys (cosign.pub) in pasted text, one entry each. */
export function pemPublicKeys(text: string): { blocks: string[]; stray: boolean } {
  const blocks = [...text.matchAll(PEM_PUBLIC_KEY)].map((m) => m[0] + '\n');
  const stray = text.replace(PEM_PUBLIC_KEY, '').trim() !== '';
  return { blocks, stray };
}

/** What is wrong with the pasted cosign keys; null when they are fine. */
export function signatureKeysError(text: string, enforce: boolean): string | null {
  if (/PRIVATE KEY-----/.test(text)) return 'This is a private key. Paste the public key (cosign.pub) only.';
  const { blocks, stray } = pemPublicKeys(text);
  if (stray) return 'Paste PEM public keys (-----BEGIN PUBLIC KEY----- … -----END PUBLIC KEY-----), as in cosign.pub.';
  if (enforce && blocks.length === 0) return 'Add the public key that signs your images (cosign.pub), or a keyless signer.';
  return null;
}

/**
 * What is wrong with a pasted Sigstore trusted_root.json; null when it is
 * empty or a JSON object. The server checks it is a trusted root. It is only
 * used for keyless signers, so it needs at least one.
 */
export function trustedRootError(text: string, hasSigners: boolean): string | null {
  const t = text.trim();
  if (!t) return null;
  let v: unknown;
  try {
    v = JSON.parse(t);
  } catch {
    return 'This is not valid JSON. Paste the whole trusted_root.json file.';
  }
  if (!v || typeof v !== 'object' || Array.isArray(v)) return 'Paste the trusted_root.json file: a JSON object.';
  if (!hasSigners) return 'A trusted root is only used for keyless signers. Add a signer above, or clear this field.';
  return null;
}

/** A keyless signer of a docker signature policy (config.format.signature_policy.identities). */
export interface SignatureIdentity {
  issuer?: string;
  issuer_regexp?: string;
  subject?: string;
  subject_regexp?: string;
}

/**
 * The keyless signers in the identities text: one per line, the OIDC issuer,
 * blank space, then the certificate identity (a workflow URL or an email);
 * either starting with ~ is a regular expression. Blank lines and lines
 * starting with # are skipped.
 */
export function signatureIdentities(text: string): { identities: SignatureIdentity[]; error: string | null } {
  const identities: SignatureIdentity[] = [];
  for (const raw of text.split('\n')) {
    const line = raw.trim();
    if (!line || line.startsWith('#')) continue;
    const parts = line.split(/\s+/);
    if (parts.length !== 2) {
      return { identities, error: 'Write each signer as the issuer, a space, then the identity, such as https://token.actions.githubusercontent.com ~^https://github.com/acme/' };
    }
    const id: SignatureIdentity = {};
    for (const [i, v] of parts.entries()) {
      const regexp = v.startsWith('~');
      const value = regexp ? v.slice(1) : v;
      if (!value) return { identities, error: 'A ~ needs a regular expression after it.' };
      if (regexp) {
        try {
          new RegExp(value);
        } catch {
          return { identities, error: `"${value}" is not a valid regular expression.` };
        }
      }
      if (i === 0) id[regexp ? 'issuer_regexp' : 'issuer'] = value;
      else id[regexp ? 'subject_regexp' : 'subject'] = value;
    }
    identities.push(id);
  }
  if (identities.length > 50) return { identities, error: 'Up to 50 signers.' };
  return { identities, error: null };
}

/** The identities text for stored signature_policy.identities. */
export function signatureIdentitiesText(v: unknown): string {
  if (!Array.isArray(v)) return '';
  return v
    .filter((x): x is SignatureIdentity => !!x && typeof x === 'object')
    .map((x) => `${x.issuer_regexp ? `~${x.issuer_regexp}` : (x.issuer ?? '')} ${x.subject_regexp ? `~${x.subject_regexp}` : (x.subject ?? '')}`.trim())
    .join('\n');
}

const ARMORED_PUBLIC_KEY = /-----BEGIN PGP PUBLIC KEY BLOCK-----[\s\S]*?-----END PGP PUBLIC KEY BLOCK-----/g;

/**
 * The ASCII-armored public key blocks in pasted text, each one entry of
 * remote_keys (a block may hold several keys, as `gpg --export --armor`
 * writes a keyring), and whether anything but blank space lies outside them.
 */
export function armoredKeyBlocks(text: string): { blocks: string[]; stray: boolean } {
  const blocks = [...text.matchAll(ARMORED_PUBLIC_KEY)].map((m) => m[0]);
  const stray = text.replace(ARMORED_PUBLIC_KEY, '').trim() !== '';
  return { blocks, stray };
}

/**
 * What is wrong with pasted remote keys; null when they are empty or hold
 * armored public keys. Text around the blocks is allowed: an Apache KEYS
 * file has "pub" lines and comments between its keys.
 */
export function remoteKeysError(text: string): string | null {
  if (!text.trim()) return null;
  if (/-----BEGIN PGP PRIVATE KEY BLOCK-----/.test(text)) return 'This is a private key. Paste the remote’s public keys only.';
  const { blocks } = armoredKeyBlocks(text);
  if (blocks.length === 0)
    return 'Paste ASCII-armored public keys (-----BEGIN PGP PUBLIC KEY BLOCK----- … -----END PGP PUBLIC KEY BLOCK-----), as gpg --export --armor writes them, or a project’s KEYS file.';
  return null;
}

/** The request body for POST /repositories. Secrets are included; never log it. */
export function toRepositoryInput(f: RepoForm): RepositoryInput {
  const format = f.format ?? 'raw';
  const type = f.type ?? 'hosted';
  const input: RepositoryInput = {
    name: f.name,
    format,
    type,
    online: true,
    config: {
      anonymous_read: f.anonymousRead,
      scan_on_arrival: f.scanOnArrival,
      quarantine_critical: f.quarantineCritical,
    },
  };
  if (f.description.trim()) input.description = f.description.trim();
  // Without a store the server uses its default one (hosted and proxy repositories).
  if (type !== 'group' && f.blobStore) input.blob_store = f.blobStore;
  if (f.cleanupPolicy) input.config.cleanup_policies = [f.cleanupPolicy];
  // Group repositories hold no versions of their own: their members' policies apply.
  if (type !== 'group' && (f.licenseDeny.length || f.licenseAllow.length || f.licenseUnknownQuarantine || f.licenseCommercialOnly)) {
    const lp: NonNullable<RepositoryInput['config']['license_policy']> = {
      unknown: f.licenseUnknownQuarantine ? 'quarantine' : 'allow',
      commercial_only: f.licenseCommercialOnly,
    };
    if (f.licenseDeny.length) lp.deny = [...f.licenseDeny];
    if (f.licenseAllow.length) lp.allow = [...f.licenseAllow];
    input.config.license_policy = lp;
  }

  if (type === 'hosted') {
    input.config.hosted = { write_policy: f.writePolicy };
    const gib = Number(f.quotaGiB.trim());
    if (f.quotaGiB.trim() && gib > 0) input.config.hosted.quota_bytes = Math.round(gib * 1024 ** 3);
    if (f.promotionApproval) input.config.hosted.promotion_approval = true;
  }
  if (type === 'proxy') {
    const proxy: NonNullable<RepositoryInput['config']['proxy']> = { remote_url: f.remoteUrl.trim() };
    if (f.metadataTtl.trim()) proxy.metadata_ttl = f.metadataTtl.trim();
    if (f.contentTtl.trim()) proxy.content_ttl = f.contentTtl.trim();
    if (f.negativeTtl.trim()) proxy.negative_cache_ttl = f.negativeTtl.trim();
    if (f.authKind === 'basic') proxy.auth = { kind: 'basic', username: f.authUsername.trim(), password: f.authPassword };
    if (f.authKind === 'bearer') proxy.auth = { kind: 'bearer', token: f.authToken };
    if (f.authKind === 'header') proxy.auth = { kind: 'header', header_name: f.authHeader.trim(), token: f.authToken };
    const http: NonNullable<typeof proxy.http> = {};
    if (f.proxyMode === 'none') http.proxy = 'none';
    if (f.proxyMode === 'named') http.proxy_name = f.proxyName;
    if (f.proxyMode === 'url') http.proxy = f.proxyUrl.trim();
    if (f.caBundle.trim()) http.ca_bundle = f.caBundle.trim() + '\n';
    if (Object.keys(http).length) proxy.http = http;
    if (f.relatedHosts.length) proxy.related_hosts = [...f.relatedHosts];
    input.config.proxy = proxy;
  }
  if (type === 'group') {
    input.config.group = { members: [...f.members] };
    if (f.writeMember && GROUP_WRITE_FORMATS.includes(format)) input.config.group.write_member = f.writeMember;
  }
  const settings = formatSettings(f);
  if (Object.keys(settings).length) input.config.format = settings;
  if (hasDistroSetting(format, type) && f.distro.trim()) input.config.scanning = { distro: f.distro.trim() };
  return input;
}

/** Replaces credentials in a URL's userinfo, as the server does when it returns a config. */
function redactUrl(s: string): string {
  try {
    const u = new URL(s);
    if (!u.username && !u.password) return s;
    u.username = u.username ? 'xxxxx' : '';
    u.password = u.password ? 'xxxxx' : '';
    return u.toString();
  } catch {
    return s;
  }
}

/**
 * The same configuration as YAML, in the shape POST /repositories accepts with
 * Content-Type application/yaml. Write-only secrets are left out and marked.
 */
export function repositoryYaml(input: RepositoryInput, chosen: { format: boolean; type: boolean } = { format: true, type: true }): string {
  const { config } = input;
  const cfg: { [k: string]: YamlValue | undefined } = {};
  if (chosen.type && config.hosted)
    cfg.hosted = {
      write_policy: config.hosted.write_policy ?? 'allow',
      quota_bytes: config.hosted.quota_bytes || undefined,
      promotion_approval: config.hosted.promotion_approval || undefined,
    };
  if (chosen.type && config.proxy) {
    const p = config.proxy;
    const proxy: { [k: string]: YamlValue | undefined } = {
      remote_url: redactUrl(p.remote_url),
      metadata_ttl: p.metadata_ttl,
      content_ttl: p.content_ttl,
      negative_cache_ttl: p.negative_cache_ttl,
    };
    if (p.auth) {
      const a = p.auth;
      proxy.auth = {
        kind: a.kind,
        username: a.username,
        header_name: a.header_name,
        _secret: new YamlComment(`${a.kind === 'basic' ? 'password' : 'token'}: write-only, not shown`),
      };
    }
    if (p.http) {
      proxy.http = { proxy: p.http.proxy ? redactUrl(p.http.proxy) : undefined, proxy_name: p.http.proxy_name, ca_bundle: p.http.ca_bundle };
    }
    if (p.related_hosts?.length) proxy.related_hosts = p.related_hosts;
    cfg.proxy = proxy;
  }
  if (chosen.type && config.group) cfg.group = { members: config.group.members, write_member: config.group.write_member };
  cfg.anonymous_read = config.anonymous_read ?? false;
  cfg.scan_on_arrival = config.scan_on_arrival ?? false;
  cfg.quarantine_critical = config.quarantine_critical ?? false;
  if (config.scanning?.distro) cfg.scanning = { distro: config.scanning.distro };
  if (config.license_policy) {
    const lp = config.license_policy;
    cfg.license_policy = { deny: lp.deny?.length ? lp.deny : undefined, allow: lp.allow?.length ? lp.allow : undefined, unknown: lp.unknown, commercial_only: lp.commercial_only || undefined };
  }
  if (config.cleanup_policies?.length) cfg.cleanup_policies = config.cleanup_policies;
  if (config.format && Object.keys(config.format).length) cfg.format = config.format as { [k: string]: YamlValue };
  if (config.routing) {
    const r = config.routing;
    const routing: { [k: string]: YamlValue | undefined } = {};
    if (r.allow?.length) routing.allow = r.allow;
    if (r.block?.length) routing.block = r.block;
    const members = (r.members ?? [])
      .filter((m) => m.exclusive?.length || m.block?.length)
      .map((m) => ({ member: m.member, exclusive: m.exclusive?.length ? m.exclusive : undefined, block: m.block?.length ? m.block : undefined }));
    if (members.length) routing.members = members;
    if (Object.keys(routing).length) cfg.routing = routing;
  }

  return toYaml({
    name: input.name || '<name>',
    format: chosen.format ? input.format : '<format>',
    type: chosen.type ? input.type : '<type>',
    description: input.description,
    blob_store: input.blob_store || undefined,
    online: input.online ?? true,
    config: cfg,
  });
}

/** Client URL the server will build, assuming its base URL is this page's origin. */
export function previewUrl(format: Format | undefined, name: string, origin: string): string {
  const n = name || '<name>';
  if (format === 'docker') return `${new URL(origin).host}/${n}`;
  return `${origin.replace(/\/$/, '')}/repository/${n}/`;
}
