/**
 * Data access for projects (api/openapi.yaml /projects): every signed-in
 * user lists the projects they belong to; system:users:write creates and
 * changes them; a project's admins manage its members.
 */
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { apiFetch } from '../../api/client';
import type { components } from '../../api/schema';

type Schemas = components['schemas'];

export type Project = Schemas['Project'];
export type ProjectInput = Schemas['ProjectInput'];
export type ProjectMember = Schemas['ProjectMember'];
export type ProjectRole = ProjectMember['role'];

export const PROJECT_ROLES: { value: ProjectRole; label: string; hint: string }[] = [
  { value: 'viewer', label: 'Viewer', hint: 'Reads the repositories' },
  { value: 'developer', label: 'Developer', hint: 'Also publishes and deletes' },
  { value: 'admin', label: 'Admin', hint: 'Also creates repositories and manages members' },
];

export const projectKeys = {
  all: ['projects'] as const,
  members: (name: string) => ['projects', name, 'members'] as const,
};

const path = (name: string) => `/projects/${encodeURIComponent(name)}`;

export function useProjects() {
  return useQuery({
    queryKey: projectKeys.all,
    queryFn: ({ signal }) => apiFetch<{ items: Project[] }>('/projects', { signal }),
  });
}

export function useProjectMembers(name: string) {
  return useQuery({
    queryKey: projectKeys.members(name),
    queryFn: ({ signal }) => apiFetch<{ items: ProjectMember[] }>(`${path(name)}/members`, { signal }),
  });
}

function useProjectMutation<A, R>(fn: (args: A) => Promise<R>) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: fn,
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: projectKeys.all });
    },
  });
}

export const useCreateProject = () => useProjectMutation((body: ProjectInput) => apiFetch<Project>('/projects', { method: 'POST', body }));
export const useUpdateProject = () =>
  useProjectMutation(({ name, body }: { name: string; body: ProjectInput }) => apiFetch<Project>(path(name), { method: 'PUT', body }));
export const useDeleteProject = () => useProjectMutation((name: string) => apiFetch<void>(path(name), { method: 'DELETE' }));
export const useSetProjectMember = () =>
  useProjectMutation(({ name, username, role }: { name: string; username: string; role: ProjectRole }) =>
    apiFetch<ProjectMember>(`${path(name)}/members/${encodeURIComponent(username)}`, { method: 'PUT', body: { role } }),
  );
export const useRemoveProjectMember = () =>
  useProjectMutation(({ name, username }: { name: string; username: string }) =>
    apiFetch<void>(`${path(name)}/members/${encodeURIComponent(username)}`, { method: 'DELETE' }),
  );
