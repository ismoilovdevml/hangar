import { describe, expect, it } from 'vitest';
import type { BrowseEntry } from '../api/types';
import { packageTreePath } from '../pages/browse/treeModel';
import { catalogState } from './catalog';
import { repositories } from './data';

const folder = async (repo: string, path: string): Promise<BrowseEntry[]> => {
  const res = await fetch(`http://localhost/api/v1/repositories/${repo}/browse?view=packages&path=${encodeURIComponent(path)}`);
  expect(res.ok).toBe(true);
  return ((await res.json()) as { items: BrowseEntry[] }).items;
};

/** Every package the tree reaches from the root, the way a visitor opens folders. */
async function packages(repo: string, path = ''): Promise<BrowseEntry[]> {
  const out: BrowseEntry[] = [];
  for (const e of await folder(repo, path)) {
    if (e.kind === 'package') out.push(e);
    else if (e.kind === 'folder') out.push(...(await packages(repo, e.path)));
  }
  return out;
}

const stored = repositories().filter((r) => r.type !== 'group' && r.format !== 'raw' && catalogState.components.some((c) => c.repository === r.name));

describe('demo packages in the browse tree', () => {
  it.each(stored.map((r) => [r.name, r.format] as const))('%s (%s): every package is in the tree, where links open it', async (repo, format) => {
    const found = await packages(repo);
    for (const c of catalogState.components.filter((x) => x.repository === repo)) {
      const entry = found.find((e) => e.component?.name === c.name && (e.component.namespace ?? '') === (c.namespace ?? ''));
      expect(entry, `${c.namespace}/${c.name}`).toBeDefined();
      const kind = c.attributes?.kind === 'dataset' ? 'dataset' : undefined;
      expect(entry!.path.toLowerCase()).toBe(packageTreePath(format, c.namespace || undefined, c.name, kind)!.toLowerCase());
    }
  });

  it('has a package of every format a repository serves', () => {
    const formats = new Set(repositories().map((r) => r.format));
    formats.delete('raw');
    expect([...formats].filter((f) => !catalogState.components.some((c) => c.format === f))).toEqual([]);
  });
});
