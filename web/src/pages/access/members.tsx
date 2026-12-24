import { useId, useState, type FormEvent } from 'react';
import { ApiRequestError } from '../../api/client';
import { useSession } from '../../api/hooks';
import { DataTable, type Column } from '../../components/DataTable';
import { ErrorNote } from '../../components/ErrorNote';
import { FilterSearch } from '../../components/FilterSearch';
import { Panel } from '../../components/Panel';
import { Pill, StatusDot } from '../../components/Pill';
import { Select } from '../../components/Select';
import { zoneLabel } from '../../lib/format';
import { Time } from '../../components/Time';
import { useNow } from '../../lib/useNow';
import { toast } from '../../lib/toast';
import {
  useCreateMember,
  useDeleteMember,
  useEndUserSession,
  useEndUserSessions,
  useMember,
  useMembers,
  usePermissions,
  useResetPassword,
  useRoles,
  useRequirePasswordChange,
  useResetUserMfa,
  useSetDisabled,
  useTokens,
  useUnlock,
  useUpdateMember,
  useUserSessions,
  type Member,
  type MemberInput,
  type SessionInfo,
} from './api';
import {
  ACTIONS,
  describePrivilege,
  describeUserAgent,
  expiryText,
  generatePassword,
  groupSessions,
  groupRepoAccess,
  nameList,
  roleTone,
  type MemberFilters,
  SOURCE_LABEL,
  SYSTEM_AREAS,
  USER_STATUS_META,
  USERNAME_RE,
  userStatus,
  type UserStatus,
} from './model';
import { CreateTokenDialog, TokenTable } from './tokens';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { Dialog } from '../../components/Dialog';
import { Avatar, Field, FormError, Notice } from './ui';

const STATUS_OPTIONS: { value: UserStatus | ''; label: string }[] = [
  { value: '', label: 'Any' },
  { value: 'active', label: 'Active' },
  { value: 'locked', label: 'Locked' },
  { value: 'disabled', label: 'Disabled' },
];

export const MEMBER_PAGE_SIZE = 50;

/* ---------------------------------------------------------------- list */

interface MembersTabProps {
  kind: 'user' | 'service_account';
  filters: MemberFilters;
  onFilters: (f: MemberFilters) => void;
  onOpen: (id: string) => void;
}

