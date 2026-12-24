package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// LockedError is returned while a username is locked out for the client's
// address after repeated failed sign-ins (see Lockout); it is the same
// whether or not the username belongs to an account. It wraps
// core.ErrUnauthenticated, so package clients get a 401.
type LockedError struct {
	Until time.Time
}

func (e *LockedError) Error() string {
	return "too many failed sign-ins; locked until " + e.Until.UTC().Format(time.RFC3339)
}

// Unwrap makes errors.Is(err, core.ErrUnauthenticated) true.
func (e *LockedError) Unwrap() error { return core.ErrUnauthenticated }

// RetryAfter is the time left on the lock, rounded up to a second.
func (e *LockedError) RetryAfter(now time.Time) time.Duration {
	d := e.Until.Sub(now)
	if d < time.Second {
		return time.Second
	}
	return d.Round(time.Second)
}

// Login methods recorded in audit details.
const (
	MethodLogin = "login" // interactive /auth/login
	MethodBasic = "basic" // HTTP Basic on API or package requests
	MethodToken = "token"
	MethodRenew = "renew" // registry token renewal (ReloadPrincipal)
)

var errBadCredentials = fmt.Errorf("invalid credentials: %w", core.ErrUnauthenticated)

// AttemptsError is a wrong username or password, with how many more
// failures the caller's address may have for that username before it is
// locked out (see Lockout). It is the same whether or not the username
// belongs to an account, and wraps core.ErrUnauthenticated.
type AttemptsError struct {
	Left int
	// LockFor is how long the lockout lasts once Left reaches zero.
	LockFor time.Duration
}

func (e *AttemptsError) Error() string { return errBadCredentials.Error() }

// Unwrap makes errors.Is(err, core.ErrUnauthenticated) true.
func (e *AttemptsError) Unwrap() error { return errBadCredentials }

// badCredentials is errBadCredentials with the attempts left after
// attempts failures, when lockout is on.
func (s *Service) badCredentials(attempts int) error {
	if s.cfg.Lockout.MaxAttempts <= 0 {
		return errBadCredentials
	}
	return &AttemptsError{Left: max(s.cfg.Lockout.MaxAttempts-attempts, 0), LockFor: s.cfg.Lockout.Duration}
}

// Authenticate implements core.Authenticator: empty credentials give the
// anonymous principal; a token (Bearer, or as the Basic password) or a local
// username/password give the owner's principal with roles filled in. Wrong,
// expired or revoked credentials return ErrUnauthenticated and are audited;
// a locked account returns *LockedError. A correct password of a user who
// must change it returns ErrPasswordChangeRequired, and of a user who must
// set up two-factor sign-in ErrMFASetupRequired: package clients cannot use
// it until that is done. The password of a user with two-factor sign-in on
// returns ErrTokenRequired.
func (s *Service) Authenticate(ctx context.Context, c core.Credentials) (*core.Principal, error) {
	p, err := s.AuthenticateRequest(ctx, c)
	if err == nil {
		if rerr := restrictedErr(p); rerr != nil {
			return nil, rerr
		}
	}
	return p, err
}

// AuthenticateRequest is Authenticate for the REST API: a user who must
// change their password, or set up two-factor sign-in, gets a principal with
// PasswordChangeRequired or MFASetupRequired set instead of an error, so the
// API can let it reach that step and nothing else.
func (s *Service) AuthenticateRequest(ctx context.Context, c core.Credentials) (*core.Principal, error) {
	switch {
	case c.Empty():
		return core.Anonymous(), nil
	case c.Negotiate != "":
		return s.authenticateKerberos(ctx, c.Negotiate)
	case c.Token != "":
		return s.authenticateToken(ctx, c.Token)
	case strings.HasPrefix(c.Password, core.TokenPrefix) && wellFormedToken(c.Password):
		// Clients put the token in the password and anything in the
		// username (docker login, npm, pip); the secret alone identifies it.
		return s.authenticateToken(ctx, c.Password)
	default:
		u, err := s.checkPassword(ctx, c.Username, c.Password, MethodBasic)
		if err != nil {
			return nil, err
		}
		p := u.principal(u.Source)
		if err := s.applyMFAPolicy(ctx, u, p); err != nil {
			return nil, err
		}
		return p, nil
	}
}

