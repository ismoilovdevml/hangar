/**
 * Demo build only (`npm run build:demo`). A static host has no fallback to
 * index.html, so links into the demo use the hash form `demo/#/repositories`;
 * this turns that into the path the router reads before the router starts.
 */
export function openHashLink(base: string = import.meta.env.BASE_URL, loc: Location = window.location, history: History = window.history): void {
  if (!loc.hash.startsWith('#/')) return;
  history.replaceState(null, '', `${base.replace(/\/$/, '')}${loc.hash.slice(1)}`);
}

/**
 * Follows hash links after start too: the project website shows pages of
 * the demo by setting its frame to `demo/#/<page>`, which changes only the
 * hash of the page already loaded. The path is replaced, then a popstate
 * makes the router read it.
 */
export function followHashLinks(base: string = import.meta.env.BASE_URL, win: Window = window): void {
  win.addEventListener('hashchange', () => {
    if (!win.location.hash.startsWith('#/')) return;
    openHashLink(base, win.location, win.history);
    win.dispatchEvent(new PopStateEvent('popstate', { state: win.history.state }));
  });
}