export function MembersTab({ kind, filters, onFilters, onOpen }: MembersTabProps) {
  const now = useNow();
  const [cursors, setCursors] = useState<string[]>([]);
  const cursor = cursors[cursors.length - 1];
  const list = useMembers({ kind, q: filters.q, role: filters.role, status: filters.status, limit: MEMBER_PAGE_SIZE, cursor });
  const roles = useRoles();
  const roleId = useId();
  const statusId = useId();
  const sa = kind === 'service_account';
  const filterKey = `${filters.q}|${filters.role}|${filters.status}|${kind}`;
  // New filters start again from the first page.
  const [lastKey, setLastKey] = useState(filterKey);
  if (lastKey !== filterKey) {
    setLastKey(filterKey);
    setCursors([]);
  }

  const columns: Column<Member>[] = [
    {
      key: 'member',
      header: sa ? 'Service account' : 'Member',
      className: 'col-first',
      cell: (m) => (
        <button type="button" className="member-cell" onClick={() => onOpen(m.id)} aria-label={`Open ${m.display_name || m.username}`}>
          <Avatar name={m.display_name || m.username} />
          <span className="cell-stack">
            <span className="cell-strong">{sa ? m.username : m.display_name || m.username}</span>
            <span className="meta">{sa ? m.description || 'service account' : (m.email ?? m.username)}</span>
          </span>
        </button>
      ),
    },
    {
      key: 'roles',
      priority: 2,
      header: 'Role',
      cell: (m) =>
        m.roles.length ? (
          <span className="pill-row">
            {m.roles.map((r) => (
              <Pill key={r} tone={roleTone(r)}>
                {r}
              </Pill>
            ))}
          </span>
        ) : (
          <span className="meta">No role</span>
        ),
    },
    { key: 'source', priority: 3, header: 'Source', className: 'muted', cell: (m) => (sa ? 'Token' : (SOURCE_LABEL[m.source] ?? m.source)) },
    ...(sa
      ? []
      : [
          {
            key: 'mfa',
            priority: 2 as const,
            header: 'Two-factor',
            className: 'nowrap',
            cell: (m: Member) => <TwoFactorState member={m} />,
          },
        ]),
    {
      key: 'tokens',
      priority: 3,
      header: 'Tokens',
      className: 'muted nowrap',
      cell: (m) => (m.token_count ? `${m.token_count} active` : '—'),
    },
    {
      key: 'active',
      priority: 3,
      header: 'Last active',
      className: 'muted nowrap',
      cell: (m) => (m.last_active_at ? <Time value={m.last_active_at} mode="relative" now={now} /> : 'Never'),
    },
    {
      key: 'status',
      header: 'Status',
      className: 'col-last nowrap',
      cell: (m) => {
        const st = USER_STATUS_META[userStatus(m, now)];
        return (
          <span className="pill-row">
            <StatusDot tone={st.tone} label={st.label} />
            {m.must_change_password && <MustChangeBadge />}
          </span>
        );
      },
    },
  ];

  return (
    <Panel flush aria-label={sa ? 'Service accounts' : 'Members'}>
      <div className="repo-toolbar">
        <FilterSearch value={filters.q ?? ''} label={sa ? 'Search service accounts' : 'Search members'} onChange={(q) => onFilters({ ...filters, q })} />
        <div className="repo-toolbar__filters">
          <div className="filter-select">
            <label htmlFor={roleId} className="filter-select__label">
              Role
            </label>
            <Select
              id={roleId}
              variant="inline"
              value={filters.role ?? ''}
              placeholder={filters.role ?? 'Any'}
              options={[{ value: '', label: 'Any' }, ...(roles.data?.items ?? []).map((r) => ({ value: r.name, label: r.name }))]}
              onChange={(v) => onFilters({ ...filters, role: v || undefined })}
            />
          </div>
          <div className="filter-select">
            <label htmlFor={statusId} className="filter-select__label">
              Status
            </label>
            <Select<UserStatus | ''>
              id={statusId}
              variant="inline"
              value={filters.status ?? ''}
              options={STATUS_OPTIONS}
              onChange={(v) => onFilters({ ...filters, status: v || undefined })}
            />
          </div>
        </div>
      </div>
      {list.isError ? (
        <ErrorNote what={sa ? 'service accounts' : 'members'} error={list.error} privilege="system:users:read" onRetry={() => void list.refetch()} />
      ) : (
        <DataTable
          caption={sa ? 'Service accounts' : 'Members'}
          columns={columns}
          rows={list.data?.items ?? []}
          rowKey={(m) => m.id}
          busy={list.isFetching}
          minWidth={820}
          loading={list.isPending} empty={filters.q || filters.role || filters.status ? 'Nobody matches these filters.' : sa ? 'No service accounts yet.' : 'No members yet.'}
        />
      )}
      <div className="repo-footer">
        <p className="meta" aria-live="polite">
          {list.data ? `${list.data.items.length} shown` : ' '}
        </p>
        <div className="repo-footer__pager">
          <button type="button" className="button button--secondary button--sm" disabled={!cursors.length} onClick={() => setCursors((c) => c.slice(0, -1))}>
            Previous
          </button>
          <button
            type="button"
            className="button button--secondary button--sm"
            disabled={!list.data?.next_cursor}
            onClick={() => list.data?.next_cursor && setCursors((c) => [...c, list.data!.next_cursor!])}
          >
            Next
          </button>
        </div>
      </div>
    </Panel>
  );
}

/* ---------------------------------------------------------------- create / edit */

function RolePicker({ value, onChange }: { value: string[]; onChange: (v: string[]) => void }) {
  const roles = useRoles();
  return (
    <fieldset className="fieldset">
      <legend className="field__label">Roles</legend>
      {roles.isPending && <p className="meta">Loading roles…</p>}
      <div className="option-grid">
        {(roles.data?.items ?? []).map((r) => (
          <label key={r.id} className={value.includes(r.name) ? 'option is-on' : 'option'}>
            <input
              type="checkbox"
              checked={value.includes(r.name)}
              onChange={() => onChange(value.includes(r.name) ? value.filter((x) => x !== r.name) : [...value, r.name])}
            />
            <span>
              <span className="option__title">{r.name}</span>
              <span className="option__hint">{r.description || r.privileges.map(describePrivilege).join('; ') || 'No privileges'}</span>
            </span>
          </label>
        ))}
      </div>
    </fieldset>
  );
}

interface MemberDialogProps {
  kind: 'user' | 'service_account';
  member?: Member;
  onClose: () => void;
  onCreated?: (m: Member) => void;
}

