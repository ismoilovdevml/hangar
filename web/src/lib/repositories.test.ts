import { describe, expect, it } from 'vitest';
import { armoredKeyBlocks, initialRepoForm, remoteKeysError, repoStatusMeta, repositoryYaml, toRepositoryInput, validateRepoForm, type RepoForm } from './repositories';
import { toYaml, YamlComment } from './yaml';

const form = (patch: Partial<RepoForm>): RepoForm => ({ ...initialRepoForm('npm', 'hosted'), name: 'npm-internal', blobStore: 'fs-local', ...patch });

describe('repository form rules', () => {
  it('accepts a complete hosted repository', () => {
    expect(validateRepoForm(form({}))).toEqual({});
  });

  it('checks the name pattern the server enforces', () => {
    expect(validateRepoForm(form({ name: 'a' })).name).toMatch(/2–63/);
    expect(validateRepoForm(form({ name: '-npm' })).name).toBeDefined();
    expect(validateRepoForm(form({ name: 'NPM' })).name).toBeDefined();
    expect(validateRepoForm(form({ name: 'x'.repeat(64) })).name).toBeDefined();
    expect(validateRepoForm(form({ name: '9-lives' })).name).toBeUndefined();
  });

  it('accepts Go durations only', () => {
    const proxy = (ttl: string) => validateRepoForm(form({ type: 'proxy', metadataTtl: ttl })).metadataTtl;
    for (const ok of ['0', '0s', '90s', '1h30m', '24h', '1.5h', '500ms']) expect(proxy(ok)).toBeUndefined();
    for (const bad of ['7d', '1 h', 'h', '24']) expect(proxy(bad)).toBeDefined();
  });

  it('allows writes through a group only to a hosted member', () => {
    const types = new Map([['npm-internal', 'hosted'], ['npmjs-proxy', 'proxy']] as const);
    const g = (writeMember: string) =>
      validateRepoForm(form({ type: 'group', name: 'npm-all', members: ['npm-internal', 'npmjs-proxy'], writeMember }), { memberTypes: types });
    expect(g('npm-internal').writeMember).toBeUndefined();
    expect(g('npmjs-proxy').writeMember).toBe('Writes can only go to a hosted member.');
    expect(g('other').writeMember).toBe('The write member must be one of the members.');
  });

  it('only sends a write member for formats that publish through groups', () => {
    const f = form({ format: 'raw', type: 'group', name: 'raw-all', members: ['a'], writeMember: 'a' });
    expect(toRepositoryInput(f).config.group).toEqual({ members: ['a'] });
    const pypi = form({ format: 'pypi', type: 'group', name: 'pypi-all', members: ['a'], writeMember: 'a' });
    expect(toRepositoryInput(pypi).config.group).toEqual({ members: ['a'], write_member: 'a' });
    const maven = form({ format: 'maven', type: 'group', name: 'maven-all', members: ['a'], writeMember: 'a' });
    expect(toRepositoryInput(maven).config.group).toEqual({ members: ['a'], write_member: 'a' });
  });
});

describe('YAML preview', () => {
  it('quotes strings a YAML reader would take for something else', () => {
    expect(toYaml({ a: 'yes', b: '1.0', c: '24h', d: '', e: '#x', f: 'a: b', g: '2026-01-01', h: 'npm-proxy', i: '0755' })).toBe(
      'a: "yes"\nb: "1.0"\nc: 24h\nd: ""\ne: "#x"\nf: "a: b"\ng: "2026-01-01"\nh: npm-proxy\ni: "0755"\n',
    );
  });

  it('writes lists, nested maps, comments and literal blocks', () => {
    expect(toYaml({ m: ['a', 'n'], e: [], nested: { k: true, c: new YamlComment('note') }, pem: 'L1\nL2\n' })).toBe(
      'm:\n  - a\n  - "n"\ne: []\nnested:\n  k: true\n  # note\npem: |\n  L1\n  L2\n',
    );
  });

  it('describes the repository in the shape the API accepts, without secrets', () => {
    const f = form({
      type: 'proxy',
      name: 'npm-proxy',
      remoteUrl: 'https://user:pw@registry.example/npm',
      authKind: 'basic',
      authUsername: 'ci',
      authPassword: 'hunter2',
      proxyMode: 'url',
      proxyUrl: 'http://u:p@proxy:3128',
    });
    const y = repositoryYaml(toRepositoryInput(f));
    expect(y).not.toContain('hunter2');
    expect(y).not.toContain(':pw@');
    expect(y).not.toContain('u:p@');
    expect(y).toContain('  proxy:\n    remote_url: https://xxxxx:xxxxx@registry.example/npm\n');
    expect(y).toContain('      kind: basic\n      username: ci\n      # password: write-only, not shown\n');
    expect(y.startsWith('name: npm-proxy\nformat: npm\ntype: proxy\nblob_store: fs-local\nonline: true\nconfig:\n')).toBe(true);
  });

  it('keeps a hosted repository\'s storage quota', () => {
    const f: RepoForm = { ...initialRepoForm('raw'), name: 'raw-hosted', type: 'hosted', blobStore: 'fs-local', quotaGiB: '2' };
    expect(repositoryYaml(toRepositoryInput(f))).toContain('    quota_bytes: 2147483648\n');
  });

  it('sends a Hugging Face pickle policy other than the default', () => {
    const f: RepoForm = { ...initialRepoForm('huggingface'), name: 'hf', type: 'proxy', remoteUrl: 'https://huggingface.co', blobStore: 'fs-local' };
    expect(toRepositoryInput(f).config.format).toBeUndefined();
    expect(toRepositoryInput({ ...f, modelPickle: 'scan' }).config.format).toEqual({ pickle: 'scan' });
    expect(toRepositoryInput({ ...f, hfDenyRemoteCode: true }).config.format).toEqual({ remote_code: 'deny' });
    expect(toRepositoryInput({ ...f, hfDenyGated: true, licenseCommercialOnly: true }).config).toMatchObject({ format: { gated: 'deny' }, license_policy: { commercial_only: true } });
  });

  it('refuses a quota the server cannot hold, and checks no hidden license fields', () => {
    const f: RepoForm = { ...initialRepoForm('raw'), name: 'raw-hosted', type: 'hosted', blobStore: 'fs-local' };
    for (const q of ['Infinity', '1e20', '-1', 'abc']) expect(validateRepoForm({ ...f, quotaGiB: q }).quotaGiB).toBeDefined();
    expect(validateRepoForm({ ...f, quotaGiB: '500' }).quotaGiB).toBeUndefined();
    const group: RepoForm = { ...f, type: 'group', licenseDeny: ['not a license!'] };
    expect(validateRepoForm(group).licenseDeny).toBeUndefined();
  });
});

