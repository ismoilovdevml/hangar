import { Link } from '@tanstack/react-router';
import type { ComponentType } from 'react';
import type { TodoItem, TodoLink } from '../lib/overview';
import { TodoAnchor } from '../pages/overview/TodoCard';
import type { Todo } from '../pages/overview/useTodo';
import { ErrorNote } from './ErrorNote';
import { IconArrowUp, IconCheck, IconClock, IconCluster, IconDatabase, IconGlobe, IconKey, IconShield } from './icons';
import { IconChevronRight, IconX } from './opsIcons';

type IconType = ComponentType<{ size?: number }>;

/** What an item is about, by where it leads. */
const ICONS: Record<TodoLink['kind'], IconType> = {
  'account-tokens': IconKey,
  'access-tokens': IconKey,
  'audit-pushes': IconArrowUp,
  vulnerabilities: IconShield,
  promotions: IconArrowUp,
  'system-status': IconCluster,
  tasks: IconClock,
  task: IconClock,
  'blob-stores': IconDatabase,
  'blob-store': IconDatabase,
  repository: IconGlobe,
  docs: IconDatabase,
};

function Item({ t, onOpen, onDismiss }: { t: TodoItem; onOpen: () => void; onDismiss: (id: string) => void }) {
  const Icon = ICONS[t.link.kind];
  return (
    // A click on the link closes the panel; the dismiss button keeps it open.
    <li className={`notify-item notify-item--${t.tone}`} onClick={onOpen}>
      <TodoAnchor link={t.link} className="notify-item__link">
        <span className="notify-item__icon" aria-hidden="true">
          <Icon size={16} />
        </span>
        <span className="notify-item__text">
          <span className="notify-item__tag">{t.tag}</span>
          <span className="notify-item__title">{t.title}</span>
          <span className="notify-item__detail">{t.detail}</span>
        </span>
        <IconChevronRight size={14} className="notify-item__go" />
      </TodoAnchor>
      {t.dismissible && (
        <button
          type="button"
          className="notify-item__dismiss"
          aria-label={`Dismiss: ${t.title}`}
          title="Dismiss"
          onClick={(e) => {
            e.stopPropagation();
            onDismiss(t.id);
          }}
        >
          <IconX size={14} />
        </button>
      )}
    </li>
  );
}

/**
 * The bell's panel: what needs someone's attention, the Overview's To do
 * list in another form. Problems first, then recommendations; each leads
 * where it is fixed, reminders can be dismissed.
 */
export function NotificationsPanel({ todo, close }: { todo: Todo; close: () => void }) {
  const items = todo.items ?? [];
  const urgent = items.filter((t) => t.tone !== 'info');
  const later = items.filter((t) => t.tone === 'info');
  const section = (title: string, list: TodoItem[]) =>
    list.length > 0 && (
      <section className="notify-panel__section" aria-label={title}>
        <h3 className="notify-panel__section-title">{title}</h3>
        <ul className="notify-panel__list">
          {list.map((t) => (
            <Item key={t.id} t={t} onOpen={close} onDismiss={todo.dismiss} />
          ))}
        </ul>
      </section>
    );

  return (
    <>
      <div className="notify-panel__head">
        <p className="notify-panel__title">Notifications</p>
        {todo.items && items.length > 0 && (
          <span className={`notify-panel__count${urgent.length ? ' notify-panel__count--urgent' : ''}`}>
            {urgent.length ? `${urgent.length} need${urgent.length === 1 ? 's' : ''} attention` : `${items.length} to set up`}
          </span>
        )}
      </div>
      <div className="notify-panel__body">
        {!todo.items ? (
          todo.error ? (
            <ErrorNote what="what needs attention" onRetry={todo.retry} />
          ) : (
            <p className="notify-panel__note" aria-busy="true">
              Loading…
            </p>
          )
        ) : items.length === 0 ? (
          <div className="notify-panel__empty">
            <span className="notify-panel__empty-icon" aria-hidden="true">
              <IconCheck size={20} />
            </span>
            <p className="notify-panel__empty-title">All clear</p>
            <p className="notify-panel__note">Nothing needs you right now.</p>
          </div>
        ) : (
          <>
            {section('Needs attention', urgent)}
            {section('Recommended', later)}
          </>
        )}
      </div>
      <div className="notify-panel__foot">
        {todo.hidden.length > 0 ? (
          <button type="button" className="link-button" onClick={todo.showHidden}>
            Show {todo.hidden.length} hidden {todo.hidden.length === 1 ? 'reminder' : 'reminders'}
          </button>
        ) : (
          <span />
        )}
        <Link to="/system" className="link-button" onClick={close}>
          System status
        </Link>
      </div>
    </>
  );
}
