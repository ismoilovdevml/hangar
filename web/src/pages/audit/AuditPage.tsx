import { Fragment, useId, useMemo, useState, type FormEvent } from 'react';
import { getRouteApi, Link, useRouterState } from '@tanstack/react-router';
import { keepPreviousData, useQuery } from '@tanstack/react-query';
import { apiFetch, ApiRequestError } from '../../api/client';
import { useAuditEvents, useCanSystem } from '../../api/ops';
import type { AuditEvent } from '../../api/opsTypes';
import { ErrorNote } from '../../components/ErrorNote';
import { IconChevronRight, IconDownload } from '../../components/opsIcons';
import { PageHeader } from '../../components/PageHeader';
import { Panel } from '../../components/Panel';
import { Pill } from '../../components/Pill';
import { Select } from '../../components/Select';
import { TableScroll } from '../../components/TableScroll';
import {
  ACTION_SUGGESTIONS,
  AUDIT_OUTCOMES,
  AUDIT_RANGES,
  auditExportUrl,
  auditQuery,
  DEFAULT_AUDIT_RANGE,
  describeAudit,
  flattenDetails,
  hasFilters,
  isAuditOutcome,
  isAuditRange,
  isDescribedAction,
  isoToLocalInput,
  outcomeMeta,
  localInputToIso,
  type AuditSearch,
} from '../../lib/audit';
import { relativeTime, zoneLabel } from '../../lib/format';
import { Time } from '../../components/Time';
import { Combobox } from '../../components/Combobox';
import { useDebounced } from '../../lib/useDebounced';
import type { MemberPage } from '../access/api';
import type { RepositoryList } from '../../api/types';

const route = getRouteApi('/app/audit');

/** Text filters are edited locally and applied together, so a half-typed actor does not query. */
interface TextDraft {
  actor: string;
  action: string;
  target: string;
  from: string;
  to: string;
}

/** Suggestions from a server search, with a second line for each. */
interface Suggestions {
  options: string[];
  hint: (option: string) => string | undefined;
}

const quiet = { placeholderData: keepPreviousData, retry: false, staleTime: 30_000 } as const;

function suggestions(rows: [string, string | undefined][]): Suggestions {
  const hints = new Map(rows);
  return { options: rows.map(([o]) => o), hint: (o) => hints.get(o) };
}

/**
 * Usernames for the Actor field from the server's user search, which matches
 * the username, display name and email anywhere: "doe" and "Jane" both
 * find "j.doe@corp.local". Nothing without system:users:read; the
 * field then takes free text only.
 */
function useActorSuggestions(text: string): Suggestions {
  const canList = useCanSystem('users', 'read');
  const q = useDebounced(text.trim().replace(/\*$/, ''), 200);
  const users = useQuery({
    queryKey: ['audit', 'actors', q],
    queryFn: ({ signal }) => apiFetch<MemberPage>('/users', { query: { q, limit: 20 }, signal }),
    enabled: canList,
    ...quiet,
  });
  return useMemo(
    () => suggestions((users.data?.items ?? []).map((u) => [u.username, u.display_name && u.display_name !== u.username ? u.display_name : undefined])),
    [users.data],
  );
}

/**
 * Targets for the Target field: repositories ("nuget" suggests "repo:nuget*"
 * and each matching "repo:nuget-proxy") and, for viewers who may list users,
 * users. Text with another kind ("token:…") gets no suggestions.
 */
function useTargetSuggestions(text: string): Suggestions {
  const canListUsers = useCanSystem('users', 'read');
  const t = useDebounced(text.trim().replace(/\*$/, ''), 200);
  const colon = t.indexOf(':');
  const kind = colon < 0 ? '' : t.slice(0, colon);
  const q = colon < 0 ? t : t.slice(colon + 1);
  const repos = useQuery({
    queryKey: ['audit', 'target-repos', q],
    queryFn: ({ signal }) => apiFetch<RepositoryList>('/repositories', { query: { q, limit: 10 }, signal }),
    enabled: kind === '' || kind === 'repo',
    ...quiet,
  });
  const users = useQuery({
    queryKey: ['audit', 'target-users', q],
    queryFn: ({ signal }) => apiFetch<MemberPage>('/users', { query: { q, limit: 5 }, signal }),
    enabled: canListUsers && (kind === '' || kind === 'user'),
    ...quiet,
  });
  return useMemo(() => {
    const rows: [string, string | undefined][] = [];
    if (kind === '' || kind === 'repo') {
      const found = repos.data?.items ?? [];
      if (q && found.length > 1) rows.push([`repo:${q}*`, 'Every repository starting with this']);
      for (const r of found) rows.push([`repo:${r.name}`, `${r.format} · ${r.type}`]);
    }
    if (kind === '' || kind === 'user') {
      for (const u of users.data?.items ?? []) rows.push([`user:${u.username}`, u.display_name && u.display_name !== u.username ? u.display_name : 'User']);
    }
    return suggestions(rows);
  }, [kind, q, repos.data, users.data]);
}

