import { useQueryClient } from '@tanstack/react-query';
import { getRouteApi, useRouter } from '@tanstack/react-router';
import { leaveAfterLogout, queryKeys, useLogout, useSession, useSystemStatus } from '../api/hooks';
import { IconLogo } from '../components/icons';
import { versionText } from '../lib/format';
import { safeRedirect } from '../lib/redirect';
import { toast } from '../lib/toast';
import { TwoFactorSetup } from './access/mfa';
import './access/access.css';
import './changePassword.css';

const route = getRouteApi('/setup-two-factor');

/**
 * Shown instead of the app to a user whom the server's policy
 * (auth.mfa.require) asks for two-factor sign-in and who has none yet. The
 * server answers nothing else until it is set up.
 */
export function SetupTwoFactorPage() {
  const { redirect } = route.useSearch();
  const router = useRouter();
  const qc = useQueryClient();
  const session = useSession();
  const status = useSystemStatus();
  const logout = useLogout();
  const user = session.data?.user;

  const done = async () => {
    toast('Two-factor sign-in is on. Signing in now asks for a code from your app.');
    // Nothing cached while the session was limited may be reused.
    qc.removeQueries({ predicate: (q) => !['auth', 'system', 'session'].includes(String(q.queryKey[0])) });
    await qc.invalidateQueries({ queryKey: queryKeys.session });
    router.history.push(safeRedirect(redirect));
  };

  const signOut = () => {
    logout.mutate(undefined, { onSettled: (res) => leaveAfterLogout(res, () => void router.navigate({ to: '/login', replace: true })) });
  };

  return (
    <div className="login wall wall--center">
      <main className="login__main">
        <section className="login-card login-card--wide glass" aria-labelledby="setup-two-factor-title">
          <div className="login-card__intro">
            <span className="brand__mark brand__mark--lg login-card__mark" aria-hidden="true">
              <IconLogo size={20} />
            </span>
            <h1 id="setup-two-factor-title" className="login-card__title">
              Set up two-factor sign-in
            </h1>
            <p className="login-card__sub">
              Signed in as <strong className="mono">{user?.username ?? '…'}</strong>
            </p>
          </div>
          <p className="change-password__lead">
            This server asks for a code from an authenticator app each time you sign in with your password. Set it up to continue.
          </p>
          <TwoFactorSetup onDone={() => void done()} doneLabel="Continue" />
          <button type="button" className="button button--secondary button--block" onClick={signOut} disabled={logout.isPending}>
            {logout.isPending ? 'Signing out…' : 'Sign out'}
          </button>
        </section>
      </main>

      <footer className="login__footer">
        <span>{status.data ? `Hangar ${versionText(status.data.version)}` : 'Hangar'}</span>
      </footer>
    </div>
  );
}
