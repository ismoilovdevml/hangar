package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/secrets"
)

// Two-factor sign-in with time-based one-time passwords (ADR 0012).
//
// Local and LDAP users may turn on a second factor: an authenticator app
// that shows a new six-digit code every 30 seconds. With it on, a password
// sign-in also needs a current code (or an unused recovery code), and the
// password no longer works as HTTP Basic credentials: scripts and package
// clients use access tokens. Single sign-on (OIDC, SAML, Kerberos) is never
// asked for a code. auth.mfa.require can make the factor mandatory.

// MethodMFA is the method of a failed sign-in whose second factor was wrong.
const MethodMFA = "mfa"

var (
	// ErrMFARequired answers a correct password of an account with
	// two-factor sign-in on when no code came with it. The REST API answers
	// 401 with code mfa_required and starts no session.
	ErrMFARequired = fmt.Errorf("two-factor sign-in is on for this account; enter the code from your authenticator app: %w", core.ErrUnauthenticated)
	// ErrTokenRequired refuses the password of an account with two-factor
	// sign-in on as HTTP Basic credentials, on API and package requests and
	// at the registry token endpoint.
	ErrTokenRequired = fmt.Errorf("two-factor sign-in is on for this account: use an access token instead of the password: %w", core.ErrUnauthenticated)
	// ErrMFASetupRequired is returned for every action of a user whom
	// auth.mfa.require covers and who has not set up two-factor sign-in,
	// except the set-up. It wraps core.ErrForbidden; the REST API answers
	// 403 with code mfa_setup_required.
	ErrMFASetupRequired = fmt.Errorf("set up two-factor sign-in before doing anything else: %w", core.ErrForbidden)
	// ErrInvalidCode is a wrong code to an action of a signed-in user (the
	// set-up, new recovery codes, turning the factor off). It wraps
	// core.ErrInvalid; the REST API answers 400 with code mfa_invalid.
	ErrInvalidCode = fmt.Errorf("the code is not valid; check that the time on your device is right and try the next code: %w", core.ErrInvalid)

	errMFAUnavailable = fmt.Errorf("two-factor sign-in needs security.secret_key on the server; ask an administrator: %w", core.ErrInvalid)
	errMFAToken       = fmt.Errorf("sign in with your password to change two-factor sign-in; tokens cannot: %w", core.ErrForbidden)
)

// MFAInvalidError is a wrong second factor at sign-in, with how many more
// failures the caller's address may have for the username before it is
// locked out (see Lockout). It wraps core.ErrUnauthenticated; the REST API
// answers 401 with code mfa_invalid.
type MFAInvalidError struct {
	// Left is meaningful only when Lockout is on.
	Left    int
	LockFor time.Duration
	Lockout bool
}

func (e *MFAInvalidError) Error() string { return "the two-factor code is not valid" }

// Unwrap makes errors.Is(err, core.ErrUnauthenticated) true.
func (e *MFAInvalidError) Unwrap() error { return core.ErrUnauthenticated }

// restrictedErr is the error of a principal that may only finish a
// required step, nil for others.
func restrictedErr(p *core.Principal) error {
	switch {
	case p == nil:
		return nil
	case p.PasswordChangeRequired:
		return ErrPasswordChangeRequired
	case p.MFASetupRequired:
		return ErrMFASetupRequired
	}
	return nil
}

// mfaEligible reports whether u signs in with a password Hangar sees: a
// local or LDAP user. Only they can have a second factor.
func mfaEligible(u *User) bool {
	return u.Kind == KindUser && (u.Source == SourceLocal || u.Source == SourceLDAP)
}

// mfaPolicyCovers reports whether auth.mfa.require asks u for a second
// factor, whether or not u has one.
func (s *Service) mfaPolicyCovers(ctx context.Context, u *User) (bool, error) {
	if !mfaEligible(u) {
		return false, nil
	}
	switch s.cfg.MFA.Require {
	case MFARequireAll:
		return true, nil
	case MFARequireAdmins:
		privs, err := s.authz.rolePrivileges(ctx, u.Roles)
		if err != nil {
			return false, err
		}
		return anyAllows(privs, core.ActionAdmin, core.SystemResource(core.SystemUsers)), nil
	}
	return false, nil
}