/** Create a member or service account, or edit one (name, email, description, roles). */
export function MemberDialog({ kind, member, onClose, onCreated }: MemberDialogProps) {
  const sa = kind === 'service_account';
  const [username, setUsername] = useState(member?.username ?? '');
  const [displayName, setDisplayName] = useState(member?.display_name ?? '');
  const [email, setEmail] = useState(member?.email ?? '');
  const [description, setDescription] = useState(member?.description ?? '');
  const [password, setPassword] = useState('');
  const [roles, setRoles] = useState<string[]>(member?.roles ?? (sa ? ['CI deployer'] : ['Reader']));
  const [submitted, setSubmitted] = useState(false);
  const create = useCreateMember();
  const update = useUpdateMember();
  const save = member ? update : create;
  const ids = { user: useId(), name: useId(), email: useId(), desc: useId(), pw: useId() };
  const external = member && member.source !== 'local';

  // A name the server already has comes back as 409: it belongs under the name field, not in a banner.
  const taken = save.error instanceof ApiRequestError && save.error.status === 409 && !member;
  const errors = {
    username: !username.trim()
      ? sa
        ? 'Enter a name.'
        : 'Enter a username.'
      : !USERNAME_RE.test(username)
        ? 'Start with a letter or digit; letters, digits and . _ @ + - only.'
        : taken
          ? `${sa ? 'A service account' : 'A member'} named ${username} already exists.`
          : null,
    email: email && !/^[^\s@]+@[^\s@]+$/.test(email) ? 'Enter a valid email address.' : null,
    password: !member && !sa && password.length < 12 ? 'At least 12 characters (the server may require more).' : null,
  };

  const submit = (e: FormEvent) => {
    e.preventDefault();
    setSubmitted(true);
    if (errors.username || errors.email || errors.password) return;
    const body: MemberInput = { username, kind, roles, display_name: displayName, email };
    if (sa) body.description = description;
    if (member)
      update.mutate(
        { id: member.id, body },
        {
          onSuccess: () => {
            onClose();
            toast(`Saved ${username}.`);
          },
        },
      );
    else {
      if (!sa) body.password = password;
      create.mutate(body, {
        onSuccess: (m) => {
          onCreated?.(m);
          onClose();
          toast(sa ? `Service account ${m.username} created.` : `Member ${m.username} added.`);
        },
        onError: (err) => {
          if (err instanceof ApiRequestError && err.status === 409) document.getElementById(ids.user)?.focus();
        },
      });
    }
  };

  return (
    <Dialog
      title={member ? `Edit ${member.display_name || member.username}` : sa ? 'New service account' : 'Add member'}
      description={
        sa
          ? 'Service accounts have no password. CI systems use their tokens, which an administrator creates.'
          : member
            ? undefined
            : 'Creates a local account with a password. People from single sign-on appear here after their first sign-in.'
      }
      onClose={onClose}
    >
      <form className="dialog-form" onSubmit={submit} noValidate>
        <div className="form-grid">
          <Field id={ids.user} label={sa ? 'Name' : 'Username'} error={(submitted || taken) && errors.username}>
            <input
              className="input"
              value={username}
              onChange={(e) => {
                if (taken) save.reset();
                setUsername(e.target.value);
              }}
              autoComplete="off"
              spellCheck={false}
              readOnly={!!external}
              data-autofocus
            />
          </Field>
          <Field id={ids.name} label={<>Display name <span className="field__optional">(optional)</span></>}>
            <input className="input" value={displayName} onChange={(e) => setDisplayName(e.target.value)} maxLength={200} readOnly={!!external} />
          </Field>
          {!sa && (
            <Field id={ids.email} label={<>Email <span className="field__optional">(optional)</span></>} error={submitted && errors.email}>
              <input type="email" className="input" value={email} onChange={(e) => setEmail(e.target.value)} readOnly={!!external} />
            </Field>
          )}
          {sa && (
            <Field id={ids.desc} wide label={<>What uses it <span className="field__optional">(optional)</span></>}>
              <input className="input" value={description} onChange={(e) => setDescription(e.target.value)} placeholder="e.g. GitLab runners, group infra" maxLength={1000} />
            </Field>
          )}
          {!member && !sa && (
            <Field
              id={ids.pw}
              label="Initial password"
              error={submitted && errors.password}
              hint="Share it privately; they can change it under My account."
              addon={
                <button type="button" className="button button--secondary button--sm" onClick={() => setPassword(generatePassword())}>
                  Generate
                </button>
              }
            >
              <input className="input input--mono" type="text" value={password} onChange={(e) => setPassword(e.target.value)} autoComplete="new-password" />
            </Field>
          )}
        </div>
        <RolePicker value={roles} onChange={setRoles} />
        {!taken && <FormError error={save.error} />}
        <div className="dialog-actions">
          <button type="button" className="button button--secondary" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="button button--primary" disabled={save.isPending}>
            {save.isPending ? 'Saving…' : member ? 'Save changes' : sa ? 'Create service account' : 'Add member'}
          </button>
        </div>
      </form>
    </Dialog>
  );
}

