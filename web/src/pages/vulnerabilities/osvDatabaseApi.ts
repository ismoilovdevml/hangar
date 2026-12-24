/**
 * Data access for the offline OSV database (api/openapi.yaml
 * /scanning/osv-database): system:security:read to list the imported
 * exports, system:security:admin to import or delete one. Mutations are
 * never retried: an import uploads hundreds of megabytes.
 */
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { apiFetch } from '../../api/client';
import { findingKeys } from '../../api/findings';
import type { components } from '../../api/schema';

type Schemas = components['schemas'];

export type OSVDatabase = Schemas['OSVDatabase'];
export type OSVDataset = Schemas['OSVDataset'];
export type OSVImport = Schemas['OSVImport'];

export const osvKeys = {
  all: ['osv-database'] as const,
};

const path = (dataset: string) => `/scanning/osv-database/${encodeURIComponent(dataset)}`;

export function useOsvDatabase(enabled = true) {
  return useQuery({
    queryKey: osvKeys.all,
    queryFn: ({ signal }) => apiFetch<OSVDatabase>('/scanning/osv-database', { signal }),
    enabled,
  });
}

/** After an import or delete the server rescans: the findings and the scanner status change. */
function useOsvMutation<A, R>(fn: (args: A) => Promise<R>) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: fn,
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: osvKeys.all });
      void qc.invalidateQueries({ queryKey: findingKeys.all });
    },
  });
}

/** PUT the export (all.zip) as it is, replacing the dataset of that ecosystem. */
export const useImportOsvDataset = () =>
  useOsvMutation(({ dataset, file }: { dataset: string; file: Blob }) => apiFetch<OSVImport>(path(dataset), { method: 'PUT', raw: { body: file } }));

export const useDeleteOsvDataset = () => useOsvMutation((dataset: string) => apiFetch<void>(path(dataset), { method: 'DELETE' }));

/**
 * The OSV exports the formats Hangar scans need, as `hangar osv download`
 * fetches them by default (cmd/hangar/osv.go defaultOSVEcosystems).
 */
export const OSV_ECOSYSTEMS = [
  'npm',
  'Maven',
  'PyPI',
  'NuGet',
  'Go',
  'crates.io',
  'Packagist',
  'RubyGems',
  'CRAN',
  'Debian',
  'Ubuntu',
  'Rocky Linux',
  'AlmaLinux',
  'Red Hat',
  'Alpine',
];

/** internal/scanning/osvdb datasetRE: an OSV ecosystem as its export names it. */
export const DATASET_PATTERN = /^[A-Za-z0-9][A-Za-z0-9 ._:-]{0,63}$/;

/** The ecosystem a downloaded export is named after (`hangar osv download` writes PyPI.zip, "Rocky Linux.zip"); "" for all.zip and others. */
export function ecosystemOfFile(name: string): string {
  const base = name.replace(/\.zip$/i, '');
  return OSV_ECOSYSTEMS.find((e) => e.toLowerCase() === base.toLowerCase()) ?? '';
}

/** What is wrong with an import before it is sent; null when it can go. */
export function importProblem(dataset: string, file: File | null): { dataset?: string; file?: string } | null {
  const out: { dataset?: string; file?: string } = {};
  const d = dataset.trim();
  if (!d) out.dataset = 'Name the OSV ecosystem of the export, such as PyPI or Debian.';
  else if (!DATASET_PATTERN.test(d)) out.dataset = 'Use the ecosystem name as OSV writes it: letters, digits, spaces, dots, colons, - and _.';
  if (!file) out.file = 'Choose the all.zip export of that ecosystem.';
  else if (!/\.zip$/i.test(file.name)) out.file = 'Choose a .zip file: OSV publishes each ecosystem as all.zip.';
  return Object.keys(out).length ? out : null;
}
