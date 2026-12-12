import { Link, useMatches, useRouterState } from '@tanstack/react-router';
import { useSession } from '../api/hooks';
import { instanceName, isRange } from '../lib/format';
import { useTodo } from '../pages/overview/useTodo';
import { AccountMenu } from './AccountMenu';
import { isMac, useCommandPalette } from './commandPaletteContext';
import { Disclosure } from './Disclosure';
import { NotificationsPanel } from './NotificationsPanel';
import { IconBell, IconSearch } from './icons';

/** The range in the URL (the Overview's), else today: the bell then lists what the To do card does. */
function useRange() {
  const range = useRouterState({ select: (s) => (s.location.search as { range?: unknown }).range });
  return isRange(range) ? range : 'today';
}

/** The bell: the To do list, everywhere. */
function Notifications({ compact }: { compact: boolean }) {
  const todo = useTodo(useRange());
  const items = todo.items ?? [];
  const urgent = items.filter((t) => t.tone !== 'info').length;
  return (
    <Disclosure
      label={urgent ? `Notifications, ${urgent} waiting` : 'Notifications'}
      panelLabel="Notifications"
      panelClassName="notify-panel"
      buttonClassName={compact ? 'icon-button icon-button--glass icon-button--compact glass notify' : 'icon-button icon-button--glass notify'}
      buttonContent={
        <>
          <IconBell size={compact ? 17 : 18} />
          {urgent > 0 && <span className={`notify__dot notify__dot--${items.some((t) => t.tone === 'bad') ? 'bad' : 'warn'}`} aria-hidden="true" />}
        </>
      }
    >
      {(close) => <NotificationsPanel todo={todo} close={close} />}
    </Disclosure>
  );
}

export function TopBar({ onSignOut }: { onSignOut: () => void }) {
  const palette = useCommandPalette();
  const session = useSession();
  const matches = useMatches();
  const pathname = useRouterState({ select: (s) => s.location.pathname });
  // Every titled route of the address is a crumb: an area's layout ("System") links to it, the page is last.
  const titled = matches.filter((m) => m.staticData?.title);
  const meta = titled[titled.length - 1]?.staticData;
  const title = meta?.title;
  const areas = titled.slice(0, -1);
  const org = session.data?.organization;
  const shortcut = isMac() ? '⌘K' : 'Ctrl K';
  // The Overview carries its own search box, so its header is bare (the system state is in the sidebar).
  const bare = pathname === '/';
  // The Search page is one big search box: a second one in the bar would compete with it (⌘K still opens the palette).
  const ownSearch = pathname === '/search';

  return (
    <header className={bare ? 'topbar topbar--bare' : ownSearch ? 'topbar topbar--no-search glass' : 'topbar glass'}>
      <nav aria-label="Breadcrumb" className="breadcrumb">
        <ol>
          <li>{instanceName(org?.name)}</li>
          {meta?.inSettings && (
            <li>
              <Link to="/settings" className="breadcrumb__link">
                Settings
              </Link>
            </li>
          )}
          {areas.map((m) => (
            <li key={m.id}>
              <Link to={m.pathname} className="breadcrumb__link">
                {m.staticData.title}
              </Link>
            </li>
          ))}
          {title && (
            <li aria-current="page" className="breadcrumb__current">
              {title}
            </li>
          )}
        </ol>
      </nav>

      {bare || ownSearch ? null : (
        <button type="button" className="search-trigger" onClick={palette.open} aria-keyshortcuts="Meta+K Control+K">
          <IconSearch size={16} />
          <span className="search-trigger__text">Search packages, digests, CVEs</span>
          <kbd className="kbd">{shortcut}</kbd>
        </button>
      )}

      <Notifications compact={bare} />

      <AccountMenu onSignOut={onSignOut} compact={bare} />
    </header>
  );
}
