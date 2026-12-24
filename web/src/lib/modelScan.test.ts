import { describe, expect, it } from 'vitest';
import { embeddedLibraries, fileName, scanVerdict, splitCoordinate, unsafeFiles } from './modelScan';

const scan = (over: Partial<{ pickle: boolean; imports: string[]; unsafe: string[]; hazards: string[] }> = {}) => ({
  pickle: true,
  imports: [],
  unsafe: [],
  hazards: [],
  ...over,
});

describe('scanVerdict', () => {
  it('calls a pickle that runs code unsafe, in words, naming what it runs', () => {
    const v = scanVerdict(scan({ imports: ['numpy.ndarray', 'posix.system'], unsafe: ['posix.system'] }));
    expect(v).toMatchObject({ unsafe: true, tone: 'bad', label: 'Unsafe to load' });
    expect(v.detail).toBe('Loading it runs posix.system: code beyond what tensors and arrays need. Load it only if you trust who published it.');
  });

  it('shortens a long list of imports', () => {
    const unsafe = ['a.a', 'b.b', 'c.c', 'd.d', 'e.e', 'f.f', 'g.g'];
    expect(scanVerdict(scan({ unsafe })).detail).toMatch(/^Loading it runs a\.a, b\.b, c\.c, d\.d, e\.e and 2 more:/);
  });

  it('reports a hazard of a file without code', () => {
    const v = scanVerdict(scan({ pickle: false, hazards: ['reads tensor data outside its folder (../../etc/passwd)'] }));
    expect(v.unsafe).toBe(true);
    expect(v.detail).toBe('A model file that reads tensor data outside its folder (../../etc/passwd).');
  });

  it('passes pickles of tensors and files without code', () => {
    expect(scanVerdict(scan({ imports: ['torch._utils._rebuild_tensor_v2'] }))).toMatchObject({ unsafe: false, tone: 'ok', label: 'Tensors only' });
    expect(scanVerdict(scan({ pickle: false }))).toMatchObject({ unsafe: false, label: 'No code found' });
  });
});

describe('component attributes', () => {
  it('reads unsafe files and the embedded libraries of Maven versions only', () => {
    expect(unsafeFiles({ attributes: { unsafe_files: ['1/a/model.pkl', 3] } })).toEqual(['1/a/model.pkl']);
    expect(unsafeFiles({ attributes: {} })).toEqual([]);
    const attributes = { embedded: ['org.yaml:snakeyaml:2.3'] };
    expect(embeddedLibraries({ format: 'maven', attributes })).toEqual(['org.yaml:snakeyaml:2.3']);
    expect(embeddedLibraries({ format: 'npm', attributes })).toEqual([]);
  });

  it('splits names and coordinates for display', () => {
    expect(fileName('4/models/m-1/artifacts/model.pkl')).toBe('model.pkl');
    expect(fileName('model.pkl')).toBe('model.pkl');
    expect(splitCoordinate('com.google.guava:guava:33.4.0-jre')).toEqual({ ga: 'com.google.guava:guava', version: '33.4.0-jre' });
    expect(splitCoordinate('odd')).toEqual({ ga: 'odd', version: '' });
  });
});
