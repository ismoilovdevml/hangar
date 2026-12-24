import { Fragment, type ReactNode } from 'react';
import { Link } from '@tanstack/react-router';
import { useSecurityPosture } from '../../api/findings';
import { useSession } from '../../api/hooks';
import { isMissingEndpoint } from '../../api/ops';
import { ErrorNote } from '../../components/ErrorNote';
import { IconAlert, IconCheck } from '../../components/icons';
import { PageHeader } from '../../components/PageHeader';
import { Panel } from '../../components/Panel';
import { Pill } from '../../components/Pill';
import { EmptyState, Loading } from '../../components/States';
import { Time } from '../../components/Time';
import { GATES, passes, type Gate } from '../../lib/gates';
import { StateMark } from '../system/icons';
import { needsAttention, postureAreas, postureHeadline, type Area, type Fact, type FixPage } from './model';
import './posture.css';

/** The repositories named in a note before "and N more". */
const SHOWN_REPOSITORIES = 4;

const FIX: Record<FixPage, { label: string; gate?: Gate }> = {
  repositories: { label: 'Repositories' },
  vulnerabilities: { label: 'Vulnerabilities' },
  'advisory-database': { label: 'Advisory database', gate: GATES.advisoryDatabase },
  authentication: { label: 'Authentication', gate: GATES.settings },
  'system-about': { label: 'System › About' },
  tasks: { label: 'Scheduled tasks', gate: GATES.tasks },
};

/** A link to where a setting is changed (only pages the user may open are linked). */
function FixLink({ page }: { page: FixPage }) {
  const { label } = FIX[page];
  const text = (
    <>
      {label}
      <span aria-hidden="true"> →</span>
    </>
  );
  switch (page) {
    case 'repositories':
      return (
        <Link to="/repositories" className="panel__link">
          {text}
        </Link>
      );
    case 'vulnerabilities':
      return (
        <Link to="/vulnerabilities" className="panel__link">
          {text}
        </Link>
      );
    case 'advisory-database':
      return (
        <Link to="/vulnerabilities/database" className="panel__link">
          {text}
        </Link>
      );
    case 'authentication':
      return (
        <Link to="/settings/authentication" className="panel__link">
          {text}
        </Link>
      );
    case 'system-about':
      return (
        <Link to="/system/about" className="panel__link">
          {text}
        </Link>
      );
    case 'tasks':
      return (
        <Link to="/tasks" className="panel__link">
          {text}
        </Link>
      );
  }
}

function RepositoryLinks({ names }: { names: string[] }) {
  const shown = names.slice(0, SHOWN_REPOSITORIES);
  const more = names.length - shown.length;
  return (
    <>
      {' '}
      {shown.map((name, i) => (
        <Fragment key={name}>
          {i > 0 && ', '}
          <Link to="/repositories/$name/settings" params={{ name }}>
            {name}
          </Link>
        </Fragment>
      ))}
      {more > 0 && ` and ${more} more`}.
    </>
  );
}

function FactMark({ tone }: { tone: Fact['tone'] }) {
  if (tone === 'ok') return <IconCheck size={14} />;
  if (tone === 'warn' || tone === 'bad') return <IconAlert size={14} />;
  return <span className="posture-fact__dot" />;
}

function FactRow({ fact }: { fact: Fact }) {
  const attention = needsAttention(fact);
  return (
    <li className={`posture-fact posture-fact--${fact.tone}`}>
      <span className="posture-fact__mark" aria-hidden="true">
        <FactMark tone={fact.tone} />
      </span>
      <div className="posture-fact__body">
        <span className="posture-fact__label">
          {fact.label}
          {attention && <Pill tone={fact.tone === 'bad' ? 'bad' : 'warn'}>Needs attention</Pill>}
        </span>
        <span className="posture-fact__value">{fact.value}</span>
        {fact.note && (
          <span className="posture-fact__note">
            {fact.note}
            {fact.repositories && fact.repositories.length > 0 && <RepositoryLinks names={fact.repositories} />}
          </span>
        )}
      </div>
    </li>
  );
}

function AreaCard({ area, privileges }: { area: Area; privileges: readonly string[] | undefined }) {
  const n = area.facts.filter(needsAttention).length;
  const bad = area.facts.some((f) => f.tone === 'bad');
  const id = `posture-${area.id}-title`;
  const pages = area.fix.filter((page) => {
    const gate = FIX[page].gate;
    return !gate || passes(gate, privileges);
  });
  return (
    <Panel
      title={area.title}
      titleId={id}
      className="posture-card"
      action={<Pill tone={n === 0 ? 'ok' : bad ? 'bad' : 'warn'}>{n === 0 ? 'In order' : n === 1 ? '1 needs attention' : `${n} need attention`}</Pill>}
    >
      <ul className="posture-card__facts" aria-labelledby={id}>
        {area.facts.map((f) => (
          <FactRow key={f.id} fact={f} />
        ))}
      </ul>
      {pages.length > 0 && (
        <p className="posture-card__fix">
          <span className="meta">Change it in</span>
          {pages.map((page) => (
            <FixLink key={page} page={page} />
          ))}
        </p>
      )}
    </Panel>
  );
}

function Hero({ tone, title, sub }: { tone: 'ok' | 'warn' | 'bad'; title: string; sub: ReactNode }) {
  return (
    <section className="status-hero posture-hero" aria-label="Summary">
      <span className={`status-hero__mark status-hero__mark--${tone}`}>
        <StateMark tone={tone} />
      </span>
      <div className="status-hero__text">
        <h2 className="status-hero__title">{title}</h2>
        <p className="status-hero__sub">{sub}</p>
      </div>
    </section>
  );
}

/**
 * Security › Security posture: how protected the registry is, for a CISO in
 * ten seconds. One headline, then the repositories, findings, scanning,
 * sign-in and audit in words, each linking to where it is changed.
 * Needs system:security:read, like GET /security/posture.
 */
export function SecurityPosturePage() {
  const q = useSecurityPosture();
  const privileges = useSession().data?.privileges;
  const p = q.data;
  const areas = p ? postureAreas(p) : [];
  const headline = p ? postureHeadline(p, areas) : null;

  return (
    <div className="screen posture">
      <PageHeader
        title="Security posture"
        description="How well this registry is protected, from its own settings, findings and scans. Each area links to where you change it."
      />
      {q.isError ? (
        isMissingEndpoint(q.error) ? (
          <Panel>
            <EmptyState title="This server does not report its security posture">
              Its version has no security posture. The Vulnerabilities page shows the findings.
            </EmptyState>
          </Panel>
        ) : (
          <ErrorNote what="the security posture" error={q.error} privilege="system:security:read" onRetry={() => void q.refetch()} />
        )
      ) : !p || !headline ? (
        <Loading label="Loading the security posture…" />
      ) : (
        <>
          <Hero tone={headline.tone} title={headline.title} sub={headline.sub} />
          <div className="posture__grid">
            {areas.map((a) => (
              <AreaCard key={a.id} area={a} privileges={privileges} />
            ))}
          </div>
          <p className="meta posture__footnote">
            Counted at <Time value={p.generated_at} mode="short" /> over the {p.repositories.total} hosted and proxy repositories you can read. Groups serve their
            members and are not counted.
          </p>
        </>
      )}
    </div>
  );
}