function ResetPasswordDialog({ member, onClose }: { member: Member; onClose: () => void }) {
  const [password, setPassword] = useState('');
  const [done, setDone] = useState(false);
  const reset = useResetPassword();
  const id = useId();
  return (
    <Dialog title={`Reset password for ${member.display_name || member.username}`} description="Sets a new password, clears any lockout and signs them out everywhere." onClose={onClose}>
      {done ? (
        <div className="dialog-form">
          <Notice message="Password set. Share it with them privately." />
          <div className="dialog-actions">
            <button type="button" className="button button--primary" onClick={onClose}>
              Done
            </button>
          </div>
        </div>
      ) : (
        <form
          className="dialog-form"
          onSubmit={(e) => {
            e.preventDefault();
            reset.mutate({ id: member.id, password }, { onSuccess: () => setDone(true) });
          }}
        >
          <Field
            id={id}
            label="New password"
            addon={
              <button type="button" className="button button--secondary button--sm" onClick={() => setPassword(generatePassword())}>
                Generate
              </button>
            }
          >
            <input className="input input--mono" value={password} onChange={(e) => setPassword(e.target.value)} autoComplete="new-password" data-autofocus />
          </Field>
          <FormError error={reset.error} />
          <div className="dialog-actions">
            <button type="button" className="button button--secondary" onClick={onClose}>
              Cancel
            </button>
            <button type="submit" className="button button--primary" disabled={!password || reset.isPending}>
              Set password
            </button>
          </div>
        </form>
      )}
    </Dialog>
  );
}

/* ---------------------------------------------------------------- sessions */

interface SessionListProps {
  sessions: SessionInfo[];
  onEnd: (s: SessionInfo) => void;
  busy?: boolean;
}

/** Devices shown before "Show all", and sessions of one device before "Show more". */
const DEVICES_SHOWN = 5;
const DEVICE_SESSIONS_SHOWN = 10;

function SessionRow({ s, onEnd, now, nested }: { s: SessionInfo; onEnd: (s: SessionInfo) => void; now: Date; nested?: boolean }) {
  return (
    <li className={nested ? 'session-list__row session-list__row--nested' : 'session-list__row'}>
      <span className="cell-stack">
        {!nested && (
          <span className="cell-strong">
            {describeUserAgent(s.user_agent)} {s.current && <Pill tone="ok">This session</Pill>}
          </span>
        )}
        <span className="meta">
          {nested ? '' : `${s.ip ?? 'unknown address'} · `}signed in <Time value={s.created_at} mode="date" /> · active{' '}
          <Time value={s.last_seen_at} mode="relative" now={now} inline /> · expires{' '}
          {expiryText(s.expires_at, now)}
          {s.remember ? ' · remembered' : ''}
          {nested && s.current && ' · this session'}
        </span>
      </span>
      <button type="button" className="button button--secondary button--sm" onClick={() => onEnd(s)} aria-label={s.current ? 'Sign out of this session' : `End session from ${s.ip ?? 'unknown address'}`}>
        {s.current ? 'Sign out' : 'End'}
      </button>
    </li>
  );
}

/** Signed-in sessions, one row per device and address; a device with several sessions opens to list them. */
export function SessionList({ sessions, onEnd, busy }: SessionListProps) {
  const now = useNow();
  const [allDevices, setAllDevices] = useState(false);
  const [open, setOpen] = useState<Record<string, number>>({});
  const groups = groupSessions(sessions);
  if (sessions.length === 0) return <p className="meta">No active sessions.</p>;
  const shown = allDevices ? groups : groups.slice(0, DEVICES_SHOWN);
  return (
    <>
      <ul className="session-list" aria-busy={busy || undefined}>
        {shown.map((g) => {
          if (g.sessions.length === 1) return <SessionRow key={g.key} s={g.sessions[0]!} onEnd={onEnd} now={now} />;
          const limit = open[g.key];
          const newest = g.sessions[0]!;
          return (
            <li key={g.key} className="session-list__group">
              <div className="session-list__row">
                <span className="cell-stack">
                  <span className="cell-strong">
                    {g.device} {g.current && <Pill tone="ok">This session</Pill>} <Pill tone="neutral">{g.sessions.length} sessions</Pill>
                  </span>
                  <span className="meta">
                    {g.ip ?? 'unknown address'} · active <Time value={newest.last_seen_at} mode="relative" now={now} inline />
                  </span>
                </span>
                <button
                  type="button"
                  className="button button--secondary button--sm"
                  aria-expanded={limit !== undefined}
                  onClick={() => setOpen((o) => (o[g.key] === undefined ? { ...o, [g.key]: DEVICE_SESSIONS_SHOWN } : Object.fromEntries(Object.entries(o).filter(([k]) => k !== g.key))))}
                >
                  {limit === undefined ? `Show ${g.sessions.length}` : 'Hide'}
                </button>
              </div>
              {limit !== undefined && (
                <ul className="session-list session-list--nested" aria-label={`Sessions of ${g.device} at ${g.ip ?? 'an unknown address'}`}>
                  {g.sessions.slice(0, limit).map((s) => (
                    <SessionRow key={s.id} s={s} onEnd={onEnd} now={now} nested />
                  ))}
                  {g.sessions.length > limit && (
                    <li className="session-list__more">
                      <button type="button" className="link-button" onClick={() => setOpen((o) => ({ ...o, [g.key]: limit + DEVICE_SESSIONS_SHOWN }))}>
                        Show {Math.min(DEVICE_SESSIONS_SHOWN, g.sessions.length - limit)} more of {g.sessions.length - limit}
                      </button>
                    </li>
                  )}
                </ul>
              )}
            </li>
          );
        })}
      </ul>
      {groups.length > DEVICES_SHOWN && (
        <p className="meta session-list__footer">
          {sessions.length} sessions on {groups.length} devices.{' '}
          <button type="button" className="link-button" onClick={() => setAllDevices((v) => !v)}>
            {allDevices ? `Show the ${DEVICES_SHOWN} most recent` : `Show all ${groups.length} devices`}
          </button>
        </p>
      )}
    </>
  );
}

