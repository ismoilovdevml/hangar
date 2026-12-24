/**
 * What Hangar found inside a version's files: model files that run code
 * when loaded (MLflow, internal/formats/mlflow and internal/modelscan) and
 * the libraries shaded into a Maven fat JAR (internal/formats/maven/embedded.go).
 */
import type { ComponentDetail, ModelScan } from '../api/types';

const strings = (v: unknown): string[] => (Array.isArray(v) ? v.filter((x): x is string => typeof x === 'string') : []);

/** The files of a version that are unsafe to load (component attribute unsafe_files). */
export const unsafeFiles = (c: Pick<ComponentDetail, 'attributes'>): string[] => strings(c.attributes?.unsafe_files);

/** The Maven artifacts a fat JAR carries, as group:artifact:version (component attribute embedded). */
export const embeddedLibraries = (c: Pick<ComponentDetail, 'format' | 'attributes'>): string[] =>
  c.format === 'maven' ? strings(c.attributes?.embedded) : [];

/** A file's name: the last part of its path. */
export const fileName = (path: string) => path.slice(path.lastIndexOf('/') + 1) || path;

export interface ScanVerdict {
  unsafe: boolean;
  tone: 'bad' | 'ok';
  /** Short, for a pill. */
  label: string;
  /** One sentence that says what was found. */
  detail: string;
}

/** Up to five entries, then how many more. */
function listOf(items: string[]): string {
  const shown = items.slice(0, 5).join(', ');
  return items.length > 5 ? `${shown} and ${items.length - 5} more` : shown;
}

/** The scan of one model file in words: unsafe or not, and why. */
export function scanVerdict(s: ModelScan): ScanVerdict {
  if (s.hazards.length > 0) {
    return { unsafe: true, tone: 'bad', label: 'Unsafe to load', detail: `A model file that ${s.hazards.join('; ')}.` };
  }
  if (s.unsafe.length > 0) {
    return {
      unsafe: true,
      tone: 'bad',
      label: 'Unsafe to load',
      detail: `Loading it runs ${listOf(s.unsafe)}: code beyond what tensors and arrays need. Load it only if you trust who published it.`,
    };
  }
  if (s.pickle) {
    return { unsafe: false, tone: 'ok', label: 'Tensors only', detail: 'A pickle that imports only what tensors and arrays need.' };
  }
  return { unsafe: false, tone: 'ok', label: 'No code found', detail: 'The scan found nothing that runs when the file is loaded.' };
}

/** A Maven coordinate group:artifact:version, split for display. */
export function splitCoordinate(gav: string): { ga: string; version: string } {
  const i = gav.lastIndexOf(':');
  return i > 0 ? { ga: gav.slice(0, i), version: gav.slice(i + 1) } : { ga: gav, version: '' };
}
