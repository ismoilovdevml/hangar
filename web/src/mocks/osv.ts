/**
 * MSW handlers for the offline OSV database (api/openapi.yaml
 * /scanning/osv-database, internal/scanning/osvdb): reading needs
 * system:security:read, importing and deleting system:security:admin. State
 * is in memory and reset between tests.
 */
import { http, HttpResponse } from 'msw';
import type { components } from '../api/schema';
import type { ApiError } from '../api/types';
import { allows } from '../lib/privileges';
import { recordMockAudit } from './ops';

type OSVDataset = components['schemas']['OSVDataset'];
type OSVDatabase = components['schemas']['OSVDatabase'];

const api = (path: string) => `*/api/v1${path}`;
const DAY = 86_400_000;
const iso = (offsetMs = 0) => new Date(Date.now() + offsetMs).toISOString();
/** internal/scanning/osvdb datasetRE. */
const DATASET_RE = /^[A-Za-z0-9][A-Za-z0-9 ._:-]{0,63}$/;

const hex = (seed: string) => {
  let h = 2166136261;
  let out = '';
  while (out.length < 64) {
    for (const ch of seed + out.length) h = Math.imul(h ^ ch.charCodeAt(0), 16777619) >>> 0;
    out += h.toString(16).padStart(8, '0');
  }
  return out.slice(0, 64);
};

/** An air-gapped demo server: the scanner reads the imported exports. */
function seed(): OSVDatabase {
  const ds = (name: string, daysAgo: number, vulns: number, packages: number): OSVDataset => ({
    name,
    imported_at: iso(-daysAgo * DAY),
    imported_by: 'd.ismoilov',
    sha256: hex(name),
    vulns,
    packages,
    newest: iso(-daysAgo * DAY - 3_600_000),
  });
  return { source: 'offline', datasets: [ds('Debian', 3, 51_204, 6_310), ds('Maven', 3, 5_482, 2_976), ds('npm', 3, 18_377, 12_804), ds('PyPI', 3, 15_919, 6_402)] };
}

let state = seed();

export function resetOsvState(): void {
  state = seed();
}

/** Test helpers. */
export const osvState = {
  get database(): OSVDatabase {
    return state;
  },
  set source(s: OSVDatabase['source']) {
    state = { ...state, source: s };
  },
};

type Guard = (request: Request, mutating?: boolean) => Response | null;
const error = (status: number, body: ApiError) => HttpResponse.json(body, { status });

export function osvHandlers(guard: Guard, privileges: () => readonly string[]) {
  const can = (action: 'read' | 'admin') => allows(privileges(), 'system', 'security', action);
  const forbidden = () => error(403, { code: 'forbidden', message: 'forbidden' });
  return [
    http.get(api('/scanning/osv-database'), ({ request }) => {
      const denied = guard(request);
      if (denied) return denied;
      if (!can('read')) return forbidden();
      return HttpResponse.json(state);
    }),

    http.put(api('/scanning/osv-database/:dataset'), async ({ request, params }) => {
      const denied = guard(request, true);
      if (denied) return denied;
      if (!can('admin')) return forbidden();
      const name = String(params.dataset);
      if (!DATASET_RE.test(name)) {
        return error(400, { code: 'invalid_argument', message: `dataset "${name}": name an OSV ecosystem such as PyPI, npm or Debian` });
      }
      const body = await request.arrayBuffer();
      const head = new Uint8Array(body.slice(0, 2));
      // A zip starts with "PK".
      if (head[0] !== 0x50 || head[1] !== 0x4b) return error(400, { code: 'invalid_argument', message: 'not a zip archive (OSV all.zip)' });
      const replaced = state.datasets.some((d) => d.name === name);
      const size = body.byteLength;
      const ds: OSVDataset = {
        name,
        imported_at: iso(),
        imported_by: 'd.ismoilov',
        sha256: hex(`${name}${size}`),
        vulns: 1200 + (size % 9000),
        packages: 400 + (size % 3000),
        newest: iso(-3_600_000),
      };
      state = { ...state, datasets: [...state.datasets.filter((d) => d.name !== name), ds].sort((a, b) => (a.name < b.name ? -1 : 1)) };
      recordMockAudit({ at: iso(), actor: 'd.ismoilov', action: 'scanning.osv_import', target: `osv-database/${name}`, outcome: 'success', ip: '10.4.2.18', details: { vulns: ds.vulns, packages: ds.packages, bytes: size } });
      return HttpResponse.json({ ...ds, replaced });
    }),

    http.delete(api('/scanning/osv-database/:dataset'), ({ request, params }) => {
      const denied = guard(request, true);
      if (denied) return denied;
      if (!can('admin')) return forbidden();
      const name = String(params.dataset);
      if (!state.datasets.some((d) => d.name === name)) return error(404, { code: 'not_found', message: `dataset "${name}": not found` });
      state = { ...state, datasets: state.datasets.filter((d) => d.name !== name) };
      recordMockAudit({ at: iso(), actor: 'd.ismoilov', action: 'scanning.osv_delete', target: `osv-database/${name}`, outcome: 'success', ip: '10.4.2.18' });
      return new HttpResponse(null, { status: 204 });
    }),
  ];
}