/* ---------------------------------------------------------------- drawer */

type DrawerTab = 'overview' | 'tokens' | 'sessions' | 'permissions';

interface UserDrawerProps {
  id: string;
  canWrite: boolean;
  canDelete: boolean;
  canManageTokens: boolean;
  /** system:users:admin: may turn off another user's two-factor sign-in. */
  canAdmin?: boolean;
  onClose: () => void;
}

/** Everything about one member or service account: roles, tokens, sessions, effective permissions. */
export function UserDrawer({ id, canWrite, canDelete, canManageTokens, canAdmin = false, onClose }: UserDrawerProps) {
  const now = useNow();
  const session = useSession();
  const member = useMember(id);
  const [tab, setTab] = useState<DrawerTab>('overview');
  const [dialog, setDialog] = useState<'edit' | 'reset' | 'requireChange' | 'resetMfa' | 'delete' | 'disable' | 'endAll' | 'token' | null>(null);
  const [notice, setNotice] = useState('');
  const setDisabled = useSetDisabled();
  const unlock = useUnlock();
  const requireChange = useRequirePasswordChange();
  const resetMfa = useResetUserMfa();
  const del = useDeleteMember();
  const endAll = useEndUserSessions();
  const m = member.data;
  const self = m?.id === session.data?.user.id;
  const sa = m?.kind === 'service_account';
  const status = m ? userStatus(m, now) : 'active';

  const tabs: { id: DrawerTab; label: string }[] = [
    { id: 'overview', label: 'Overview' },
    { id: 'tokens', label: 'Tokens' },
    ...(sa ? [] : [{ id: 'sessions' as const, label: 'Sessions' }]),
    { id: 'permissions', label: 'Permissions' },
  ];

  return (
    <Dialog title={m ? m.display_name || m.username : 'Loading…'} description={m ? (sa ? 'Service account' : m.username) : undefined} onClose={onClose} variant="drawer">
      {member.isError && <ErrorNote what="this member" error={member.error} onRetry={() => void member.refetch()} />}
      {m && (
        <div className="drawer">
          <div className="drawer__status">
            <Avatar name={m.display_name || m.username} size={44} />
            <StatusDot tone={USER_STATUS_META[status].tone} label={USER_STATUS_META[status].label} />
            {status === 'locked' && m.locked_until && (
              <span className="meta">
                unlocks at <Time value={m.locked_until} mode="short" /> ({zoneLabel(new Date(m.locked_until))}), {expiryText(m.locked_until)}
              </span>
            )}
            {m.must_change_password && <MustChangeBadge />}
          </div>
          {notice && <Notice message={notice} />}
          {canWrite && (
            <div className="drawer__actions">
              <button type="button" className="button button--secondary button--sm" onClick={() => setDialog('edit')}>
                Edit
              </button>
              {status === 'locked' && (
                <button type="button" className="button button--secondary button--sm" onClick={() => unlock.mutate(m.id, { onSuccess: () => setNotice('Account unlocked.') })}>
                  Unlock
                </button>
              )}
              {m.source === 'local' && !sa && !self && (
                <button type="button" className="button button--secondary button--sm" onClick={() => setDialog('reset')}>
                  Reset password
                </button>
              )}
              {m.source === 'local' && !sa && !self && m.password_set && !m.must_change_password && (
                <button type="button" className="button button--secondary button--sm" onClick={() => setDialog('requireChange')}>
                  Require password change
                </button>
              )}
              {canAdmin && !sa && !self && m.mfa_enabled && (
                <button type="button" className="button button--secondary button--sm" onClick={() => setDialog('resetMfa')}>
                  Turn off two-factor
                </button>
              )}
              {!sa && !self && (
                <button type="button" className="button button--secondary button--sm" onClick={() => setDialog('endAll')}>
                  Sign out everywhere
                </button>
              )}
              {!self &&
                (m.disabled ? (
                  <button type="button" className="button button--secondary button--sm" onClick={() => setDisabled.mutate({ id: m.id, disabled: false }, { onSuccess: () => setNotice('Account enabled.') })}>
                    Enable
                  </button>
                ) : (
                  <button type="button" className="button button--secondary button--sm" onClick={() => setDialog('disable')}>
                    Disable
                  </button>
                ))}
              {canDelete && !self && (
                <button type="button" className="button button--danger-ghost button--sm" onClick={() => setDialog('delete')}>
                  Delete
                </button>
              )}
            </div>
          )}
          <FormError error={unlock.error ?? setDisabled.error} />

          <div className="tabs" role="tablist" aria-label="Details">
            {tabs.map((t) => (
              <button
                key={t.id}
                type="button"
                role="tab"
                id={`drawer-tab-${t.id}`}
                aria-selected={tab === t.id}
                aria-controls={`drawer-panel-${t.id}`}
                className={tab === t.id ? 'tabs__item is-active' : 'tabs__item'}
                onClick={() => setTab(t.id)}
              >
                {t.label}
              </button>
            ))}
          </div>
          <div role="tabpanel" id={`drawer-panel-${tab}`} aria-labelledby={`drawer-tab-${tab}`} className="drawer__panel">
            {tab === 'overview' && <Overview member={m} />}
            {tab === 'tokens' && (
              <OwnerTokens owner={m.username} canCreate={sa && canManageTokens} onCreate={() => setDialog('token')} />
            )}
            {tab === 'sessions' && <UserSessions id={m.id} canWrite={canWrite} />}
            {tab === 'permissions' && <PermissionsReport id={m.id} />}
          </div>
        </div>
      )}
      {m && dialog === 'edit' && <MemberDialog kind={m.kind} member={m} onClose={() => setDialog(null)} />}
      {m && dialog === 'reset' && <ResetPasswordDialog member={m} onClose={() => setDialog(null)} />}
      {m && dialog === 'token' && <CreateTokenDialog owner={m.username} ownerId={m.id} onClose={() => setDialog(null)} />}
      {m && dialog === 'requireChange' && (
        <ConfirmDialog
          title="Require a password change at next sign-in?"
          confirmLabel="Require password change"
          onConfirm={() => requireChange.mutateAsync(m.id).then(() => setNotice('They must set a new password at their next sign-in.'))}
          onClose={() => setDialog(null)}
        >
          {m.display_name || m.username} must set a new password before they can do anything else, including in a browser tab that
          is already open. Their access tokens keep working.
        </ConfirmDialog>
      )}
      {m && dialog === 'resetMfa' && (
        <ConfirmDialog
          title={`Turn off two-factor sign-in for ${m.display_name || m.username}?`}
          confirmLabel="Turn off two-factor"
          tone="danger"
          onConfirm={() => resetMfa.mutateAsync(m.id).then(() => setNotice('Two-factor sign-in turned off. They were signed out everywhere.'))}
          onClose={() => setDialog(null)}
        >
          For someone who lost their phone and their recovery codes. Their authenticator app and recovery codes stop working, and they are
          signed out everywhere; they then sign in with their password alone and can set it up again. Their access tokens keep working. Check
          who is asking before you do this.
        </ConfirmDialog>
      )}
      {m && dialog === 'disable' && (
        <ConfirmDialog
          title={`Disable ${m.display_name || m.username}?`}
          confirmLabel="Disable account"
          tone="danger"
          onConfirm={() => setDisabled.mutateAsync({ id: m.id, disabled: true }).then(() => setNotice('Account disabled.'))}
          onClose={() => setDialog(null)}
        >
          They are signed out at once and their tokens stop working until you enable the account again. Nothing is deleted.
        </ConfirmDialog>
      )}
      {m && dialog === 'endAll' && (
        <ConfirmDialog
          title={`Sign ${m.display_name || m.username} out everywhere?`}
          confirmLabel="End all sessions"
          onConfirm={() => endAll.mutateAsync(m.id).then((r) => setNotice(`${r.ended} session${r.ended === 1 ? '' : 's'} ended.`))}
          onClose={() => setDialog(null)}
        >
          Every browser session ends and short-lived registry logins are revoked. Personal access tokens keep working; revoke them under Tokens.
        </ConfirmDialog>
      )}
      {m && dialog === 'delete' && (
        <ConfirmDialog
          title={`Delete ${m.username}?`}
          confirmLabel="Delete permanently"
          tone="danger"
          typeToConfirm={m.username}
          onConfirm={async () => {
            await del.mutateAsync(m.id);
            onClose();
            toast(`Deleted ${m.username}.`);
          }}
          onClose={() => setDialog(null)}
        >
          The account, its {m.token_count} token{m.token_count === 1 ? '' : 's'}, sessions and role bindings are deleted. The audit log keeps its history. To keep the
          account but block it, disable it instead.
        </ConfirmDialog>
      )}
    </Dialog>
  );
}