// applyMFAPolicy marks p, a password sign-in of u, as limited to the set-up
// when the policy covers u and u has no second factor yet.
func (s *Service) applyMFAPolicy(ctx context.Context, u *User, p *core.Principal) error {
	if u.MFAEnabledAt != nil {
		return nil
	}
	covers, err := s.mfaPolicyCovers(ctx, u)
	if err != nil {
		return err
	}
	p.MFASetupRequired = covers
	return nil
}

// ---------------------------------------------------------------- sign-in

// LoginWithCode is Login with the second factor: otp is a current code
// from the authenticator app or an unused recovery code, and is needed
// when the account has two-factor sign-in on (ErrMFARequired without it,
// *MFAInvalidError when wrong). The password is checked first, so the
// answer to a wrong password is the same for every account.
func (s *Service) LoginWithCode(ctx context.Context, username, password, otp string) (*core.Principal, error) {
	u, err := s.verifyPassword(ctx, username, password, MethodLogin)
	if err != nil {
		return nil, err
	}
	via, err := s.passSecondFactor(ctx, u, username, otp, MethodLogin, nil)
	if err != nil {
		return nil, err
	}
	p := u.principal(SourceLocal)
	if err := s.applyMFAPolicy(ctx, u, p); err != nil {
		return nil, err
	}
	details := map[string]any{"method": MethodLogin}
	if via != "" {
		details["second_factor"] = via
	}
	s.record(core.WithPrincipal(ctx, p), core.AuditEvent{Action: AuditLogin, Target: "user:" + u.Username, Details: details})
	return p, nil
}

// passSecondFactor checks the second factor of u, whose password was just
// accepted for the typed username: nothing when u has none, else otp must
// be a current code or an unused recovery code. A wrong code counts as a
// failed sign-in for the lockout, like a wrong password; a right one ends
// the address's failure count. It returns how the factor was met ("totp",
// "recovery_code") or "" when u has none. extra goes into the audit record
// of a failure.
func (s *Service) passSecondFactor(ctx context.Context, u *User, username, otp, method string, extra map[string]any) (string, error) {
	if u.MFAEnabledAt == nil {
		return "", nil
	}
	if strings.TrimSpace(otp) == "" {
		return "", ErrMFARequired
	}
	via, err := s.useCode(ctx, u, otp, true)
	if err != nil {
		return "", err
	}
	if via == "" {
		return "", s.secondFactorFailed(ctx, u, username, method, extra)
	}
	if err := s.noteSignInSuccess(ctx, u); err != nil {
		return "", err
	}
	s.noteUserActive(u.ID)
	return via, nil
}

// secondFactorFailed counts and audits a wrong code at sign-in.
func (s *Service) secondFactorFailed(ctx context.Context, u *User, username, method string, extra map[string]any) error {
	attempts, lockedUntil, err := s.noteSignInFailure(ctx, username, u.ID)
	if err != nil {
		return err
	}
	details := map[string]any{"method": MethodMFA, "reason": "bad_code", "sign_in": method, "attempts": attempts}
	for k, v := range extra {
		details[k] = v
	}
	if lockedUntil != nil {
		details["locked_until"] = lockedUntil.UTC()
	}
	s.record(ctx, core.AuditEvent{
		Actor: auditName(username), Action: AuditLoginFailed, Target: "user:" + u.Username,
		Outcome: core.OutcomeDenied, Details: details,
	})
	if lockedUntil != nil {
		return &LockedError{Until: *lockedUntil}
	}
	limit := s.cfg.Lockout.MaxAttempts
	return &MFAInvalidError{Left: max(limit-attempts, 0), LockFor: s.cfg.Lockout.Duration, Lockout: limit > 0}
}

// normalizeCode drops the spaces and dashes people type in codes and
// lower-cases recovery codes.
func normalizeCode(s string) string {
	return strings.ToLower(strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' || r == '\t' {
			return -1
		}
		return r
	}, s))
}

