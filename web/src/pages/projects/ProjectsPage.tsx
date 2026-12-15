import { useId, useState, type FormEvent } from 'react';
import { useCanSystem } from '../../api/ops';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { DataTable, type Column } from '../../components/DataTable';
import { Dialog } from '../../components/Dialog';
import { ErrorNote } from '../../components/ErrorNote';
import { IconPlus } from '../../components/icons';
import { PageHeader } from '../../components/PageHeader';
import { Panel } from '../../components/Panel';
import { Pill } from '../../components/Pill';
import { Select } from '../../components/Select';
import { EmptyState, ErrorMessage } from '../../components/States';
import { errorText } from '../../lib/apiError';
import { formatBytes } from '../../lib/format';
import { Field, ListInput } from '../settings/controls';
import {
  PROJECT_ROLES,
  useCreateProject,
  useDeleteProject,
  useProjectMembers,
  useProjects,
  useRemoveProjectMember,
  useSetProjectMember,
  useUpdateProject,
  type Project,
  type ProjectRole,
} from './projectsApi';
import './projects.css';

const GIB = 1024 ** 3;
const NAME_RE = /^[a-z0-9][a-z0-9-]{1,39}$/;
const PATTERN_RE = /^[a-z0-9*?[\]^!-]{1,64}$/;

const roleLabel = (r: string | undefined) => PROJECT_ROLES.find((x) => x.value === r)?.label ?? '';

/** How much of its quota a project uses. */
function Usage({ p }: { p: Project }) {
  if (!p.quota_bytes) return <span>{formatBytes(p.used_bytes)}</span>;
  const pct = Math.min(100, Math.round((p.used_bytes / p.quota_bytes) * 100));
  return (
    <span className="project-usage">
      <span>
        {formatBytes(p.used_bytes)} of {formatBytes(p.quota_bytes)}
      </span>
      <span className="project-usage__bar" role="meter" aria-label={`${p.name} storage`} aria-valuemin={0} aria-valuemax={100} aria-valuenow={pct}>
        <span className={pct >= 90 ? 'project-usage__fill project-usage__fill--full' : 'project-usage__fill'} style={{ width: `${pct}%` }} />
      </span>
    </span>
  );
}

/**
 * Projects: a team's repositories (by name pattern), members and quota.
 * Users administrators create them; a project's admins add and remove its
 * members and create its repositories.
 */
export function ProjectsPage() {
  const canWrite = useCanSystem('users', 'write');
  const canDelete = useCanSystem('users', 'delete');
  const q = useProjects();
  const [editing, setEditing] = useState<Project | 'new' | null>(null);
  const [members, setMembers] = useState<Project | null>(null);
  const [deleting, setDeleting] = useState<Project | null>(null);
  const del = useDeleteProject();
  const items = q.data?.items ?? [];

  const columns: Column<Project>[] = [
    {
      key: 'name',
      header: 'Project',
      cell: (p) => (
        <span className="project-name">
          <strong>{p.name}</strong>
          {p.role && <Pill tone="neutral">{roleLabel(p.role)}</Pill>}
          {p.description && <span className="meta">{p.description}</span>}
        </span>
      ),
    },
    {
      key: 'repositories',
      header: 'Repositories',
      cell: (p) => (
        <span className="project-repos">
          <span>
            {p.repositories.map((r) => (
              <code key={r} className="inline-code">
                {r}
              </code>
            ))}
          </span>
          <span className="meta">
            {p.matched_repositories.length} repositor{p.matched_repositories.length === 1 ? 'y' : 'ies'}
          </span>
        </span>
      ),
    },
    { key: 'storage', header: 'Storage', priority: 2, cell: (p) => <Usage p={p} /> },
    { key: 'members', header: 'Members', priority: 3, cell: (p) => p.members },
    {
      key: 'actions',
      header: <span className="visually-hidden">Actions</span>,
      label: 'Actions',
      align: 'right',
      cell: (p) => (
        <span className="row-actions">
          <button type="button" className="button button--secondary button--sm" aria-label={`Members of ${p.name}`} onClick={() => setMembers(p)}>
            Members
          </button>
          {canWrite && (
            <button type="button" className="button button--secondary button--sm" aria-label={`Edit ${p.name}`} onClick={() => setEditing(p)}>
              Edit
            </button>
          )}
          {canDelete && (
            <button type="button" className="button button--ghost-danger button--sm" aria-label={`Delete ${p.name}`} onClick={() => setDeleting(p)}>
              Delete
            </button>
          )}
        </span>
      ),
    },
  ];

  const newButton = canWrite && (
    <button type="button" className="button button--primary" onClick={() => setEditing('new')}>
      <IconPlus size={16} /> New project
    </button>
  );

  return (
    <div className="screen projects-screen">
      <PageHeader
        title="Projects"
        description="A team's repositories, people and storage in one place. Members get access by role; the project's admins add people and create its repositories."
        actions={items.length > 0 ? newButton : undefined}
      />
      {q.isError ? (
        <ErrorNote what="the projects" error={q.error} onRetry={() => void q.refetch()} />
      ) : !q.isPending && items.length === 0 ? (
        <Panel>
          <EmptyState title="No projects" action={newButton || undefined}>
            {canWrite
              ? 'A project names its repositories with patterns such as payments-*, gives its members viewer, developer or admin rights on them and can cap their storage.'
              : 'You are not a member of a project. A users administrator creates projects and adds their first admin.'}
          </EmptyState>
        </Panel>
      ) : (
        <Panel flush aria-label="Projects">
          <DataTable caption="Projects" columns={columns} rows={items} rowKey={(p) => p.id} loading={q.isPending} minWidth={820} />
        </Panel>
      )}

      {editing && <ProjectDialog key={editing === 'new' ? 'new' : editing.id} stored={editing === 'new' ? null : editing} onClose={() => setEditing(null)} />}
      {members && <MembersDialog project={members} canManage={canWrite || members.role === 'admin'} onClose={() => setMembers(null)} />}
      {deleting && (
        <ConfirmDialog
          title={`Delete project ${deleting.name}?`}
          confirmLabel="Delete project"
          tone="danger"
          busy={del.isPending}
          error={del.error ? errorText(del.error, { action: 'delete the project' }) : null}
          onClose={() => {
            setDeleting(null);
            del.reset();
          }}
          onConfirm={() => del.mutate(deleting.name, { onSuccess: () => setDeleting(null) })}
        >
          <p>Its members lose the access the project gave them. The repositories and their packages stay.</p>
        </ConfirmDialog>
      )}
    </div>
  );
}