function Overview({ member: m }: { member: Member }) {
  const now = useNow();
  return (
    <dl className="summary__list">
      <dt>{m.kind === 'service_account' ? 'Name' : 'Username'}</dt>
      <dd className="mono">{m.username}</dd>
      {m.email && (
        <>
          <dt>Email</dt>
          <dd>{m.email}</dd>
        </>
      )}
      {m.description && (
        <>
          <dt>Used by</dt>
          <dd>{m.description}</dd>
        </>
      )}
      <dt>Signs in with</dt>
      <dd>{m.kind === 'service_account' ? 'Tokens only' : `${SOURCE_LABEL[m.source] ?? m.source}${m.source === 'local' && !m.password_set ? ' (no password set)' : ''}`}</dd>
      {m.kind !== 'service_account' && (
        <>
          <dt>Two-factor sign-in</dt>
          <dd>
            <TwoFactorState member={m} />
          </dd>
        </>
      )}
      <dt>Roles</dt>
      <dd>
        {m.roles.length ? (
          <span className="pill-row">
            {m.roles.map((r) => (
              <Pill key={r} tone={roleTone(r)}>
                {r}
              </Pill>
            ))}
          </span>
        ) : (
          'None'
        )}
      </dd>
      <dt>Live tokens</dt>
      <dd>{m.token_count}</dd>
      <dt>Last active</dt>
      <dd>{m.last_active_at ? <Time value={m.last_active_at} mode="relative" now={now} /> : 'Never'}</dd>
      {m.created_at && (
        <>
          <dt>Created</dt>
          <dd>
            <Time value={m.created_at} mode="date" />
          </dd>
        </>
      )}
    </dl>
  );
}

