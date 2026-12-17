import { describe, expect, it } from 'vitest';
import { FORMAT_META } from './format';
import { ALL_FORMATS, FORMATS } from './formatRegistry';
import { DEFAULT_REMOTE, FORMAT_HINT, GROUP_WRITE_FORMATS, RELATED_HOSTS_FORMATS, typesFor } from './repositories';
import { EXAMPLES } from './routing';

describe('format registry', () => {
  it('derives every per-format table from one entry per format', () => {
    expect(ALL_FORMATS).toHaveLength(21);
    for (const f of ALL_FORMATS) {
      expect(FORMAT_META[f]).toEqual({ label: FORMATS[f].label, code: FORMATS[f].code, tone: FORMATS[f].tone, bar: FORMATS[f].bar });
      expect(FORMAT_HINT[f]).toBe(FORMATS[f].hint);
      expect(DEFAULT_REMOTE[f]).toBe(FORMATS[f].remote);
      expect(EXAMPLES[f]).toBe(FORMATS[f].routingExample);
      expect(FORMAT_META[f].bar).toBe(`var(--fmt-${f})`);
    }
  });

  it('keeps the format capabilities the forms depend on', () => {
    expect([...GROUP_WRITE_FORMATS].sort()).toEqual(['ansible', 'apt', 'cargo', 'composer', 'docker', 'go', 'helm', 'maven', 'mcp', 'npm', 'nuget', 'pypi', 'rpm', 'rubygems']);
    expect([...RELATED_HOSTS_FORMATS].sort()).toEqual(['composer', 'helm', 'rubygems']);
    expect(typesFor('huggingface')).toEqual(['hosted', 'proxy']);
    expect(typesFor('conda')).toEqual(['hosted', 'proxy']);
    expect(typesFor('cran')).toEqual(['hosted', 'proxy']);
    expect(typesFor('mlflow')).toEqual(['hosted']);
    expect(typesFor('apk')).toEqual(['hosted', 'proxy']);
    expect(typesFor('npm')).toEqual(['hosted', 'proxy', 'group']);
    expect(typesFor(undefined)).toEqual(['hosted', 'proxy', 'group']);
  });
});
