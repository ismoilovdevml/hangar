import { useState } from 'react';
import { Link } from '@tanstack/react-router';
import { useDecidePromotion, usePromotionRequests } from '../../api/catalog';
import { useSession } from '../../api/hooks';
import { allows } from '../../lib/privileges';
import type { PendingPromotion } from '../../api/types';
import { DataTable, type Column } from '../../components/DataTable';
import { ErrorNote } from '../../components/ErrorNote';
import { PageHeader } from '../../components/PageHeader';
import { Panel } from '../../components/Panel';
import { Pill } from '../../components/Pill';
import { Time } from '../../components/Time';
import { errorText } from '../../lib/apiError';
import { toast } from '../../lib/toast';
import './promotions.css';

const STATUS: Record<PendingPromotion['status'], { label: string; tone: 'info' | 'ok' | 'neutral' | 'bad' }> = {
  pending: { label: 'Waiting', tone: 'info' },
  approved: { label: 'Approved', tone: 'ok' },
  rejected: { label: 'Rejected', tone: 'neutral' },
  failed: { label: 'Failed', tone: 'bad' },
};

const coords = (p: PendingPromotion) => `${p.namespace ? `${p.namespace}/` : ''}${p.name}@${p.version}`;

/**
 * Promotions into repositories that need a second person's approval (four
 * eyes): approve to carry one out, reject to close it. Who asked for a
 * promotion cannot approve it.
 */
export function PromotionsPage() {
  const [tab, setTab] = useState<'pending' | 'all'>('pending');
  const list = usePromotionRequests(tab);
  const decide = useDecidePromotion();
  const session = useSession().data;
  const me = session?.user.username;
  // Deciding needs write on the target, as the server checks; a reader sees
  // the requests without buttons that would answer 403.
  const canDecide = (p: PendingPromotion) => allows(session?.privileges, 'repo', p.to, 'write');
  const run = (p: PendingPromotion, approve: boolean) =>
    decide.mutate(
      { id: p.id, approve },
      {
        onSuccess: () => toast(approve ? `Promoted ${coords(p)} to ${p.to}.` : `Rejected the promotion of ${coords(p)}.`),
        onError: (e) => toast(errorText(e, { action: approve ? 'approve it' : 'reject it' })),
      },
    );

  const columns: Column<PendingPromotion>[] = [
    {
      key: 'version',
      header: 'Version',
      className: 'col-first',
      cell: (p) => (
        <Link to="/browse" search={{ repo: p.from, ns: p.namespace || undefined, name: p.name, version: p.version }} className="link-strong">
          {coords(p)}
        </Link>
      ),
    },
    {
      key: 'route',
      header: 'From → to',
      cell: (p) => (
        <span className="nowrap">
          {p.from} → <strong>{p.to}</strong>
          {p.move ? ' (move)' : ''}
        </span>
      ),
    },
    {
      key: 'by',
      header: 'Asked by',
      priority: 2,
      cell: (p) => (
        <span>
          {p.requested_by} · <Time value={p.requested_at} mode="relative" />
          {p.note && <span className="meta promo-note">“{p.note}”</span>}
        </span>
      ),
    },
    {
      key: 'status',
      header: 'Status',
      cell: (p) => (
        <span title={p.error || p.decision_note || undefined}>
          <Pill tone={STATUS[p.status].tone}>{STATUS[p.status].label}</Pill>
          {p.decided_by && <span className="meta"> by {p.decided_by}</span>}
        </span>
      ),
    },
    {
      key: 'actions',
      header: <span className="visually-hidden">Actions</span>,
      className: 'col-last nowrap',
      cell: (p) =>
        p.status === 'pending' &&
        (canDecide(p) || p.requested_by === me) && (
          <span className="promo-actions">
            {canDecide(p) && (
              <button
                type="button"
                className="button button--primary button--sm"
                disabled={decide.isPending || p.requested_by === me}
                title={p.requested_by === me ? 'Someone else approves what you asked for' : undefined}
                onClick={() => run(p, true)}
              >
                Approve
              </button>
            )}
            <button type="button" className="button button--secondary button--sm" disabled={decide.isPending} onClick={() => run(p, false)}>
              {p.requested_by === me ? 'Withdraw' : 'Reject'}
            </button>
          </span>
        ),
    },
  ];

  return (
    <div className="screen">
      <PageHeader
        title="Promotions"
        description="Promotions into repositories that need a second person's approval. Approving copies the version; every gate is checked again."
      />
      <div className="tabs" role="tablist" aria-label="Promotions">
        {(['pending', 'all'] as const).map((t) => (
          <button key={t} type="button" role="tab" aria-selected={tab === t} className={tab === t ? 'tabs__item is-active' : 'tabs__item'} onClick={() => setTab(t)}>
            {t === 'pending' ? 'Waiting for approval' : 'All'}
          </button>
        ))}
      </div>
      <Panel flush>
        {list.isError ? (
          <ErrorNote what="promotions" error={list.error} onRetry={() => void list.refetch()} />
        ) : (
          <DataTable
            caption="Promotions"
            columns={columns}
            rows={list.data?.items ?? []}
            rowKey={(p) => p.id}
            loading={list.isPending}
            busy={list.isFetching}
            minWidth={760}
            empty={tab === 'pending' ? 'Nothing waits for approval.' : 'No promotion has needed approval yet.'}
          />
        )}
      </Panel>
    </div>
  );
}