function OwnerTokens({ owner, canCreate, onCreate }: { owner: string; canCreate: boolean; onCreate: () => void }) {
  const tokens = useTokens({ owner, limit: 100 });
  return (
    <div className="drawer__section">
      {canCreate && (
        <button type="button" className="button button--secondary button--sm" onClick={onCreate}>
          New token
        </button>
      )}
      {tokens.isError ? (
        <ErrorNote what={`the tokens of ${owner}`} error={tokens.error} onRetry={() => void tokens.refetch()} />
      ) : (
        <TokenTable caption={`Tokens of ${owner}`} tokens={tokens.data?.items ?? []} busy={tokens.isFetching} loading={tokens.isPending} empty={'No tokens.'} />
      )}
    </div>
  );
}

function UserSessions({ id, canWrite }: { id: string; canWrite: boolean }) {
  const sessions = useUserSessions(id);
  const end = useEndUserSession();
  if (sessions.isError) return <ErrorNote what="the sessions" error={sessions.error} onRetry={() => void sessions.refetch()} />;
  if (!sessions.data) return <p className="meta">Loading…</p>;
  return (
    <div className="drawer__section">
      <SessionList sessions={sessions.data.items} busy={end.isPending} onEnd={(s) => canWrite && end.mutate({ id, sid: s.id })} />
      <FormError error={end.error} />
    </div>
  );
}

const ACTION_SHORT: Record<string, string> = Object.fromEntries(ACTIONS.map((a) => [a.id, a.label]));

/** Effective permissions: per repository and area, the allowed actions and why. */
/** Above this many repositories the report summarises them instead of listing each one. */
const REPO_LIST_LIMIT = 6;