// useCode spends a code of u, who has two-factor sign-in on: a current
// TOTP code for a step after the last one accepted, or, when recovery is
// true, an unused recovery code. It returns "totp" or "recovery_code", or
// "" when the code is not accepted (wrong, already used, malformed).
func (s *Service) useCode(ctx context.Context, u *User, code string, recovery bool) (string, error) {
	code = normalizeCode(code)
	switch {
	case isTOTPCode(code):
		ok, err := s.consumeTOTP(ctx, u.ID, code)
		if err != nil || !ok {
			return "", err
		}
		return "totp", nil
	case recovery && len(code) == recoveryCodeLen:
		left, ok, err := s.consumeRecoveryCode(ctx, u.ID, code)
		if err != nil || !ok {
			return "", err
		}
		actor := u.principal(u.Source)
		s.record(core.WithPrincipal(ctx, actor), core.AuditEvent{
			Action: AuditMFARecoveryUsed, Target: "user:" + u.Username,
			Details: map[string]any{"id": u.ID, "recovery_codes_left": left},
		})
		return "recovery_code", nil
	}
	return "", nil
}

// consumeTOTP accepts code when it is the code of a step within the clock
// drift and later than the last step accepted for the user. The step is
// recorded in the same statement, so a code works once even when two
// requests (on any nodes) send it at the same time.
func (s *Service) consumeTOTP(ctx context.Context, userID, code string) (bool, error) {
	key, _, err := s.mfaKey(ctx, s.pool, userID, true)
	if err != nil {
		return false, err
	}
	step, ok := totpMatch(key, code, s.now())
	if !ok {
		return false, nil
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE users SET mfa_last_step = $2
		WHERE id = $1 AND mfa_enabled_at IS NOT NULL AND mfa_last_step < $2`, userID, step)
	if err != nil {
		return false, dbErr(err, "record two-factor code")
	}
	return tag.RowsAffected() == 1, nil
}

// consumeRecoveryCode marks an unused recovery code of the user as used
// and returns how many are left.
func (s *Service) consumeRecoveryCode(ctx context.Context, userID, code string) (int, bool, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE mfa_recovery_codes c SET used_at = $3
		FROM users u
		WHERE c.user_id = $1 AND c.hash = $2 AND c.used_at IS NULL
		  AND u.id = c.user_id AND u.mfa_enabled_at IS NOT NULL`, userID, recoveryHash(code), s.now())
	if err != nil {
		return 0, false, dbErr(err, "use recovery code")
	}
	if tag.RowsAffected() != 1 {
		return 0, false, nil
	}
	left, err := s.recoveryCodesLeft(ctx, userID)
	return left, true, err
}

func (s *Service) recoveryCodesLeft(ctx context.Context, userID string) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM mfa_recovery_codes WHERE user_id = $1 AND used_at IS NULL`, userID).Scan(&n)
	return n, dbErr(err, "count recovery codes")
}

// mfaKey opens the user's TOTP secret: the confirmed one when enabled is
// true, else the pending one of an unfinished set-up. It also returns the
// sealed value, to detect a concurrent change. A user without such a
// secret is not found.
func (s *Service) mfaKey(ctx context.Context, q querier, userID string, enabled bool) ([]byte, string, error) {
	var sealed string
	err := q.QueryRow(ctx, `
		SELECT mfa_secret FROM users
		WHERE id = $1 AND mfa_secret IS NOT NULL AND (mfa_enabled_at IS NOT NULL) = $2`, userID, enabled).Scan(&sealed)
	if err != nil {
		return nil, "", dbErr(err, "two-factor secret")
	}
	if s.keyring == nil {
		return nil, "", errMFAUnavailable
	}
	key, err := s.keyring.Open(secrets.UserMFAContext(userID), sealed)
	if err != nil {
		return nil, "", fmt.Errorf("open the two-factor secret of user %s: %w", userID, err)
	}
	return key, sealed, nil
}

// ---------------------------------------------------------------- recovery codes

// Recovery codes: ten characters from the look-alike-free alphabet of
// generated passwords, lower case (30 characters, about 49 bits each), so
// a plain SHA-256 is enough to store them.
const (
	recoveryCodeCount = 10
	recoveryCodeLen   = 10
	recoveryAlphabet  = passwordLower + passwordDigits
)

func recoveryHash(code string) []byte {
	h := sha256.Sum256([]byte(normalizeCode(code)))
	return h[:]
}

// newRecoveryCodes returns recoveryCodeCount distinct codes, spelt
// "xxxxx-xxxxx" for reading.
func newRecoveryCodes() ([]string, error) {
	seen := map[string]bool{}
	out := make([]string, 0, recoveryCodeCount)
	for len(out) < recoveryCodeCount {
		b := make([]byte, recoveryCodeLen)
		for i := range b {
			c, err := randomIndex(len(recoveryAlphabet))
			if err != nil {
				return nil, fmt.Errorf("recovery codes: %w", err)
			}
			b[i] = recoveryAlphabet[c]
		}
		code := string(b[:recoveryCodeLen/2]) + "-" + string(b[recoveryCodeLen/2:])
		if !seen[code] {
			seen[code] = true
			out = append(out, code)
		}
	}
	return out, nil
}

// replaceRecoveryCodes deletes the user's recovery codes and stores codes.
func replaceRecoveryCodes(ctx context.Context, tx pgx.Tx, userID string, codes []string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM mfa_recovery_codes WHERE user_id = $1`, userID); err != nil {
		return dbErr(err, "delete recovery codes")
	}
	hashes := make([][]byte, len(codes))
	for i, c := range codes {
		hashes[i] = recoveryHash(c)
	}
	_, err := tx.Exec(ctx, `INSERT INTO mfa_recovery_codes (user_id, hash) SELECT $1, unnest($2::bytea[])`, userID, hashes)
	return dbErr(err, "store recovery codes")
}

