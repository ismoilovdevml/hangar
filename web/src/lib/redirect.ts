/** Pages of a limited session: never a place to go back to. */
const LIMITED_PAGES = ['/change-password', '/setup-two-factor'];

/**
 * Where to go after signing in, setting a new password or setting up
 * two-factor sign-in: only same-origin, in-app paths (path plus query string)
 * are followed, never back to the change-password or two-factor set-up page;
 * anything else becomes "/".
 */
export function safeRedirect(target: string | undefined): string {
  if (!target || !target.startsWith('/') || target.startsWith('//') || LIMITED_PAGES.some((p) => target.startsWith(p))) return '/';
  return target;
}