interface Form {
  name: string;
  description: string;
  repositories: string[];
  quotaGiB: string;
}

type Errors = Partial<Record<keyof Form, string>>;

function validate(f: Form, isNew: boolean): Errors {
  const e: Errors = {};
  if (isNew && !NAME_RE.test(f.name)) e.name = '2 to 40 lower-case letters, digits and dashes';
  if (f.repositories.length === 0) e.repositories = 'Add a repository name or a pattern such as payments-*';
  else if (f.repositories.some((r) => r === '*' || !PATTERN_RE.test(r))) e.repositories = 'Repository names or patterns (a-z, 0-9, -, *, ?), not * alone';
  const q = f.quotaGiB.trim();
  if (q !== '' && !(Number(q) >= 0)) e.quotaGiB = 'A size in GiB, 0 or empty for no cap';
  return e;
}

function ProjectDialog({ stored, onClose }: { stored: Project | null; onClose: () => void }) {
  const id = useId();
  const [form, setForm] = useState<Form>(() => ({
    name: stored?.name ?? '',
    description: stored?.description ?? '',
    repositories: stored?.repositories ?? [],
    quotaGiB: stored?.quota_bytes ? String(+(stored.quota_bytes / GIB).toFixed(2)) : '',
  }));
  const [errors, setErrors] = useState<Errors>({});
  const create = useCreateProject();
  const update = useUpdateProject();
  const save = stored ? update : create;
  const set = <K extends keyof Form>(k: K, v: Form[K]) => setForm((f) => ({ ...f, [k]: v }));

  const submit = (e: FormEvent) => {
    e.preventDefault();
    const found = validate(form, !stored);
    setErrors(found);
    if (Object.keys(found).length) return;
    const body = {
      name: stored?.name ?? form.name,
      description: form.description.trim(),
      repositories: form.repositories,
      quota_bytes: form.quotaGiB.trim() ? Math.round(Number(form.quotaGiB) * GIB) : 0,
    };
    if (stored) update.mutate({ name: stored.name, body }, { onSuccess: onClose });
    else create.mutate(body, { onSuccess: onClose });
  };

  return (
    <Dialog title={stored ? `Edit ${stored.name}` : 'New project'} onClose={onClose} dismissible={!save.isPending}>
      <form className="dialog-form" onSubmit={submit} noValidate>
        <div className="form-grid">
          <Field id={`${id}-name`} label="Name" error={errors.name} hint={stored ? 'The name cannot change: the project roles are named after it' : 'Its roles are project-<name>-viewer, -developer and -admin'}>
            {(p) => (
              <input
                {...p}
                className="input input--mono"
                value={form.name}
                disabled={!!stored}
                placeholder="payments"
                autoComplete="off"
                spellCheck={false}
                onChange={(e) => set('name', e.target.value.trim())}
              />
            )}
          </Field>
          <Field id={`${id}-quota`} label="Storage quota (GiB)" optional error={errors.quotaGiB} hint="What its repositories store together">
            {(p) => (
              <input {...p} className="input" type="number" min={0} step="any" inputMode="decimal" placeholder="No cap" value={form.quotaGiB} onChange={(e) => set('quotaGiB', e.target.value)} />
            )}
          </Field>
          <Field id={`${id}-desc`} label="Description" optional wide>
            {(p) => <input {...p} className="input" value={form.description} maxLength={1000} onChange={(e) => set('description', e.target.value)} />}
          </Field>
          <Field
            id={`${id}-repos`}
            label="Repositories"
            wide
            error={errors.repositories}
            hint="Names or patterns such as payments-*: existing repositories, and those created later with a matching name"
          >
            {(p) => (
              <ListInput
                id={p.id}
                values={form.repositories}
                onChange={(v) => set('repositories', v)}
                placeholder="payments-*"
                invalid={!!p['aria-invalid']}
                describedBy={p['aria-describedby']}
                itemLabel="repository pattern"
              />
            )}
          </Field>
        </div>
        <ErrorMessage
          error={save.error}
          message={save.error ? errorText(save.error, { action: stored ? 'save the project' : 'create the project', status: { 409: 'A project or role with this name already exists.' } }) : undefined}
        />
        <div className="dialog-actions">
          <button type="button" className="button button--secondary" onClick={onClose} disabled={save.isPending}>
            Cancel
          </button>
          <button type="submit" className="button button--primary" disabled={save.isPending}>
            {stored ? 'Save' : 'Create project'}
          </button>
        </div>
      </form>
    </Dialog>
  );
}