// ---------------------------------------------------------------- your own factor

// MFAStatus is a user's two-factor sign-in state (schema MFAStatus).
type MFAStatus struct {
	// Available: the account can use two-factor sign-in (a local or LDAP
	// user on a server with security.secret_key).
	Available bool       `json:"available"`
	Enabled   bool       `json:"enabled"`
	EnabledAt *time.Time `json:"enabled_at"`
	// Required: auth.mfa.require covers the account; it cannot be turned off.
	Required          bool `json:"required"`
	RecoveryCodesLeft int  `json:"recovery_codes_left"`
}

// MFAStatusOf returns the two-factor state of p's account; a visitor or a
// service account has none.
func (s *Service) MFAStatusOf(ctx context.Context, p *core.Principal) (*MFAStatus, error) {
	out := &MFAStatus{}
	if p.IsAnonymous() || !core.IsUUID(p.ID) {
		return out, nil
	}
	u, err := s.userByID(ctx, s.pool, p.ID)
	if errors.Is(err, core.ErrNotFound) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	if !mfaEligible(u) {
		return out, nil
	}
	if out.Required, err = s.mfaPolicyCovers(ctx, u); err != nil {
		return nil, err
	}
	out.Available = s.keyring != nil
	out.Enabled, out.EnabledAt = u.MFAEnabledAt != nil, u.MFAEnabledAt
	if out.Enabled {
		if out.RecoveryCodesLeft, err = s.recoveryCodesLeft(ctx, u.ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// selfMFA returns the caller's account for a change to their own second
// factor: a signed-in local or LDAP user, not a token, on a server that
// can seal the secret.
func (s *Service) selfMFA(ctx context.Context, auditAction string) (*User, error) {
	p := core.PrincipalFrom(ctx)
	if p.IsAnonymous() || !core.IsUUID(p.ID) {
		return nil, fmt.Errorf("two-factor sign-in: %w", core.ErrUnauthenticated)
	}
	if p.PasswordChangeRequired {
		return nil, ErrPasswordChangeRequired
	}
	if p.TokenID != "" {
		s.record(ctx, core.AuditEvent{Action: auditAction, Target: "user:" + p.Name, Outcome: core.OutcomeDenied,
			Details: map[string]any{"reason": "token"}})
		return nil, errMFAToken
	}
	u, err := s.userByID(ctx, s.pool, p.ID)
	if err != nil {
		return nil, err
	}
	if !mfaEligible(u) {
		return nil, fmt.Errorf("your account signs in through %s, which asks for the second factor itself: %w", u.Source, core.ErrInvalid)
	}
	if s.keyring == nil {
		return nil, errMFAUnavailable
	}
	return u, nil
}

// TOTPSetup is a pending authenticator app secret (schema TOTPSetup). The
// secret is shown only in this answer.
type TOTPSetup struct {
	// Secret is the key in base32, for typing into the app.
	Secret string `json:"secret"`
	// URI is the otpauth:// URI the QR code holds.
	URI string `json:"uri"`
	// QRSVG is the URI as a QR code, an SVG document.
	QRSVG   string `json:"qr_svg"`
	Issuer  string `json:"issuer"`
	Account string `json:"account"`
	Digits  int    `json:"digits"`
	Period  int    `json:"period"`
}

// StartTOTP begins setting up an authenticator app for the caller: a new
// random secret is stored sealed as pending, replacing any earlier pending
// one, and returned with its otpauth:// URI and QR code. host names the
// server in the app. A pending secret signs nobody in; ConfirmTOTP turns
// it on. When two-factor sign-in is already on, it must be turned off
// first.
func (s *Service) StartTOTP(ctx context.Context, host string) (*TOTPSetup, error) {
	u, err := s.selfMFA(ctx, AuditMFAEnable)
	if err != nil {
		return nil, err
	}
	if u.MFAEnabledAt != nil {
		return nil, fmt.Errorf("two-factor sign-in is already on; turn it off to set up another device: %w", core.ErrAlreadyExists)
	}
	key := make([]byte, totpSecretLen)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("two-factor secret: %w", err)
	}
	sealed, err := s.keyring.Seal(secrets.UserMFAContext(u.ID), key)
	if err != nil {
		return nil, fmt.Errorf("seal the two-factor secret: %w", err)
	}
	tag, err := s.pool.Exec(ctx, `UPDATE users SET mfa_secret = $2 WHERE id = $1 AND mfa_enabled_at IS NULL`, u.ID, sealed)
	if err != nil {
		return nil, dbErr(err, "store the two-factor secret")
	}
	if tag.RowsAffected() == 0 {
		return nil, fmt.Errorf("two-factor sign-in was turned on meanwhile: %w", core.ErrAlreadyExists)
	}
	secret := totpEncoding.EncodeToString(key)
	uri := totpURI(secret, u.Username, host)
	svg, err := qrSVG(uri)
	if err != nil {
		return nil, err
	}
	account := u.Username
	if host != "" {
		account += "@" + host
	}
	return &TOTPSetup{Secret: secret, URI: uri, QRSVG: svg, Issuer: totpIssuer, Account: account,
		Digits: totpDigits, Period: totpPeriod}, nil
}

// ConfirmTOTP turns on two-factor sign-in for the caller with a code from
// the app the pending secret was given to, and returns the recovery codes,
// shown only in this answer. Every other session of the caller ends
// (keepSession, the session making the request, stays) and their
// short-lived session tokens are revoked; access tokens keep working. The
// code cannot be used again to sign in.
func (s *Service) ConfirmTOTP(ctx context.Context, code, keepSession string) ([]string, error) {
	u, err := s.selfMFA(ctx, AuditMFAEnable)
	if err != nil {
		return nil, err
	}
	if u.MFAEnabledAt != nil {
		return nil, fmt.Errorf("two-factor sign-in is already on: %w", core.ErrAlreadyExists)
	}
	key, sealed, err := s.mfaKey(ctx, s.pool, u.ID, false)
	if errors.Is(err, core.ErrNotFound) {
		return nil, fmt.Errorf("start the set-up first (POST /api/v1/me/mfa/totp): %w", core.ErrInvalid)
	}
	if err != nil {
		return nil, err
	}
	step, ok := totpMatch(key, normalizeCode(code), s.now())
	if !ok {
		return nil, ErrInvalidCode
	}
	codes, err := newRecoveryCodes()
	if err != nil {
		return nil, err
	}
	var ended int64
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE users SET mfa_enabled_at = $3, mfa_last_step = $4, updated_at = now()
			WHERE id = $1 AND mfa_secret = $2 AND mfa_enabled_at IS NULL`, u.ID, sealed, s.now(), step)
		if err != nil {
			return dbErr(err, "turn on two-factor sign-in")
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("the set-up changed meanwhile (another tab?); start again: %w", core.ErrAlreadyExists)
		}
		if err := replaceRecoveryCodes(ctx, tx, u.ID, codes); err != nil {
			return err
		}
		ended, err = endSessions(ctx, tx, u.ID, keepSession)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.credentialsChanged()
	s.record(ctx, core.AuditEvent{
		Action: AuditMFAEnable, Target: "user:" + u.Username,
		Details: map[string]any{"id": u.ID, "type": "totp", "other_sessions_ended": ended},
	})
	return codes, nil
}

// RegenerateRecoveryCodes replaces the caller's recovery codes with new
// ones, shown only in this answer. It needs a current code from the app; a
// wrong one counts towards the lockout.
func (s *Service) RegenerateRecoveryCodes(ctx context.Context, code string) ([]string, error) {
	u, err := s.selfMFA(ctx, AuditMFARecoveryCodes)
	if err != nil {
		return nil, err
	}
	if u.MFAEnabledAt == nil {
		return nil, fmt.Errorf("two-factor sign-in is off: %w", core.ErrInvalid)
	}
	if err := s.checkOwnCode(ctx, u, code, false, AuditMFARecoveryCodes); err != nil {
		return nil, err
	}
	codes, err := newRecoveryCodes()
	if err != nil {
		return nil, err
	}
	if err := s.inTx(ctx, func(tx pgx.Tx) error { return replaceRecoveryCodes(ctx, tx, u.ID, codes) }); err != nil {
		return nil, err
	}
	s.record(ctx, core.AuditEvent{
		Action: AuditMFARecoveryCodes, Target: "user:" + u.Username,
		Details: map[string]any{"id": u.ID, "count": len(codes)},
	})
	return codes, nil
}

// DisableMFA turns off the caller's two-factor sign-in. It needs the
// password and a current code (or an unused recovery code); wrong ones
// count towards the lockout. It is refused while auth.mfa.require covers
// the caller.
func (s *Service) DisableMFA(ctx context.Context, password, code string) error {
	u, err := s.selfMFA(ctx, AuditMFADisable)
	if err != nil {
		return err
	}
	if u.MFAEnabledAt == nil {
		return fmt.Errorf("two-factor sign-in is off: %w", core.ErrInvalid)
	}
	covers, err := s.mfaPolicyCovers(ctx, u)
	if err != nil {
		return err
	}
	if covers {
		s.record(ctx, core.AuditEvent{Action: AuditMFADisable, Target: "user:" + u.Username, Outcome: core.OutcomeDenied,
			Details: map[string]any{"reason": "required"}})
		return fmt.Errorf("this server requires two-factor sign-in for your account (auth.mfa.require); it cannot be turned off: %w", core.ErrForbidden)
	}
	if err := s.signInLocked(ctx, u.Username); err != nil {
		return err
	}
	ok, err := s.verifyOwnPassword(ctx, u, password)
	if err != nil {
		return err
	}
	if !ok {
		return s.ownCheckFailed(ctx, u, AuditMFADisable, "bad_password", errWrongPassword)
	}
	if err := s.checkOwnCode(ctx, u, code, true, AuditMFADisable); err != nil {
		return err
	}
	if err := s.inTx(ctx, func(tx pgx.Tx) error {
		_, err := s.clearMFATx(ctx, tx, u.ID, false)
		return err
	}); err != nil {
		return err
	}
	s.credentialsChanged()
	s.record(ctx, core.AuditEvent{Action: AuditMFADisable, Target: "user:" + u.Username, Details: map[string]any{"id": u.ID, "self": true}})
	return nil
}

// checkOwnCode checks a code of the signed-in u for an account action.
func (s *Service) checkOwnCode(ctx context.Context, u *User, code string, recovery bool, auditAction string) error {
	if err := s.signInLocked(ctx, u.Username); err != nil {
		return err
	}
	via, err := s.useCode(ctx, u, code, recovery)
	if err != nil {
		return err
	}
	if via == "" {
		return s.ownCheckFailed(ctx, u, auditAction, "bad_code", ErrInvalidCode)
	}
	return nil
}

// ownCheckFailed counts a wrong password or code of a signed-in user
// towards the lockout, audits it and returns fail (or *LockedError).
func (s *Service) ownCheckFailed(ctx context.Context, u *User, auditAction, reason string, fail error) error {
	attempts, lockedUntil, err := s.noteSignInFailure(ctx, u.Username, u.ID)
	if err != nil {
		return err
	}
	details := map[string]any{"reason": reason, "attempts": attempts}
	if lockedUntil != nil {
		details["locked_until"] = lockedUntil.UTC()
	}
	s.record(ctx, core.AuditEvent{Action: auditAction, Target: "user:" + u.Username, Outcome: core.OutcomeDenied, Details: details})
	if lockedUntil != nil {
		return &LockedError{Until: *lockedUntil}
	}
	return fail
}

// verifyOwnPassword checks the password of u: the local hash, or a bind to
// the directory for an LDAP user.
func (s *Service) verifyOwnPassword(ctx context.Context, u *User, password string) (bool, error) {
	if password == "" || len(password) > 4096 {
		return false, nil
	}
	if u.Source == SourceLDAP {
		dir := s.Directory()
		if dir == nil {
			return false, fmt.Errorf("LDAP sign-in is not enabled: %w", core.ErrInvalid)
		}
		_, err := dir.Authenticate(ctx, u.Username, password)
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, core.ErrUnauthenticated):
			return false, nil
		}
		return false, fmt.Errorf("%w: %w", ErrDirectoryUnavailable, err)
	}
	if u.passwordHash == "" {
		return false, nil
	}
	ok, _, err := s.hasher.Verify(ctx, u.passwordHash, password)
	if err != nil && !errors.Is(err, errBadHash) {
		return false, fmt.Errorf("verify password: %w", err)
	}
	return ok, nil
}

// clearMFATx removes the user's second factor, its recovery codes and any
// pending set-up; with endAll every session of the user ends too, and the
// number of sessions ended is returned.
func (s *Service) clearMFATx(ctx context.Context, tx pgx.Tx, userID string, endAll bool) (int64, error) {
	if _, err := tx.Exec(ctx, `
		UPDATE users SET mfa_secret = NULL, mfa_enabled_at = NULL, mfa_last_step = 0, updated_at = now()
		WHERE id = $1`, userID); err != nil {
		return 0, dbErr(err, "turn off two-factor sign-in")
	}
	if _, err := tx.Exec(ctx, `DELETE FROM mfa_recovery_codes WHERE user_id = $1`, userID); err != nil {
		return 0, dbErr(err, "delete recovery codes")
	}
	if !endAll {
		return 0, nil
	}
	return endSessions(ctx, tx, userID, "")
}

// ---------------------------------------------------------------- administrators

// ResetMFA turns off another user's two-factor sign-in, for a user who lost
// their device and recovery codes (system:users:admin). Every session of
// the user ends; their access tokens keep working. The caller must cover
// the user's privileges (see requireCoversUser). Your own factor is turned
// off with DisableMFA, which needs the password and a code.
func (s *Service) ResetMFA(ctx context.Context, id string) (*User, error) {
	if err := s.require(ctx, AuditMFAReset, core.ActionAdmin, core.SystemResource(core.SystemUsers)); err != nil {
		return nil, err
	}
	caller := core.PrincipalFrom(ctx)
	if id == caller.ID {
		return nil, fmt.Errorf("turn off your own two-factor sign-in on your account page (it needs your password and a code): %w", core.ErrInvalid)
	}
	var u *User
	var ended int64
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		var err error
		if u, err = s.lockUser(ctx, tx, id); err != nil {
			return err
		}
		if err := s.requireCoversUser(ctx, AuditMFAReset, u); err != nil {
			return err
		}
		if u.MFAEnabledAt == nil {
			return fmt.Errorf("two-factor sign-in is not on for %q: %w", u.Username, core.ErrInvalid)
		}
		ended, err = s.clearMFATx(ctx, tx, id, true)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.credentialsChanged()
	s.record(ctx, core.AuditEvent{
		Action: AuditMFAReset, Target: "user:" + u.Username,
		Details: map[string]any{"id": id, "reset_by": caller.Name, "sessions_ended": ended},
	})
	return s.userByID(ctx, s.pool, id)
}

// ResetMFAByName is ResetMFA for `hangar admin mfa reset` on a server
// (no signed-in caller; the audit actor is "system"), for when the only
// administrator lost their device.
func (s *Service) ResetMFAByName(ctx context.Context, username string) (*User, error) {
	u, err := s.userByName(ctx, s.pool, username)
	if err != nil {
		return nil, err
	}
	if u.MFAEnabledAt == nil {
		return nil, fmt.Errorf("two-factor sign-in is not on for %q: %w", u.Username, core.ErrInvalid)
	}
	var ended int64
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		var err error
		ended, err = s.clearMFATx(ctx, tx, u.ID, true)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.credentialsChanged()
	ctx = core.WithPrincipal(ctx, &core.Principal{Name: SystemActor, Kind: core.PrincipalServiceAccount})
	s.record(ctx, core.AuditEvent{
		Actor: SystemActor, Action: AuditMFAReset, Target: "user:" + u.Username,
		Details: map[string]any{"id": u.ID, "reset_by": "cli", "sessions_ended": ended},
	})
	return s.userByID(ctx, s.pool, u.ID)
}