export function PermissionsReport({ id }: { id: string }) {
  const report = usePermissions(id);
  const [filter, setFilter] = useState('');
  const [showAll, setShowAll] = useState(false);
  const filterId = useId();
  const listId = useId();
  if (report.isError) return <ErrorNote what="the permissions" error={report.error} onRetry={() => void report.refetch()} />;
  const r = report.data;
  if (!r) return <p className="meta">Loading…</p>;
  const repos = r.repositories.filter((x) => !filter || x.name.includes(filter.trim().toLowerCase()));
  const why = (grants: (typeof r.repositories)[number]['grants'], action: string) =>
    grants
      .filter((g) => g.action === action)
      .map((g) => (g.source === 'anonymous' ? 'anonymous read' : `${g.role} (${g.privilege})`))
      .join(', ');
  const actionPills = (actions: string[]) => (
    <span className="pill-row">
      {actions.map((a) => (
        <Pill key={a} tone={a === 'read' ? 'neutral' : a === 'admin' ? 'violet' : 'info'}>
          {ACTION_SHORT[a] ?? a}
        </Pill>
      ))}
    </span>
  );
  const total = r.repositories.length;
  const summarise = total > REPO_LIST_LIMIT;
  const groups = summarise ? groupRepoAccess(r.repositories) : [];
  return (
    <div className="drawer__section">
      {(r.disabled || r.locked) && (
        <p className="warn-note">
          {r.disabled ? 'This account is disabled' : 'This account is locked'}: none of this applies right now.
        </p>
      )}
      <h3 className="dialog-section__title">Administration</h3>
      {r.system.length === 0 ? (
        <p className="meta">No administrative rights.</p>
      ) : (
        <ul className="perm-list">
          {r.system.map((s) => (
            <li key={s.resource} className="perm-list__row">
              <span className="cell-strong">{SYSTEM_AREAS.find((a) => a.id === s.name)?.label ?? s.name}</span>
              <span className="pill-row">
                {s.actions.map((a) => (
                  <Pill key={a} tone="info">
                    <span title={why(s.grants, a)}>{ACTION_SHORT[a] ?? a}</span>
                  </Pill>
                ))}
              </span>
            </li>
          ))}
        </ul>
      )}
      <h3 className="dialog-section__title">Repositories ({total})</h3>
      {total === 0 ? (
        <p className="meta">No access to any repository.</p>
      ) : (
        <>
          {summarise && (
            <ul className="perm-list" aria-label="Repository access, summarised">
              {groups.map((g, i) => {
                const names = g.repos.map((x) => x.name);
                return (
                  <li key={names[0]} className="perm-list__row">
                    <span className="cell-stack">
                      <span className="cell-strong">
                        {g.repos.length === total ? `All ${total} repositories` : i === 0 && g.repos.length > 1 ? `${g.repos.length} repositories` : nameList(names)}
                      </span>
                      {i === 0 && g.repos.length > 1 && g.repos.length < total && <span className="meta">Every repository not listed below</span>}
                    </span>
                    <span className="cell-stack perm-list__grants">
                      {actionPills(g.actions)}
                      <span className="meta">{g.actions.map((a) => `${ACTION_SHORT[a]}: ${why(g.grants, a)}`).join(' · ')}</span>
                    </span>
                  </li>
                );
              })}
            </ul>
          )}
          {summarise && (
            <button type="button" className="button button--secondary button--sm perm-list__toggle" aria-expanded={showAll} aria-controls={listId} onClick={() => setShowAll(!showAll)}>
              {showAll ? 'Hide the per-repository list' : `Show all ${total} repositories`}
            </button>
          )}
          {(!summarise || showAll) && (
            <div id={listId} className="perm-list__all">
              {summarise && (
                <>
                  <label className="visually-hidden" htmlFor={filterId}>
                    Filter repositories
                  </label>
                  <input id={filterId} className="input input--sm" placeholder="Filter repositories" value={filter} onChange={(e) => setFilter(e.target.value)} />
                </>
              )}
              <ul className="perm-list" aria-label="Repository access, one by one">
                {repos.map((x) => (
                  <li key={x.resource} className="perm-list__row">
                    <span className="cell-stack">
                      <span className="cell-strong mono">{x.name}</span>
                      <span className="meta">
                        {x.format} · {x.type}
                        {x.anonymous_read ? ' · anonymous read' : ''}
                      </span>
                    </span>
                    <span className="cell-stack perm-list__grants">
                      {actionPills(x.actions)}
                      <span className="meta">{x.actions.map((a) => `${ACTION_SHORT[a]}: ${why(x.grants, a)}`).join(' · ')}</span>
                    </span>
                  </li>
                ))}
              </ul>
            </div>
          )}
        </>
      )}
      {r.notes.map((n) => (
        <p key={n} className="meta">
          {n}
        </p>
      ))}
    </div>
  );
}

/** Two-factor sign-in of a member: on or off for password accounts; single sign-on has its own. */
function TwoFactorState({ member: m }: { member: Member }) {
  if (m.mfa_enabled) return <Pill tone="ok">On</Pill>;
  if (m.source !== 'local' && m.source !== 'ldap') return <span className="meta">Identity provider</span>;
  return <span className="meta">Off</span>;
}

/** The member has to set a new password before they can do anything else. */
function MustChangeBadge() {
  return <Pill tone="warn">Must change password</Pill>;
}