const toDraft = (s: AuditSearch): TextDraft => ({
  actor: s.actor ?? '',
  action: s.action ?? '',
  target: s.target ?? '',
  from: isoToLocalInput(s.from),
  to: isoToLocalInput(s.to),
});

function EventRow({ e, now }: { e: AuditEvent; now: Date }) {
  const [open, setOpen] = useState(false);
  const detailsId = useId();
  const outcome = outcomeMeta(e.outcome);
  const details = flattenDetails(e.details as Record<string, unknown> | undefined);
  return (
    <>
      <tr className={open ? 'is-open' : undefined}>
        <td className="col-first audit-toggle-cell">
          <button
            type="button"
            className="icon-button icon-button--sm audit-toggle"
            aria-expanded={open}
            aria-controls={detailsId}
            aria-label={`${open ? 'Hide' : 'Show'} details of event ${e.id}`}
            onClick={() => setOpen((v) => !v)}
          >
            <IconChevronRight size={16} />
          </button>
        </td>
        <td className="nowrap audit-time" data-label="">
          <Time value={e.at} zone={false} />
          <span className="audit-sub">{relativeTime(e.at, now)}</span>
        </td>
        <td className="audit-actor" data-label="Actor">
          {e.actor}
        </td>
        <td data-label="Action">
          {isDescribedAction(e.action) ? (
            <span className="cell-stack">
              <span>{describeAudit(e.action, e.target, e.details)}</span>
              <code className="audit-action">{e.action}</code>
            </span>
          ) : (
            <code className="audit-action">{e.action}</code>
          )}
        </td>
        <td className="audit-target" data-priority={2} data-label="Target">
          {e.target}
        </td>
        <td data-label="Outcome">
          <Pill tone={outcome.tone}>{outcome.label}</Pill>
        </td>
        <td className="muted nowrap col-last" data-priority={3} data-label="IP">
          {e.ip ?? '—'}
        </td>
      </tr>
      <tr id={detailsId} className="audit-details" hidden={!open}>
        <td />
        <td colSpan={6} className="col-last">
          {open && (
            <dl className="facts facts--compact">
              <div>
                <dt>Event id</dt>
                <dd>
                  <code>{e.id}</code>
                </dd>
              </div>
              <div>
                <dt>Time</dt>
                <dd>
                  <Time value={e.at} seconds />
                </dd>
              </div>
              {details.length === 0 && (
                <div>
                  <dt>Details</dt>
                  <dd>None recorded</dd>
                </div>
              )}
              {details.map(([k, v]) => (
                <div key={k}>
                  <dt>{k}</dt>
                  <dd>
                    <code>{v}</code>
                  </dd>
                </div>
              ))}
            </dl>
          )}
        </td>
      </tr>
    </>
  );
}