function MembersDialog({ project, canManage, onClose }: { project: Project; canManage: boolean; onClose: () => void }) {
  const id = useId();
  const q = useProjectMembers(project.name);
  const setMember = useSetProjectMember();
  const remove = useRemoveProjectMember();
  const [username, setUsername] = useState('');
  const [role, setRole] = useState<ProjectRole>('developer');
  const members = q.data?.items ?? [];
  const error = setMember.error ?? remove.error;

  const add = (e: FormEvent) => {
    e.preventDefault();
    const u = username.trim();
    if (!u) return;
    setMember.mutate(
      { name: project.name, username: u, role },
      {
        onSuccess: () => {
          setUsername('');
          void q.refetch();
        },
      },
    );
  };

  return (
    <Dialog title={`Members of ${project.name}`} description={project.repositories.join(', ')} onClose={onClose} wide>
      {q.isError ? (
        <ErrorNote what="the members" error={q.error} onRetry={() => void q.refetch()} />
      ) : (
        <ul className="project-members" aria-label="Members">
          {!q.isPending && members.length === 0 && <li className="meta">No members yet.</li>}
          {members.map((m) => (
            <li key={m.user_id} className="project-members__row">
              <span className="project-members__who">
                <strong>{m.username}</strong>
                {m.display_name && <span className="meta">{m.display_name}</span>}
                {m.kind === 'service_account' && <Pill tone="neutral">Service account</Pill>}
              </span>
              {canManage ? (
                <span className="row-actions">
                  <Select<ProjectRole>
                    aria-label={`Role of ${m.username}`}
                    size="sm"
                    value={m.role}
                    options={PROJECT_ROLES}
                    onChange={(v) => setMember.mutate({ name: project.name, username: m.username, role: v }, { onSuccess: () => void q.refetch() })}
                  />
                  <button
                    type="button"
                    className="button button--ghost-danger button--sm"
                    aria-label={`Remove ${m.username}`}
                    onClick={() => remove.mutate({ name: project.name, username: m.username }, { onSuccess: () => void q.refetch() })}
                  >
                    Remove
                  </button>
                </span>
              ) : (
                <Pill tone="neutral">{roleLabel(m.role)}</Pill>
              )}
            </li>
          ))}
        </ul>
      )}
      {canManage && (
        <form className="project-add" onSubmit={add} aria-label="Add a member">
          <label className="visually-hidden" htmlFor={`${id}-user`}>
            Username
          </label>
          <input
            id={`${id}-user`}
            className="input input--mono"
            placeholder="Username"
            autoComplete="off"
            spellCheck={false}
            value={username}
            onChange={(e) => setUsername(e.target.value)}
          />
          <Select<ProjectRole> aria-label="Role" value={role} options={PROJECT_ROLES} onChange={setRole} />
          <button type="submit" className="button button--primary" disabled={!username.trim() || setMember.isPending}>
            Add member
          </button>
        </form>
      )}
      <ErrorMessage error={error} message={error ? errorText(error, { action: 'change the members', status: { 404: 'There is no user with this username.' } }) : undefined} />
    </Dialog>
  );
}