describe('repoStatusMeta', () => {
  it('names a dead remote and a broken blob store, with the error as hint', () => {
    expect(repoStatusMeta({ status: 'offline', status_reason: 'upstream_unreachable', status_detail: 'no such host' })).toEqual({
      label: 'Upstream unreachable',
      tone: 'bad',
      hint: 'no such host',
    });
    expect(repoStatusMeta({ status: 'offline', status_reason: 'blob_store_unavailable' })).toMatchObject({ label: 'Storage unavailable', tone: 'bad' });
    // A disabled repository stays a neutral "Offline".
    expect(repoStatusMeta({ status: 'offline' })).toEqual({ label: 'Offline', tone: 'neutral' });
  });

  it('names credential failures of a proxy and keeps the other states', () => {
    expect(repoStatusMeta({ status: 'blocked', status_reason: 'auth_failed' })).toEqual({
      label: 'Authentication failed (401)',
      tone: 'bad',
      hint: 'Check the proxy credentials.',
    });
    expect(repoStatusMeta({ status: 'blocked', status_reason: 'access_denied' }).label).toBe('Access denied (403)');
    expect(repoStatusMeta({ status: 'blocked', status_reason: 'address_blocked' })).toEqual({ label: 'Blocked by policy', tone: 'bad' });
    expect(repoStatusMeta({ status: 'blocked' }).label).toBe('Blocked by policy');
    expect(repoStatusMeta({ status: 'slow_upstream' }).label).toBe('Slow upstream');
    expect(repoStatusMeta({ status: 'online', status_reason: 'auth_failed' }).label).toBe('Online');
  });
});

describe('Maven settings', () => {
  it('sends the version and layout policies and the snapshot rules of a hosted repository', () => {
    const f = form({ format: 'maven', type: 'hosted', name: 'sbt-plugins', mavenVersionPolicy: 'release', mavenLayout: 'permissive',
      mavenSnapshotBuilds: '5', mavenSnapshotMaxAge: '30', mavenSnapshotRemoveOnRelease: true });
    expect(toRepositoryInput(f).config.format).toEqual({ version_policy: 'release', layout_policy: 'permissive', snapshot_builds_kept: 5,
      snapshot_max_age_days: 30, snapshot_remove_on_release: true });
    expect(toRepositoryInput(form({ format: 'maven', type: 'hosted', name: 'm' })).config.format).toBeUndefined();
    const proxy = form({ format: 'maven', type: 'proxy', name: 'p', remoteUrl: 'https://repo.scala-sbt.org/', mavenLayout: 'permissive', mavenSnapshotBuilds: '5' });
    expect(toRepositoryInput(proxy).config.format).toEqual({ layout_policy: 'permissive' });
  });
});

describe('remote keys', () => {
  const block = (n: string) => `-----BEGIN PGP PUBLIC KEY BLOCK-----\n\nmQ${n}\n-----END PGP PUBLIC KEY BLOCK-----`;
  it('accepts an Apache KEYS file: every block, with its comments and pub lines', () => {
    const keys = `This file contains the PGP keys of various developers.\n\npub rsa4096 2019\nuid First\n${block('A')}\n\npub rsa4096 2021\nuid Second\n${block('B')}\n`;
    expect(remoteKeysError(keys)).toBeNull();
    expect(armoredKeyBlocks(keys).blocks).toHaveLength(2);
  });
  it('refuses private keys and text without a block', () => {
    expect(remoteKeysError('-----BEGIN PGP PRIVATE KEY BLOCK-----\nx\n-----END PGP PRIVATE KEY BLOCK-----')).toMatch(/private key/);
    expect(remoteKeysError('just a fingerprint 0xABCD')).toMatch(/ASCII-armored/);
  });
});