export function AuditPage() {
  const search = route.useSearch();
  const navigate = route.useNavigate();
  const pageCursors = useRouterState({ select: (s) => s.location.state.pageCursors });
  // The window ("last 7 days") is resolved once per set of filters, so paging stays inside it.
  const filterKey = JSON.stringify({ ...search, cursor: undefined });
  const [win, setWin] = useState(() => ({ key: filterKey, now: new Date() }));
  if (win.key !== filterKey) setWin({ key: filterKey, now: new Date() });
  const now = win.now;
  const query = useMemo(() => auditQuery(search, now), [search, now]);
  const events = useAuditEvents(query);
  const ids = { actor: useId(), action: useId(), target: useId(), outcome: useId(), range: useId(), from: useId(), to: useId() };

  const [draft, setDraft] = useState<TextDraft>(() => toDraft(search));
  const actorSuggestions = useActorSuggestions(draft.actor);
  const targetSuggestions = useTargetSuggestions(draft.target);
  const [synced, setSynced] = useState(filterKey);
  if (synced !== filterKey) {
    // The URL changed (applied filters, back button, shared link): adopt it.
    setSynced(filterKey);
    setDraft(toDraft(search));
  }

  const range = search.range ?? DEFAULT_AUDIT_RANGE;
  const setFilter = (patch: Partial<AuditSearch>) => void navigate({ search: (s) => ({ ...s, ...patch, cursor: undefined }) });

  const apply = (e: FormEvent) => {
    e.preventDefault();
    setFilter({
      actor: draft.actor.trim() || undefined,
      action: draft.action.trim() || undefined,
      target: draft.target.trim() || undefined,
      ...(range === 'custom' ? { from: localInputToIso(draft.from), to: localInputToIso(draft.to) } : {}),
    });
  };

  const stack = search.cursor ? (pageCursors ?? []) : [];
  const goNext = () => {
    const next = events.data?.next_cursor;
    // While the next page loads, data is still the previous page's: a second
    // click would push the same cursor again and break Previous.
    if (!next || events.isPlaceholderData) return;
    void navigate({ search: (s) => ({ ...s, cursor: next }), state: { pageCursors: [...stack, search.cursor ?? ''] } });
  };
  const goPrev = () => {
    const prev = stack.length ? stack[stack.length - 1] : '';
    void navigate({ search: (s) => ({ ...s, cursor: prev || undefined }), state: { pageCursors: stack.slice(0, -1) } });
  };

  // Older servers may ignore the outcome filter; never show rows that do not match it.
  const rows = (events.data?.items ?? []).filter((e) => !search.outcome || e.outcome === search.outcome);
  const forbidden = events.error instanceof ApiRequestError && events.error.status === 403;
  const customInvalid = range === 'custom' && !!search.from && !!search.to && search.from >= search.to;

  return (
    <div className="screen">
      <PageHeader
        title="Audit log"
        description={`Every sign-in, change and denied request, newest first. Times are your local time (${zoneLabel()}); exports use UTC.`}
        actions={
          !forbidden && (
            <>
              <a className="button button--secondary" href={auditExportUrl(search, 'csv', now)} download>
                <IconDownload size={16} /> Export CSV
              </a>
              <a className="button button--secondary" href={auditExportUrl(search, 'json', now)} download>
                <IconDownload size={16} /> Export NDJSON
              </a>
            </>
          )
        }
      />

      <Panel aria-label="Audit log filters" className="audit-filters">
        <form className="audit-filters__form" onSubmit={apply} role="search" aria-label="Filter audit events">
          <div className="field">
            <label htmlFor={ids.actor}>Actor</label>
            <Combobox
              id={ids.actor}
              className="input"
              options={actorSuggestions.options}
              hint={actorSuggestions.hint}
              prefiltered
              value={draft.actor}
              onChange={(actor) => setDraft({ ...draft, actor })}
              placeholder="username or service account"
              spellCheck={false}
              aria-describedby={`${ids.actor}-hint`}
            />
            <span className="field__hint" id={`${ids.actor}-hint`}>
              Exact, or a prefix ending in *
            </span>
          </div>
          <div className="field">
            <label htmlFor={ids.action}>Action</label>
            <Combobox
              id={ids.action}
              className="input input--mono"
              options={ACTION_SUGGESTIONS}
              value={draft.action}
              onChange={(action) => setDraft({ ...draft, action })}
              placeholder="repository.*"
              spellCheck={false}
              aria-describedby={`${ids.action}-hint`}
            />
            <span className="field__hint" id={`${ids.action}-hint`}>
              Exact, or a prefix ending in *
            </span>
          </div>
          <div className="field">
            <label htmlFor={ids.target}>Target</label>
            <Combobox
              id={ids.target}
              className="input input--mono"
              options={targetSuggestions.options}
              hint={targetSuggestions.hint}
              prefiltered
              value={draft.target}
              onChange={(target) => setDraft({ ...draft, target })}
              placeholder="repo:npm-*"
              spellCheck={false}
              aria-describedby={`${ids.target}-hint`}
            />
            <span className="field__hint" id={`${ids.target}-hint`}>
              Exact, or a prefix ending in *
            </span>
          </div>
          <div className="field">
            <label htmlFor={ids.outcome}>Outcome</label>
            <Select
              id={ids.outcome}
              value={search.outcome ?? ''}
              options={[{ value: '', label: 'Any outcome' }, ...AUDIT_OUTCOMES.map((o) => ({ value: o.id, label: o.label }))]}
              onChange={(v) => setFilter({ outcome: isAuditOutcome(v) ? v : undefined })}
            />
          </div>
          <div className="field">
            <label htmlFor={ids.range}>Time range</label>
            <Select
              id={ids.range}
              value={range}
              options={AUDIT_RANGES.map((r) => ({ value: r.id, label: r.label }))}
              onChange={(v) => {
                const r = isAuditRange(v) ? v : undefined;
                setFilter(
                  r === 'custom'
                    ? { range: r, from: search.from ?? new Date(Date.now() - 86_400_000).toISOString(), to: search.to }
                    : { range: r === DEFAULT_AUDIT_RANGE ? undefined : r, from: undefined, to: undefined },
                );
              }}
            />
          </div>
          {range === 'custom' && (
            <>
              <div className="field">
                <label htmlFor={ids.from}>From</label>
                <input id={ids.from} className="input" type="datetime-local" value={draft.from} onChange={(e) => setDraft({ ...draft, from: e.target.value })} />
              </div>
              <div className="field">
                <label htmlFor={ids.to}>
                  To <span className="field__optional">(optional)</span>
                </label>
                <input id={ids.to} className="input" type="datetime-local" value={draft.to} onChange={(e) => setDraft({ ...draft, to: e.target.value })} />
              </div>
            </>
          )}
          <div className="audit-filters__actions">
            <button type="submit" className="button button--primary">
              Apply filters
            </button>
            <button
              type="button"
              className="button button--secondary"
              onClick={() => {
                setWin({ key: filterKey, now: new Date() });
                if (search.cursor) void navigate({ search: (s) => ({ ...s, cursor: undefined }) });
              }}
            >
              Refresh
            </button>
            {hasFilters(search) && (
              <Link to="/audit" search={{}} className="button button--secondary">
                Clear
              </Link>
            )}
          </div>
        </form>
        {customInvalid && <p className="field__error">The end of the range must be after its start.</p>}
      </Panel>

      <Panel flush aria-label="Audit events" className="audit-panel">
        {forbidden ? (
          <p className="panel-note">
            Reading the audit log needs the <code className="inline-code">system:audit:read</code> privilege. Ask an administrator for it.
          </p>
        ) : events.isError ? (
          <ErrorNote what="audit events" error={events.error} privilege="system:audit:read" onRetry={() => void events.refetch()} />
        ) : (
          <TableScroll label="Audit events table">
            <table className="data-table data-table--stack audit-table" style={{ minWidth: 920 }} aria-busy={events.isFetching || undefined}>
              <caption className="visually-hidden">Audit events, newest first</caption>
              <thead>
                <tr>
                  <th scope="col" className="col-first">
                    <span className="visually-hidden">Details</span>
                  </th>
                  <th scope="col">Time ({zoneLabel()})</th>
                  <th scope="col">Actor</th>
                  <th scope="col">Action</th>
                  <th scope="col" data-priority={2}>
                    Target
                  </th>
                  <th scope="col">Outcome</th>
                  <th scope="col" className="col-last" data-priority={3}>
                    IP
                  </th>
                </tr>
              </thead>
              <tbody>
                {rows.length === 0 ? (
                  <tr>
                    <td colSpan={7} className="data-table__empty">
                      {events.isPending ? (
                        'Loading…'
                      ) : hasFilters(search) ? (
                        <>
                          No events match these filters.{' '}
                          <Link to="/audit" search={{}}>
                            Clear filters
                          </Link>
                        </>
                      ) : (
                        'No events in this time range.'
                      )}
                    </td>
                  </tr>
                ) : (
                  rows.map((e) => (
                    <Fragment key={e.id}>
                      <EventRow e={e} now={now} />
                    </Fragment>
                  ))
                )}
              </tbody>
            </table>
          </TableScroll>
        )}
        <div className="repo-footer">
          <p className="meta" aria-live="polite">
            {events.data ? `${rows.length} ${rows.length === 1 ? 'event' : 'events'} on this page` : ' '}
          </p>
          <div className="repo-footer__pager">
            <button type="button" className="button button--secondary button--sm" onClick={goPrev} disabled={!search.cursor}>
              Previous
            </button>
            <button type="button" className="button button--secondary button--sm" onClick={goNext} disabled={!events.data?.next_cursor || events.isPlaceholderData}>
              Next
            </button>
          </div>
        </div>
      </Panel>
    </div>
  );
}