// Login verifies a username and password for an interactive sign-in and
// audits the outcome. It never uses the Basic-auth cache. An account with
// two-factor sign-in on answers ErrMFARequired; see LoginWithCode.
func (s *Service) Login(ctx context.Context, username, password string) (*core.Principal, error) {
	return s.LoginWithCode(ctx, username, password, "")
}

// checkPassword is verifyPassword, or verifyLDAP for directory users, with
// the Basic-auth cache in front. A correct password of a user with
// two-factor sign-in on returns ErrTokenRequired: such a password is no
// credential for HTTP Basic.
func (s *Service) checkPassword(ctx context.Context, username, password, method string) (*User, error) {
	key := s.basicKeyFor(username, password)
	if e, ok := s.basic.get(key); ok {
		u, err := s.userByID(ctx, s.pool, e.userID)
		if err == nil && u.Username == username && u.passwordHash == e.passwordHash && !u.Disabled && !u.lockedAt(s.now()) {
			if u.MFAEnabledAt != nil {
				return nil, s.refusePassword(ctx, u, method, nil)
			}
			s.noteUserActive(u.ID)
			return u, nil
		}
		s.basic.del(key) // stale; fall through to a full check
	}
	v, err, _ := s.basicFlight.Do(string(key[:]), func() (any, error) {
		// The first caller's check serves those waiting on it, so its end
		// must not cancel theirs.
		ctx := context.WithoutCancel(ctx)
		ldap, err := s.useLDAP(ctx, username)
		if err != nil {
			return nil, err
		}
		var (
			u     *User
			login *core.AuditEvent
		)
		if ldap {
			u, login, err = s.verifyLDAP(ctx, username, password, method)
		} else {
			u, err = s.verifyPassword(ctx, username, password, method)
		}
		if err != nil {
			return nil, err
		}
		// Remembered either way: a refusal from the cache costs no hash.
		s.basic.set(key, basicEntry{userID: u.ID, passwordHash: u.passwordHash})
		if u.MFAEnabledAt != nil {
			return nil, s.refusePassword(ctx, u, method, login)
		}
		if login != nil {
			s.record(core.WithPrincipal(ctx, u.principal(u.Source)), *login)
		}
		return u, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(*User), nil
}

// refusePassword audits a correct password of u, who has two-factor
// sign-in on, sent as HTTP Basic credentials, and returns ErrTokenRequired.
// login is a pending sign-in record whose details (roles synced from the
// directory) are kept.
func (s *Service) refusePassword(ctx context.Context, u *User, method string, login *core.AuditEvent) error {
	details := map[string]any{"method": method, "reason": "token_required"}
	if login != nil {
		for _, k := range []string{"roles_added", "roles_removed"} {
			if v, ok := login.Details[k]; ok {
				details[k] = v
			}
		}
	}
	s.record(ctx, core.AuditEvent{
		Actor: auditName(u.Username), Action: AuditLoginFailed, Target: "user:" + u.Username,
		Outcome: core.OutcomeDenied, Details: details,
	})
	return ErrTokenRequired
}

// verifyPassword checks a local user's password with lockout accounting.
func (s *Service) verifyPassword(ctx context.Context, username, password, method string) (*User, error) {
	fail := func(reason string, details map[string]any) {
		if details == nil {
			details = map[string]any{}
		}
		details["method"], details["reason"] = method, reason
		s.record(ctx, core.AuditEvent{
			Actor: auditName(username), Action: AuditLoginFailed, Target: "user:" + auditName(username),
			Outcome: core.OutcomeDenied, Details: details,
		})
	}
	if username == "" || len(username) > 256 || len(password) > 4096 {
		fail("malformed", nil)
		return nil, errBadCredentials
	}
	// Answered the same way for every name, existing or not, and before
	// any password hash is computed.
	if err := s.signInLocked(ctx, username); err != nil {
		var locked *LockedError
		if errors.As(err, &locked) {
			fail("locked", map[string]any{"locked_until": locked.Until.UTC()})
		}
		return nil, err
	}
	if err := s.waitSignIn(ctx, username); err != nil {
		return nil, err
	}
	// refuse spends a verification's time on a name that cannot sign in
	// with a password, and counts it like a wrong password.
	refuse := func(reason, userID string) (*User, error) {
		s.equalizeTiming(ctx, password)
		attempts, lockedUntil, err := s.noteSignInFailure(ctx, username, userID)
		if err != nil {
			return nil, err
		}
		details := map[string]any{"attempts": attempts}
		if lockedUntil != nil {
			details["locked_until"] = lockedUntil.UTC()
		}
		fail(reason, details)
		if lockedUntil != nil {
			return nil, &LockedError{Until: *lockedUntil}
		}
		return nil, s.badCredentials(attempts)
	}
	u, err := s.userByName(ctx, s.pool, username)
	if errors.Is(err, core.ErrNotFound) {
		return refuse("unknown_user", "")
	}
	if err != nil {
		return nil, err
	}
	if u.Kind != KindUser || u.Source != SourceLocal || u.passwordHash == "" {
		return refuse("no_local_password", "")
	}
	if u.Disabled {
		return refuse("disabled", "")
	}
	ok, rehash, err := s.hasher.Verify(ctx, u.passwordHash, password)
	if err != nil && !errors.Is(err, errBadHash) {
		return nil, fmt.Errorf("verify password: %w", err)
	}
	if err != nil {
		s.log.ErrorContext(ctx, "auth: stored password hash is malformed", "user", u.Username)
	}
	if !ok {
		attempts, lockedUntil, lerr := s.noteSignInFailure(ctx, username, u.ID)
		if lerr != nil {
			return nil, lerr
		}
		details := map[string]any{"attempts": attempts}
		if lockedUntil != nil {
			details["locked_until"] = lockedUntil.UTC()
		}
		fail("bad_password", details)
		if lockedUntil != nil {
			return nil, &LockedError{Until: *lockedUntil}
		}
		return nil, s.badCredentials(attempts)
	}
	if rehash {
		s.rehash(ctx, u, password)
	}
	// With a second factor the sign-in is not done yet: the failure count
	// of the address ends only when the code is right too, so codes cannot
	// be guessed after the password without being counted.
	if u.MFAEnabledAt == nil {
		if err := s.noteSignInSuccess(ctx, u); err != nil {
			return nil, err
		}
		s.noteUserActive(u.ID)
	}
	return u, nil
}

// equalizeTiming spends the cost of one verification so unknown and
// disabled accounts answer as slowly as wrong passwords.
func (s *Service) equalizeTiming(ctx context.Context, password string) {
	_, _, _ = s.hasher.Verify(ctx, s.dummyHash, password)
}

// rehash upgrades a hash made with old parameters; failures only log.
func (s *Service) rehash(ctx context.Context, u *User, password string) {
	h, err := s.hasher.Hash(ctx, password)
	if err == nil {
		_, err = s.pool.Exec(ctx, `UPDATE users SET password_hash = $1 WHERE id = $2 AND password_hash = $3`, h, u.ID, u.passwordHash)
	}
	if err != nil {
		s.log.WarnContext(ctx, "auth: password rehash failed", "user", u.Username, "error", err)
	}
}

// authenticateToken resolves a personal, service-account or session token.
func (s *Service) authenticateToken(ctx context.Context, secret string) (*core.Principal, error) {
	secret = canonicalToken(secret)
	fail := func(reason string) (*core.Principal, error) {
		prefix := secret
		if len(prefix) > tokenDisplayLen {
			prefix = prefix[:tokenDisplayLen]
		}
		if !strings.HasPrefix(prefix, core.TokenPrefix) {
			prefix = ""
		}
		s.record(ctx, core.AuditEvent{
			Action: AuditTokenAuthFailed, Target: "token:" + prefix, Outcome: core.OutcomeDenied,
			Details: map[string]any{"method": MethodToken, "reason": reason},
		})
		return nil, errBadCredentials
	}
	if !wellFormedToken(secret) {
		return fail("malformed")
	}
	p, reason, err := s.tokenPrincipal(ctx, `t.hash = $1`, hashSecret(secret))
	if err != nil {
		return nil, err
	}
	if reason != "" {
		return fail(reason)
	}
	return p, nil
}

// tokenPrincipal loads the principal of the live token matching cond ($1 is
// arg) whose owner is enabled. A refusal returns a reason and no principal.
func (s *Service) tokenPrincipal(ctx context.Context, cond string, arg any) (*core.Principal, string, error) {
	now := s.now()
	var (
		tokenID  string
		scopes   []string
		claims   []byte
		readOnly bool
		cidrs    []string
	)
	// Session tokens minted from a restricted token keep its restrictions.
	u, err := scanUser(s.pool.QueryRow(ctx, `
		SELECT `+userCols+`, t.id::text, t.scopes, t.claims,
			t.read_only OR coalesce(pt.read_only, false), coalesce(t.allowed_cidrs, pt.allowed_cidrs)::text[]
		FROM tokens t
		JOIN users u ON u.id = t.user_id
		LEFT JOIN tokens pt ON pt.id = t.parent_id
		WHERE `+cond+` AND t.revoked_at IS NULL AND t.expires_at > $2 AND NOT u.disabled
		  AND (t.parent_id IS NULL OR (pt.revoked_at IS NULL AND pt.expires_at > $2))`,
		arg, now), &tokenID, &scopes, &claims, &readOnly, &cidrs)
	if err != nil {
		if err = dbErr(err, "token"); errors.Is(err, core.ErrNotFound) {
			return nil, "unknown_expired_or_revoked", nil
		}
		return nil, "", err
	}
	if cidrs != nil && !addressAllowed(cidrs, core.RequestInfoFrom(ctx).RemoteIP) {
		return nil, "address_not_allowed", nil
	}
	p := u.principal(SourceToken)
	p.TokenID = tokenID
	if scopes != nil {
		p.Scopes = parsePrivileges(scopes)
	}
	if readOnly {
		p.ReadOnly = true
		p.Scopes = readOnlyScopes(p.Scopes)
	}
	if len(claims) > 0 && string(claims) != "{}" {
		if err := json.Unmarshal(claims, &p.Claims); err != nil {
			s.log.WarnContext(ctx, "auth: token claims unreadable", "token_id", tokenID, "error", err)
		}
	}
	s.noteTokenUse(tokenID, u.ID, core.RequestInfoFrom(ctx).RemoteIP)
	return p, "", nil
}

// ReloadPrincipal rebuilds a principal that authenticated earlier from the
// database, as it would authenticate now: the token it used must still be
// live (not revoked or expired, its address restrictions met), the account
// must exist and be enabled and must not be waiting for a password change
// or the set-up of two-factor sign-in, a password sign-in no longer counts
// once two-factor sign-in is on, and roles are the current ones. The registry token service calls it
// before renewing a registry token, so disabling a user, revoking a token or
// removing a role ends registry access at the latest when the current token
// expires. A refusal is audited and returns ErrUnauthenticated.
func (s *Service) ReloadPrincipal(ctx context.Context, p *core.Principal) (*core.Principal, error) {
	if p.IsAnonymous() {
		return core.Anonymous(), nil
	}
	fail := func(reason string) (*core.Principal, error) {
		s.record(ctx, core.AuditEvent{
			Actor: auditName(p.Name), Action: AuditTokenAuthFailed, Target: "user:" + auditName(p.Name),
			Outcome: core.OutcomeDenied, Details: map[string]any{"method": MethodRenew, "reason": reason},
		})
		return nil, errBadCredentials
	}
	if !core.IsUUID(p.ID) {
		return fail("unknown_user")
	}
	if p.TokenID != "" {
		if !core.IsUUID(p.TokenID) {
			return fail("unknown_expired_or_revoked")
		}
		np, reason, err := s.tokenPrincipal(ctx, `t.id = $1`, p.TokenID)
		if err != nil {
			return nil, err
		}
		if reason != "" {
			return fail(reason)
		}
		if np.ID != p.ID {
			return fail("token_owner_changed")
		}
		return np, nil
	}
	u, err := s.userByID(ctx, s.pool, p.ID)
	if errors.Is(err, core.ErrNotFound) {
		return fail("unknown_user")
	}
	if err != nil {
		return nil, err
	}
	switch {
	case u.Disabled:
		return fail("disabled")
	case u.MustChangePassword:
		return fail("password_change_required")
	case p.Source != SourceKerberos && u.MFAEnabledAt != nil:
		// It began with a password, before the second factor was on.
		return fail("token_required")
	}
	source := p.Source
	if source == "" || source == SourceToken {
		source = u.Source
	}
	np := u.principal(source)
	if source != SourceKerberos {
		if err := s.applyMFAPolicy(ctx, u, np); err != nil {
			return nil, err
		}
		if np.MFASetupRequired {
			return fail("mfa_setup_required")
		}
	}
	return np, nil
}

// auditName bounds attacker-supplied usernames written to the audit log.
func auditName(s string) string {
	const maxLen = 128
	if len(s) > maxLen {
		s = s[:maxLen]
	}
	return strings.ToValidUTF8(s, "?")
}
