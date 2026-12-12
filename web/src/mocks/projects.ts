/**
 * MSW handlers for projects (api/openapi.yaml /projects), with the server's
 * rules: users administrators see and change every project, members see
 * theirs, a project's admins manage its members. State is in memory and
 * reset between tests.
 */
import { http, HttpResponse } from 'msw';
import type { ApiError } from '../api/types';
import { allows } from '../lib/privileges';
import type { Project, ProjectInput, ProjectMember, ProjectRole } from '../pages/projects/projectsApi';
import { accessState } from './access';

const api = (path: string) => `*/api/v1${path}`;
const iso = (offsetMs = 0) => new Date(Date.now() + offsetMs).toISOString();
const GIB = 1024 ** 3;
const NAME_RE = /^[a-z0-9][a-z0-9-]{1,39}$/;

type Guard = (request: Request, mutating?: boolean) => Response | null;
const error = (status: number, body: ApiError) => HttpResponse.json(body, { status });
const invalid = (message: string) => error(400, { code: 'invalid_argument', message });
const forbidden = (message = 'forbidden') => error(403, { code: 'forbidden', message });
const notFound = (message: string) => error(404, { code: 'not_found', message });

interface Stored {
  project: Omit<Project, 'role' | 'members'>;
  members: Map<string, ProjectRole>;
}

function seed(): Stored[] {
  return [
    {
      project: {
        id: 'p_01',
        name: 'payments',
        description: 'Payments team',
        repositories: ['maven-releases', 'npm-internal'],
        quota_bytes: 50 * GIB,
        matched_repositories: ['maven-releases', 'npm-internal'],
        used_bytes: 31 * GIB,
        created_at: iso(-30 * 86_400_000),
        updated_at: iso(-86_400_000),
      },
      members: new Map<string, ProjectRole>([
        ['j.karimov', 'admin'],
        ['m.nazarova', 'developer'],
        ['s.aliyev', 'viewer'],
      ]),
    },
  ];
}

let state = { projects: seed(), nextId: 2 };

export function resetProjectsState(): void {
  state = { projects: seed(), nextId: 2 };
}

export function projectsHandlers(guard: Guard, privileges: () => readonly string[], me: () => string) {
  const usersAdmin = (action: 'read' | 'write' | 'delete') => allows(privileges(), 'system', 'users', action);
  const roleOf = (s: Stored) => s.members.get(me());
  const view = (s: Stored): Project => ({ ...s.project, members: s.members.size, ...(roleOf(s) ? { role: roleOf(s) } : {}) });
  const find = (name: string) => state.projects.find((s) => s.project.name === name);
  const visible = (name: string) => {
    const s = find(name);
    return s && (roleOf(s) || usersAdmin('read')) ? s : undefined;
  };
  const memberList = (s: Stored): ProjectMember[] =>
    [...s.members].map(([username, role]) => {
      const u = accessState.users.find((x) => x.username === username);
      return { user_id: u?.id ?? username, username, display_name: u?.display_name ?? undefined, kind: u?.kind ?? 'user', role };
    });
  const checkInput = (b: ProjectInput) => {
    if (!b.repositories?.length) return 'repositories: 1 to 20 names or patterns';
    if (b.repositories.includes('*')) return 'repositories: "*": a repository name or a pattern such as payments-* (not * alone)';
    if ((b.quota_bytes ?? 0) < 0) return 'quota_bytes: 0 (none) or more';
    return null;
  };

  return [
    http.get(api('/projects'), ({ request }) => {
      const denied = guard(request);
      if (denied) return denied;
      const all = usersAdmin('read');
      return HttpResponse.json({ items: state.projects.filter((s) => all || roleOf(s)).map(view) });
    }),
    http.post(api('/projects'), async ({ request }) => {
      const denied = guard(request, true);
      if (denied) return denied;
      if (!usersAdmin('write')) return forbidden();
      const b = (await request.json()) as ProjectInput;
      if (!NAME_RE.test(b.name)) return invalid('name: 2 to 40 lower-case letters, digits and dashes');
      const bad = checkInput(b);
      if (bad) return invalid(bad);
      if (find(b.name)) return error(409, { code: 'already_exists', message: `create project "${b.name}": already exists` });
      const s: Stored = {
        project: {
          id: `p_${String(state.nextId++).padStart(2, '0')}`,
          name: b.name,
          description: (b.description ?? '').trim(),
          repositories: [...new Set(b.repositories)].sort(),
          quota_bytes: b.quota_bytes ?? 0,
          matched_repositories: [],
          used_bytes: 0,
          created_at: iso(),
          updated_at: iso(),
        },
        members: new Map(),
      };
      state.projects.push(s);
      return HttpResponse.json(view(s), { status: 201 });
    }),
    http.get(api('/projects/:name'), ({ request, params }) => {
      const denied = guard(request);
      if (denied) return denied;
      const s = visible(String(params.name));
      return s ? HttpResponse.json(view(s)) : notFound(`project "${String(params.name)}": not found`);
    }),
    http.put(api('/projects/:name'), async ({ request, params }) => {
      const denied = guard(request, true);
      if (denied) return denied;
      if (!usersAdmin('write')) return forbidden();
      const s = find(String(params.name));
      if (!s) return notFound(`project "${String(params.name)}": not found`);
      const b = (await request.json()) as ProjectInput;
      const bad = checkInput(b);
      if (bad) return invalid(bad);
      s.project = { ...s.project, description: (b.description ?? '').trim(), repositories: [...new Set(b.repositories)].sort(), quota_bytes: b.quota_bytes ?? 0, updated_at: iso() };
      return HttpResponse.json(view(s));
    }),
    http.delete(api('/projects/:name'), ({ request, params }) => {
      const denied = guard(request, true);
      if (denied) return denied;
      if (!usersAdmin('delete')) return forbidden();
      const before = state.projects.length;
      state.projects = state.projects.filter((s) => s.project.name !== String(params.name));
      return state.projects.length < before ? new HttpResponse(null, { status: 204 }) : notFound(`project "${String(params.name)}": not found`);
    }),
    http.get(api('/projects/:name/members'), ({ request, params }) => {
      const denied = guard(request);
      if (denied) return denied;
      const s = visible(String(params.name));
      return s ? HttpResponse.json({ items: memberList(s) }) : notFound(`project "${String(params.name)}": not found`);
    }),
    http.put(api('/projects/:name/members/:username'), async ({ request, params }) => {
      const denied = guard(request, true);
      if (denied) return denied;
      const s = find(String(params.name));
      if (!s) return notFound(`project "${String(params.name)}": not found`);
      if (roleOf(s) !== 'admin' && !usersAdmin('write')) return forbidden();
      const { role } = (await request.json()) as { role: ProjectRole };
      if (!['viewer', 'developer', 'admin'].includes(role)) return invalid('role: viewer, developer or admin');
      const username = String(params.username);
      if (!accessState.users.some((u) => u.username === username)) return notFound(`user "${username}": not found`);
      s.members.set(username, role);
      return HttpResponse.json(memberList(s).find((m) => m.username === username));
    }),
    http.delete(api('/projects/:name/members/:username'), ({ request, params }) => {
      const denied = guard(request, true);
      if (denied) return denied;
      const s = find(String(params.name));
      if (!s) return notFound(`project "${String(params.name)}": not found`);
      if (roleOf(s) !== 'admin' && !usersAdmin('write')) return forbidden();
      return s.members.delete(String(params.username)) ? new HttpResponse(null, { status: 204 }) : notFound('not a member');
    }),
  ];
}
