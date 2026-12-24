package auth_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/auth"
	"github.com/ismoilovdevml/hangar/internal/auth/authtest"
	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/secrets"
)

const alicePW = "a long enough passphrase"

// mfaEnv is a service with admin and alice (a Reader), and a log buffer.
func mfaEnv(t *testing.T, cfg auth.Config, opts ...authtest.Option) (*authtest.Env, context.Context, *bytes.Buffer) {
	t.Helper()
	logs := &bytes.Buffer{}
	opts = append(opts, func(o *auth.Options) {
		o.Logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	e := authtest.New(t, cfg, opts...)
	admin := e.Admin(t)
	pw := alicePW
	if _, err := e.Svc.CreateUser(admin, auth.UserInput{Username: "alice", Kind: auth.KindUser, Password: &pw, Roles: []string{"Reader"}}); err != nil {
		t.Fatal(err)
	}
	return e, admin, logs
}

// noSecretsLeaked fails when any of secrets appears in an audit record or
// in the logs.
func noSecretsLeaked(t *testing.T, e *authtest.Env, logs *bytes.Buffer, secrets ...string) {
	t.Helper()
	b, err := json.Marshal(e.Audit.Events())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range secrets {
		plain := strings.ReplaceAll(s, "-", "")
		for _, where := range []string{string(b), logs.String()} {
			if s != "" && (strings.Contains(where, s) || strings.Contains(where, plain)) {
				t.Fatalf("%q leaked into the audit log or the logs", s)
			}
		}
	}
}

func TestMFASignIn(t *testing.T) {
	e, _, logs := mfaEnv(t, auth.Config{})
	ctx := context.Background()
	alice := e.As(t, "alice", alicePW)
	secret, codes := e.EnableMFA(t, alice)
	if len(codes) != 10 {
		t.Fatalf("%d recovery codes", len(codes))
	}

	// The password comes first: a wrong one answers as for any account.
	_, errMFA := e.Svc.LoginWithCode(ctx, "alice", "wrong password!!", "")
	_, errPlain := e.Svc.LoginWithCode(ctx, "admin", "wrong password!!", "")
	var a1, a2 *auth.AttemptsError
	if !errors.As(errMFA, &a1) || !errors.As(errPlain, &a2) || errMFA.Error() != errPlain.Error() {
		t.Fatalf("wrong password: %v / %v", errMFA, errPlain)
	}
	if _, err := e.Svc.Login(ctx, "alice", alicePW); !errors.Is(err, auth.ErrMFARequired) {
		t.Fatalf("no code: %v", err)
	}
	var bad *auth.MFAInvalidError
	if _, err := e.Svc.LoginWithCode(ctx, "alice", alicePW, "000000"); !errors.As(err, &bad) || !bad.Lockout || bad.Left != 3 {
		t.Fatalf("wrong code: %#v", err)
	}
	code := authtest.TOTP(t, secret, e.Clock.Now())
	p, err := e.Svc.LoginWithCode(ctx, "alice", alicePW, code[:3]+" "+code[3:])
	if err != nil || p.Name != "alice" || p.MFASetupRequired {
		t.Fatalf("right code: %+v, %v", p, err)
	}
	// A code works once, also with clock drift.
	if _, err := e.Svc.LoginWithCode(ctx, "alice", alicePW, code); !errors.As(err, &bad) {
		t.Fatalf("replayed code: %v", err)
	}
	prev := authtest.TOTP(t, secret, e.Clock.Now().Add(-30*time.Second))
	if _, err := e.Svc.LoginWithCode(ctx, "alice", alicePW, prev); !errors.As(err, &bad) {
		t.Fatalf("code of an earlier step: %v", err)
	}
	next := authtest.TOTP(t, secret, e.Clock.Now().Add(30*time.Second))
	if _, err := e.Svc.LoginWithCode(ctx, "alice", alicePW, next); err != nil {
		t.Fatalf("code of the next step (drift): %v", err)
	}
	// A recovery code works once.
	if _, err := e.Svc.LoginWithCode(ctx, "alice", alicePW, strings.ToUpper(codes[3])); err != nil {
		t.Fatalf("recovery code: %v", err)
	}
	if _, err := e.Svc.LoginWithCode(ctx, "alice", alicePW, codes[3]); !errors.As(err, &bad) {
		t.Fatalf("spent recovery code: %v", err)
	}
	st, err := e.Svc.MFAStatusOf(ctx, p)
	if err != nil || !st.Enabled || st.RecoveryCodesLeft != 9 || !st.Available || st.Required {
		t.Fatalf("status = %+v, %v", st, err)
	}

	var failedMFA, logins, used int
	for _, ev := range e.Audit.Events() {
		switch {
		case ev.Action == auth.AuditLoginFailed && ev.Details["method"] == auth.MethodMFA:
			failedMFA++
		case ev.Action == auth.AuditLogin && ev.Target == "user:alice" && ev.Details["second_factor"] != nil:
			logins++
		case ev.Action == auth.AuditMFARecoveryUsed:
			used++
			if ev.Details["recovery_codes_left"] != 9 {
				t.Errorf("recovery_used = %v", ev.Details)
			}
		}
	}
	if failedMFA != 4 || logins != 3 || used != 1 || len(e.Audit.Events(auth.AuditMFAEnable)) != 1 {
		t.Fatalf("audit: %d failed, %d logins, %d recovery used", failedMFA, logins, used)
	}
	noSecretsLeaked(t, e, logs, append([]string{secret, code, prev, next}, codes...)...)
}

// A wrong code counts towards the lockout like a wrong password, and the
// right password in between does not reset the count.
func TestMFALockoutCountsCodes(t *testing.T) {
	e, _, _ := mfaEnv(t, auth.Config{Lockout: auth.Lockout{MaxAttempts: 3}})
	ctx := context.Background()
	secret, _ := e.EnableMFA(t, e.As(t, "alice", alicePW))
	for want := 2; want >= 1; want-- {
		var bad *auth.MFAInvalidError
		if _, err := e.Svc.LoginWithCode(ctx, "alice", alicePW, "123456"); !errors.As(err, &bad) || bad.Left != want {
			t.Fatalf("attempt: %#v, want %d left", err, want)
		}
	}
	var locked *auth.LockedError
	if _, err := e.Svc.LoginWithCode(ctx, "alice", alicePW, "123456"); !errors.As(err, &locked) {
		t.Fatalf("third wrong code: %v", err)
	}
	if _, err := e.Svc.LoginWithCode(ctx, "alice", alicePW, authtest.TOTP(t, secret, e.Clock.Now())); !errors.As(err, &locked) {
		t.Fatalf("right code while locked: %v", err)
	}
}

// Two requests with the same code at the same time: one signs in.
func TestMFAConcurrentCode(t *testing.T) {
	e, _, _ := mfaEnv(t, auth.Config{Lockout: auth.Lockout{MaxAttempts: 100}})
	secret, _ := e.EnableMFA(t, e.As(t, "alice", alicePW))
	code := authtest.TOTP(t, secret, e.Clock.Now())
	for round := range 5 {
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i := range errs {
			wg.Go(func() { _, errs[i] = e.Svc.LoginWithCode(context.Background(), "alice", alicePW, code) })
		}
		wg.Wait()
		ok := 0
		for _, err := range errs {
			if err == nil {
				ok++
			} else if !errors.As(err, new(*auth.MFAInvalidError)) {
				t.Fatalf("round %d: %v", round, err)
			}
		}
		if ok != 1 {
			t.Fatalf("round %d: %d sign-ins with one code: %v", round, ok, errs)
		}
		e.Clock.Advance(30 * time.Second)
		code = authtest.TOTP(t, secret, e.Clock.Now())
	}
}

// With the factor on, the password is no HTTP Basic credential (package
// clients, the registry token endpoint), also from the Basic cache, and a
// registry token from such a sign-in is not renewed. Tokens keep working.
func TestMFAPasswordRefusedForBasic(t *testing.T) {
	e, _, logs := mfaEnv(t, auth.Config{})
	ctx := context.Background()
	basic := core.Credentials{Username: "alice", Password: alicePW}
	before, err := e.Svc.Authenticate(ctx, basic) // cached
	if err != nil {
		t.Fatal(err)
	}
	alice := e.As(t, "alice", alicePW)
	_, tok, err := e.Svc.CreateToken(alice, auth.TokenInput{Name: "ci", Scopes: []core.Privilege{{Domain: core.DomainRepo, Pattern: "*", Action: core.ActionRead}},
		ExpiresAt: e.Clock.Now().Add(24 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	secret, _ := e.EnableMFA(t, alice)
	for range 2 {
		if _, err := e.Svc.Authenticate(ctx, basic); !errors.Is(err, auth.ErrTokenRequired) || !errors.Is(err, core.ErrUnauthenticated) {
			t.Fatalf("basic with the password: %v", err)
		}
	}
	if _, err := e.Svc.Authenticate(ctx, core.Credentials{Username: "alice", Password: "wrong password!!"}); errors.Is(err, auth.ErrTokenRequired) {
		t.Fatal("a wrong password tells that the factor is on")
	}
	if _, err := e.Svc.ReloadPrincipal(ctx, before); err == nil {
		t.Fatal("a registry token from a password sign-in was renewed")
	}
	for _, c := range []core.Credentials{{Token: tok}, {Username: "alice", Password: tok}} {
		if p, err := e.Svc.Authenticate(ctx, c); err != nil || p.Name != "alice" {
			t.Fatalf("token: %+v, %v", p, err)
		}
	}
	if n := len(e.Audit.Events(auth.AuditLoginFailed)); n < 2 {
		t.Fatalf("%d refusals audited", n)
	}
	noSecretsLeaked(t, e, logs, secret, alicePW)
}

// A pending secret signs nobody in and asks nothing; a new set-up replaces it.
func TestMFAPendingSecret(t *testing.T) {
	e, _, _ := mfaEnv(t, auth.Config{})
	ctx := context.Background()
	alice := e.As(t, "alice", alicePW)
	first, err := e.Svc.StartTOTP(alice, "hangar.test")
	if err != nil {
		t.Fatal(err)
	}
	if first.Account != "alice@hangar.test" || !strings.HasPrefix(first.QRSVG, "<svg") || first.Digits != 6 || first.Period != 30 {
		t.Fatalf("setup = %+v", first)
	}
	if _, err := e.Svc.Login(ctx, "alice", alicePW); err != nil {
		t.Fatalf("password alone with a pending secret: %v", err)
	}
	if _, err := e.Svc.Authenticate(ctx, core.Credentials{Username: "alice", Password: alicePW}); err != nil {
		t.Fatalf("basic with a pending secret: %v", err)
	}
	second, err := e.Svc.StartTOTP(alice, "hangar.test")
	if err != nil || second.Secret == first.Secret {
		t.Fatalf("second setup: %v", err)
	}
	if _, err := e.Svc.ConfirmTOTP(alice, authtest.TOTP(t, first.Secret, e.Clock.Now()), ""); !errors.Is(err, auth.ErrInvalidCode) {
		t.Fatalf("code of the replaced secret: %v", err)
	}
	var enabled *time.Time
	if err := e.Pool.QueryRow(ctx, `SELECT mfa_enabled_at FROM users WHERE username = 'alice'`).Scan(&enabled); err != nil || enabled != nil {
		t.Fatalf("enabled = %v, %v", enabled, err)
	}
	// The secret is stored sealed and bound to the row.
	var sealed string
	if err := e.Pool.QueryRow(ctx, `SELECT mfa_secret FROM users WHERE username = 'alice'`).Scan(&sealed); err != nil ||
		!strings.HasPrefix(sealed, secrets.Prefix) || strings.Contains(sealed, second.Secret) {
		t.Fatalf("stored = %q, %v", sealed, err)
	}
	if _, err := e.Svc.ConfirmTOTP(alice, authtest.TOTP(t, second.Secret, e.Clock.Now()), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Svc.StartTOTP(alice, ""); !errors.Is(err, core.ErrAlreadyExists) {
		t.Fatalf("set-up while on: %v", err)
	}
}

// Changing the factor needs a password sign-in of a local or LDAP user.
func TestMFAWhoCanSetUp(t *testing.T) {
	e, _, _ := mfaEnv(t, auth.Config{})
	alice := e.As(t, "alice", alicePW)
	_, tok, err := e.Svc.CreateToken(alice, auth.TokenInput{Name: "ci", Scopes: []core.Privilege{{Domain: core.DomainRepo, Pattern: "*", Action: core.ActionRead}},
		ExpiresAt: e.Clock.Now().Add(24 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	tp, err := e.Svc.Authenticate(context.Background(), core.Credentials{Token: tok})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Svc.StartTOTP(core.WithPrincipal(context.Background(), tp), ""); !errors.Is(err, core.ErrForbidden) {
		t.Fatalf("token: %v", err)
	}
	if _, err := e.Svc.StartTOTP(context.Background(), ""); !errors.Is(err, core.ErrUnauthenticated) {
		t.Fatalf("anonymous: %v", err)
	}
	// Without a secret key nothing can be sealed.
	nokey := authtest.NewOnPool(t, e.Pool, auth.Config{}, e.Clock, authtest.WithKeyring(nil))
	if _, err := nokey.Svc.StartTOTP(alice, ""); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("no key: %v", err)
	}
	if st, err := nokey.Svc.MFAStatusOf(alice, core.PrincipalFrom(alice)); err != nil || st.Available {
		t.Fatalf("status without a key = %+v, %v", st, err)
	}
}

func TestMFARecoveryCodesAndDisable(t *testing.T) {
	e, _, logs := mfaEnv(t, auth.Config{Lockout: auth.Lockout{MaxAttempts: 20}})
	ctx := context.Background()
	alice := e.As(t, "alice", alicePW)
	secret, old := e.EnableMFA(t, alice)
	if _, err := e.Svc.RegenerateRecoveryCodes(alice, "123456"); !errors.Is(err, auth.ErrInvalidCode) {
		t.Fatalf("wrong code: %v", err)
	}
	if _, err := e.Svc.RegenerateRecoveryCodes(alice, old[0]); !errors.Is(err, auth.ErrInvalidCode) {
		t.Fatalf("a recovery code is no current code: %v", err)
	}
	fresh, err := e.Svc.RegenerateRecoveryCodes(alice, authtest.TOTP(t, secret, e.Clock.Now()))
	if err != nil || len(fresh) != 10 {
		t.Fatalf("new codes: %v %v", fresh, err)
	}
	e.Clock.Advance(30 * time.Second)
	if _, err := e.Svc.LoginWithCode(ctx, "alice", alicePW, old[1]); err == nil {
		t.Fatal("an old recovery code still works")
	}
	if err := e.Svc.DisableMFA(alice, "wrong password!!", authtest.TOTP(t, secret, e.Clock.Now())); !errors.Is(err, core.ErrInvalid) || errors.Is(err, auth.ErrInvalidCode) {
		t.Fatalf("wrong password: %v", err)
	}
	if err := e.Svc.DisableMFA(alice, alicePW, "123456"); !errors.Is(err, auth.ErrInvalidCode) {
		t.Fatalf("wrong code: %v", err)
	}
	if err := e.Svc.DisableMFA(alice, alicePW, fresh[0]); err != nil {
		t.Fatalf("turn off with a recovery code: %v", err)
	}
	if _, err := e.Svc.Login(ctx, "alice", alicePW); err != nil {
		t.Fatalf("password after turning off: %v", err)
	}
	if _, err := e.Svc.Authenticate(ctx, core.Credentials{Username: "alice", Password: alicePW}); err != nil {
		t.Fatalf("basic after turning off: %v", err)
	}
	var n int
	if err := e.Pool.QueryRow(ctx, `SELECT count(*) FROM mfa_recovery_codes`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("recovery codes left in the table: %d %v", n, err)
	}
	if len(e.Audit.Events(auth.AuditMFARecoveryCodes)) != 3 || len(e.Audit.Events(auth.AuditMFADisable)) != 3 {
		t.Fatalf("audit = %+v", e.Audit.Events(auth.AuditMFARecoveryCodes, auth.AuditMFADisable))
	}
	noSecretsLeaked(t, e, logs, append(append([]string{secret}, old...), fresh...)...)
}

func TestMFAPolicy(t *testing.T) {
	key := authtest.TestKeyring(t)
	base, _, _ := mfaEnv(t, auth.Config{}, authtest.WithKeyring(key))
	e := authtest.NewOnPool(t, base.Pool, auth.Config{MFA: auth.MFAConfig{Require: auth.MFARequireAdmins}}, base.Clock, authtest.WithKeyring(key))
	ctx := context.Background()
	p, err := e.Svc.Login(ctx, "admin", authtest.AdminPassword)
	if err != nil || !p.MFASetupRequired || !p.Restricted() {
		t.Fatalf("admin sign-in = %+v, %v", p, err)
	}
	actx := core.WithPrincipal(ctx, p)
	if _, err := e.Svc.ListUsers(actx, auth.UserQuery{}); !errors.Is(err, auth.ErrMFASetupRequired) {
		t.Fatalf("restricted admin lists users: %v", err)
	}
	if _, _, err := e.Svc.CreateToken(actx, auth.TokenInput{Name: "x", Scopes: []core.Privilege{{Domain: core.DomainRepo, Pattern: "*", Action: core.ActionRead}},
		ExpiresAt: e.Clock.Now().Add(time.Hour)}); err == nil {
		t.Fatal("a restricted session minted a token")
	}
	if privs, err := e.Svc.Authorizer().Privileges(ctx, p); err != nil || len(privs) != 0 {
		t.Fatalf("restricted privileges = %v, %v", privs, err)
	}
	if _, err := e.Svc.Authenticate(ctx, core.Credentials{Username: "admin", Password: authtest.AdminPassword}); !errors.Is(err, auth.ErrMFASetupRequired) {
		t.Fatalf("package client of a restricted admin: %v", err)
	}
	if _, err := e.Svc.ReloadPrincipal(ctx, &core.Principal{ID: p.ID, Name: "admin", Kind: core.PrincipalUser, Source: auth.SourceLocal}); err == nil {
		t.Fatal("a restricted admin's registry token was renewed")
	}
	if st, err := e.Svc.MFAStatusOf(ctx, p); err != nil || !st.Required {
		t.Fatalf("status = %+v, %v", st, err)
	}
	// alice holds no system:users:admin.
	if ap, err := e.Svc.Login(ctx, "alice", alicePW); err != nil || ap.Restricted() {
		t.Fatalf("alice = %+v, %v", ap, err)
	}
	// Setting it up lifts the limit; it cannot be turned off.
	secret, _ := e.EnableMFA(t, actx)
	p, err = e.Svc.LoginWithCode(ctx, "admin", authtest.AdminPassword, authtest.TOTP(t, secret, e.Clock.Now()))
	if err != nil || p.Restricted() {
		t.Fatalf("admin with the factor = %+v, %v", p, err)
	}
	e.Clock.Advance(30 * time.Second)
	if err := e.Svc.DisableMFA(core.WithPrincipal(ctx, p), authtest.AdminPassword, authtest.TOTP(t, secret, e.Clock.Now())); !errors.Is(err, core.ErrForbidden) {
		t.Fatalf("turn off while required: %v", err)
	}

	all := authtest.NewOnPool(t, e.Pool, auth.Config{MFA: auth.MFAConfig{Require: auth.MFARequireAll}}, e.Clock)
	if ap, err := all.Svc.Login(ctx, "alice", alicePW); err != nil || !ap.MFASetupRequired {
		t.Fatalf("alice under require all = %+v, %v", ap, err)
	}
}

// Single sign-on is never asked for a code, and its accounts cannot set one up.
func TestMFASingleSignOnNotAsked(t *testing.T) {
	cfg := oidcConfig()
	cfg.MFA.Require = auth.MFARequireAll
	e := authtest.New(t, cfg)
	p, err := e.Svc.SignInExternal(context.Background(), oidcUser("sub-1", "jdoe"), auth.MethodOIDC)
	if err != nil || p.Restricted() {
		t.Fatalf("oidc = %+v, %v", p, err)
	}
	if _, err := e.Svc.StartTOTP(core.WithPrincipal(context.Background(), p), ""); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("oidc set-up: %v", err)
	}
}

// LDAP users sign in with a password Hangar sees, so the factor applies.
func TestMFALDAP(t *testing.T) {
	e, _ := ldapEnv(t)
	ctx := context.Background()
	p, err := e.Svc.LoginLDAP(ctx, "jdoe", "directory password")
	if err != nil {
		t.Fatal(err)
	}
	jdoe := core.WithPrincipal(ctx, p)
	secret, _ := e.EnableMFA(t, jdoe)
	if _, err := e.Svc.LoginLDAP(ctx, "JDoe", "directory password"); !errors.Is(err, auth.ErrMFARequired) {
		t.Fatalf("no code: %v", err)
	}
	var bad *auth.MFAInvalidError
	if _, err := e.Svc.LoginLDAPWithCode(ctx, "jdoe", "directory password", "000000"); !errors.As(err, &bad) {
		t.Fatalf("wrong code: %v", err)
	}
	if _, err := e.Svc.LoginLDAPWithCode(ctx, "jdoe", "wrong", authtest.TOTP(t, secret, e.Clock.Now())); errors.As(err, &bad) || err == nil {
		t.Fatalf("wrong directory password: %v", err)
	}
	if _, err := e.Svc.LoginLDAPWithCode(ctx, "jdoe", "directory password", authtest.TOTP(t, secret, e.Clock.Now())); err != nil {
		t.Fatalf("right code: %v", err)
	}
	if _, err := e.Svc.Authenticate(ctx, core.Credentials{Username: "jdoe", Password: "directory password"}); !errors.Is(err, auth.ErrTokenRequired) {
		t.Fatalf("basic: %v", err)
	}
	e.Clock.Advance(30 * time.Second)
	if err := e.Svc.DisableMFA(jdoe, "directory password", authtest.TOTP(t, secret, e.Clock.Now())); err != nil {
		t.Fatalf("turn off with the directory password: %v", err)
	}
}

func TestMFAReset(t *testing.T) {
	e, admin, _ := mfaEnv(t, auth.Config{})
	ctx := context.Background()
	alice := e.As(t, "alice", alicePW)
	aliceUser, err := e.Svc.GetUserByName(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Svc.ResetMFA(admin, aliceUser.ID); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("reset while off: %v", err)
	}
	e.EnableMFA(t, alice)
	if _, _, err := e.Svc.CreateSession(ctx, core.PrincipalFrom(alice), false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Svc.ResetMFA(alice, aliceUser.ID); !errors.Is(err, core.ErrInvalid) && !errors.Is(err, core.ErrForbidden) {
		t.Fatalf("alice resets herself: %v", err)
	}
	u, err := e.Svc.ResetMFA(admin, aliceUser.ID)
	if err != nil || u.MFAEnabledAt != nil {
		t.Fatalf("reset = %+v, %v", u, err)
	}
	var sessions int
	if err := e.Pool.QueryRow(ctx, `SELECT count(*) FROM sessions WHERE user_id = $1`, aliceUser.ID).Scan(&sessions); err != nil || sessions != 0 {
		t.Fatalf("sessions left: %d %v", sessions, err)
	}
	ev := successes(e.Audit.Events(auth.AuditMFAReset))
	if len(ev) != 1 || ev[0].Actor != "admin" || ev[0].Details["reset_by"] != "admin" || ev[0].Target != "user:alice" {
		t.Fatalf("audit = %+v", ev)
	}
	if _, err := e.Svc.Login(ctx, "alice", alicePW); err != nil {
		t.Fatalf("password after the reset: %v", err)
	}
	adminUser, _ := e.Svc.GetUserByName(ctx, "admin")
	if _, err := e.Svc.ResetMFA(admin, adminUser.ID); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("admin resets themself: %v", err)
	}
	// Without system:users:admin.
	pw := alicePW
	if _, err := e.Svc.CreateUser(admin, auth.UserInput{Username: "bob", Kind: auth.KindUser, Password: &pw, Roles: []string{"Reader"}}); err != nil {
		t.Fatal(err)
	}
	e.EnableMFA(t, alice)
	if _, err := e.Svc.ResetMFA(e.As(t, "bob", alicePW), aliceUser.ID); !errors.Is(err, core.ErrForbidden) {
		t.Fatalf("bob resets alice: %v", err)
	}
	// The server-side reset, for the last administrator.
	if u, err := e.Svc.ResetMFAByName(ctx, "alice"); err != nil || u.MFAEnabledAt != nil {
		t.Fatalf("cli reset = %+v, %v", u, err)
	}
	if ev := successes(e.Audit.Events(auth.AuditMFAReset)); len(ev) != 2 || ev[1].Actor != auth.SystemActor || ev[1].Details["reset_by"] != "cli" {
		t.Fatalf("cli audit = %+v", ev)
	}
}

func successes(evs []core.AuditEvent) []core.AuditEvent {
	var out []core.AuditEvent
	for _, ev := range evs {
		if ev.Outcome == core.OutcomeSuccess {
			out = append(out, ev)
		}
	}
	return out
}

// Key rotation re-wraps the second-factor secrets with the others.
func TestMFASecretRotation(t *testing.T) {
	oldHex, newHex := strings.Repeat("1a", 32), strings.Repeat("2b", 32)
	oldKey, err := secrets.NewKeyring(oldHex, nil)
	if err != nil {
		t.Fatal(err)
	}
	e, _, _ := mfaEnv(t, auth.Config{}, authtest.WithKeyring(oldKey))
	ctx := context.Background()
	secret, _ := e.EnableMFA(t, e.As(t, "alice", alicePW))

	rotating, err := secrets.NewKeyring(newHex, []string{oldHex})
	if err != nil {
		t.Fatal(err)
	}
	rep, err := secrets.Sweep(ctx, e.Pool, rotating, secrets.SweepOptions{Rewrap: true})
	if err != nil || rep.Rewrapped != 1 || len(rep.Unreadable) != 0 {
		t.Fatalf("sweep = %+v, %v", rep, err)
	}
	newOnly, err := secrets.NewKeyring(newHex, nil)
	if err != nil {
		t.Fatal(err)
	}
	after := authtest.NewOnPool(t, e.Pool, auth.Config{}, e.Clock, authtest.WithKeyring(newOnly))
	if _, err := after.Svc.LoginWithCode(ctx, "alice", alicePW, authtest.TOTP(t, secret, e.Clock.Now())); err != nil {
		t.Fatalf("sign-in after the rotation: %v", err)
	}
	// A secret copied to another user does not open there (bound to the row).
	if _, err := e.Pool.Exec(ctx, `UPDATE users SET mfa_secret = (SELECT mfa_secret FROM users WHERE username = 'alice'),
		mfa_enabled_at = now() WHERE username = 'admin'`); err != nil {
		t.Fatal(err)
	}
	if _, err := after.Svc.LoginWithCode(ctx, "admin", authtest.AdminPassword, authtest.TOTP(t, secret, e.Clock.Now().Add(30*time.Second))); err == nil {
		t.Fatal("a secret moved to another row signed in")
	}
}
