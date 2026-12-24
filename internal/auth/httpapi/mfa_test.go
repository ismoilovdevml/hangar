package httpapi_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jcmturner/gokrb5/v8/iana/etypeID"
	"github.com/jcmturner/gokrb5/v8/keytab"

	"github.com/ismoilovdevml/hangar/internal/auth"
	"github.com/ismoilovdevml/hangar/internal/auth/authtest"
	"github.com/ismoilovdevml/hangar/internal/auth/httpapi"
	"github.com/ismoilovdevml/hangar/internal/core"
)

func basicAuth(user, pass string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
}

func (c *client) loginOTP(user, pass, otp string) (*http.Response, map[string]any) {
	c.t.Helper()
	resp, body := c.do(http.MethodPost, "/auth/login", map[string]any{"username": user, "password": pass, "remember": false, "realm": "local", "otp": otp})
	if resp.StatusCode == http.StatusOK {
		c.csrf = resp.Header.Get("X-CSRF-Token")
	}
	return resp, body
}

// setUpTOTP turns on two-factor sign-in through the API for the signed-in
// client and returns the secret and recovery codes.
func setUpTOTP(t *testing.T, s *testServer, c *client) (string, []any) {
	t.Helper()
	resp, setup := c.do(http.MethodPost, "/me/mfa/totp", nil)
	expect(t, resp, setup, http.StatusCreated, "")
	secret := setup["secret"].(string)
	resp, body := c.do(http.MethodPost, "/me/mfa/totp/confirm", map[string]any{"code": authtest.TOTP(t, secret, s.env.Clock.Now())})
	expect(t, resp, body, http.StatusOK, "")
	if h := resp.Header.Get("X-CSRF-Token"); h != "" {
		c.csrf = h
	}
	s.env.Clock.Advance(30 * time.Second)
	return secret, body["recovery_codes"].([]any)
}

func TestMFAOverHTTP(t *testing.T) {
	s := newFullServer(t)
	s.env.Admin(t)
	c := s.client(t)
	resp, body := c.login("admin", authtest.AdminPassword, false)
	expect(t, resp, body, http.StatusOK, "")
	if m := body["mfa"].(map[string]any); m["available"] != true || m["enabled"] != false || body["mfa_setup_required"] != false {
		t.Fatalf("session before = %v", body)
	}
	other := s.client(t)
	resp, body = other.login("admin", authtest.AdminPassword, false)
	expect(t, resp, body, http.StatusOK, "")

	resp, setup := c.do(http.MethodPost, "/me/mfa/totp", nil)
	expect(t, resp, setup, http.StatusCreated, "")
	secret := setup["secret"].(string)
	if !strings.HasPrefix(setup["uri"].(string), "otpauth://totp/Hangar:admin@") || !strings.HasPrefix(setup["qr_svg"].(string), "<svg") {
		t.Fatalf("setup = %v", setup)
	}
	// The secret appears in that answer only.
	for _, path := range []string{"/auth/session", "/me", "/users"} {
		_, b2 := c.do(http.MethodGet, path, nil)
		if enc, _ := json.Marshal(b2); strings.Contains(string(enc), secret) {
			t.Fatalf("%s shows the secret", path)
		}
	}
	resp, body = c.do(http.MethodPost, "/me/mfa/totp/confirm", map[string]any{"code": "000000"})
	expect(t, resp, body, http.StatusBadRequest, "mfa_invalid")
	resp, body = c.do(http.MethodPost, "/me/mfa/totp/confirm", map[string]any{"code": authtest.TOTP(t, secret, s.env.Clock.Now())})
	expect(t, resp, body, http.StatusOK, "")
	codes := body["recovery_codes"].([]any)
	if len(codes) != 10 || resp.Header.Get("Set-Cookie") == "" {
		t.Fatalf("confirm = %v (cookies %q)", body, resp.Header.Values("Set-Cookie"))
	}
	c.csrf = resp.Header.Get("X-CSRF-Token")
	// The confirming session continues on its new cookie; the other ended.
	resp, body = c.do(http.MethodGet, "/auth/session", nil)
	expect(t, resp, body, http.StatusOK, "")
	if m := body["mfa"].(map[string]any); m["enabled"] != true || m["recovery_codes_left"] != float64(10) {
		t.Fatalf("session after = %v", body)
	}
	resp, body = other.do(http.MethodGet, "/auth/session", nil)
	expect(t, resp, body, http.StatusUnauthorized, "")
	s.env.Clock.Advance(30 * time.Second)

	// Sign-in: no session without the code.
	n := s.client(t)
	resp, body = n.login("admin", authtest.AdminPassword, false)
	expect(t, resp, body, http.StatusUnauthorized, "mfa_required")
	if len(resp.Cookies()) != 0 || sessionCookie(t, n) != "" {
		t.Fatalf("mfa_required set cookies: %v", resp.Cookies())
	}
	resp, body = n.do(http.MethodGet, "/auth/session", nil)
	expect(t, resp, body, http.StatusUnauthorized, "unauthenticated")
	resp, body = n.loginOTP("admin", authtest.AdminPassword, "123456")
	expect(t, resp, body, http.StatusUnauthorized, "mfa_invalid")
	if d, _ := body["details"].(map[string]any); d["attempts_left"] != float64(4) || len(resp.Cookies()) != 0 {
		t.Fatalf("mfa_invalid = %v", body)
	}
	// A wrong password says nothing about the factor.
	resp, body = n.loginOTP("admin", "wrong password!!", authtest.TOTP(t, secret, s.env.Clock.Now()))
	expect(t, resp, body, http.StatusUnauthorized, "unauthenticated")
	code := authtest.TOTP(t, secret, s.env.Clock.Now())
	resp, body = n.loginOTP("admin", authtest.AdminPassword, code)
	expect(t, resp, body, http.StatusOK, "")
	resp, body = s.client(t).loginOTP("admin", authtest.AdminPassword, code)
	expect(t, resp, body, http.StatusUnauthorized, "mfa_invalid")
	resp, body = s.client(t).loginOTP("admin", authtest.AdminPassword, codes[0].(string))
	expect(t, resp, body, http.StatusOK, "")
	resp, body = s.client(t).loginOTP("admin", authtest.AdminPassword, codes[0].(string))
	expect(t, resp, body, http.StatusUnauthorized, "mfa_invalid")

	// HTTP Basic with the password is refused; a token works.
	b := s.client(t)
	b.header.Set("Authorization", basicAuth("admin", authtest.AdminPassword))
	resp, body = b.do(http.MethodGet, "/auth/session", nil)
	expect(t, resp, body, http.StatusUnauthorized, "token_required")
	if !strings.Contains(body["message"].(string), "access token") {
		t.Fatalf("message = %v", body)
	}
	resp, body = n.do(http.MethodPost, "/tokens", map[string]any{"name": "ci", "scopes": []string{"repo:*:read"}, "expires_at": s.env.Clock.Now().Add(time.Hour)})
	expect(t, resp, body, http.StatusCreated, "")
	tok := body["secret"].(string)
	for _, h := range []string{"Bearer " + tok, basicAuth("admin", tok)} {
		tc := s.client(t)
		tc.header.Set("Authorization", h)
		resp, body = tc.do(http.MethodGet, "/auth/session", nil)
		expect(t, resp, body, http.StatusOK, "")
	}
	// A token cannot change the factor.
	tc := s.client(t)
	tc.header.Set("Authorization", "Bearer "+tok)
	resp, body = tc.do(http.MethodDelete, "/me/mfa", map[string]any{"password": authtest.AdminPassword, "code": codes[1]})
	expect(t, resp, body, http.StatusForbidden, "")

	// New recovery codes, then turn it off.
	resp, body = n.do(http.MethodPost, "/me/mfa/recovery-codes", map[string]any{"code": "000000"})
	expect(t, resp, body, http.StatusBadRequest, "mfa_invalid")
	s.env.Clock.Advance(30 * time.Second)
	resp, body = n.do(http.MethodPost, "/me/mfa/recovery-codes", map[string]any{"code": authtest.TOTP(t, secret, s.env.Clock.Now())})
	expect(t, resp, body, http.StatusOK, "")
	fresh := body["recovery_codes"].([]any)
	resp, body = n.do(http.MethodDelete, "/me/mfa", map[string]any{"password": "wrong password!!", "code": fresh[0]})
	expect(t, resp, body, http.StatusBadRequest, "invalid_argument")
	resp, _ = n.do(http.MethodDelete, "/me/mfa", map[string]any{"password": authtest.AdminPassword, "code": fresh[0]})
	expect(t, resp, nil, http.StatusNoContent, "")
	resp, body = s.client(t).login("admin", authtest.AdminPassword, false)
	expect(t, resp, body, http.StatusOK, "")
}

func TestMFAAdminReset(t *testing.T) {
	s := newFullServer(t)
	s.env.Admin(t)
	adm := s.client(t)
	resp, body := adm.login("admin", authtest.AdminPassword, false)
	expect(t, resp, body, http.StatusOK, "")
	resp, body = adm.do(http.MethodPost, "/users", map[string]any{"username": "alice", "kind": "user", "password": pw, "roles": []string{"Reader"}})
	expect(t, resp, body, http.StatusCreated, "")
	aliceID := body["id"].(string)
	if body["mfa_enabled"] != false {
		t.Fatalf("member = %v", body)
	}
	ac := s.client(t)
	resp, body = ac.login("alice", pw, false)
	expect(t, resp, body, http.StatusOK, "")
	setUpTOTP(t, s, ac)
	resp, body = adm.do(http.MethodGet, "/users/"+aliceID, nil)
	expect(t, resp, body, http.StatusOK, "")
	if body["mfa_enabled"] != true {
		t.Fatalf("member = %v", body)
	}
	// Alice cannot reset it for others or herself through this route.
	resp, body = ac.do(http.MethodDelete, "/users/"+aliceID+"/mfa", nil)
	expect(t, resp, body, http.StatusForbidden, "forbidden")
	resp, body = adm.do(http.MethodDelete, "/users/"+aliceID+"/mfa", nil)
	expect(t, resp, body, http.StatusOK, "")
	if body["mfa_enabled"] != false {
		t.Fatalf("after reset = %v", body)
	}
	resp, body = ac.do(http.MethodGet, "/auth/session", nil)
	expect(t, resp, body, http.StatusUnauthorized, "")
	resp, body = adm.do(http.MethodDelete, "/users/"+aliceID+"/mfa", nil)
	expect(t, resp, body, http.StatusBadRequest, "invalid_argument")
	resp, body = s.client(t).login("alice", pw, false)
	expect(t, resp, body, http.StatusOK, "")
}

// auth.mfa.require: a password session of a covered user without the
// factor reaches the session, the set-up and sign-out, nothing else.
func TestMFASetupRequiredSession(t *testing.T) {
	key := authtest.TestKeyring(t)
	env := authtest.New(t, auth.Config{}, authtest.WithKeyring(key))
	env.Admin(t)
	env = authtest.NewOnPool(t, env.Pool, auth.Config{MFA: auth.MFAConfig{Require: auth.MFARequireAdmins}}, env.Clock, authtest.WithKeyring(key))
	whoami := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"principal":"` + core.PrincipalFrom(r.Context()).Name + `"}`))
	}
	r := chi.NewRouter()
	r.Route("/api/v1", func(r chi.Router) {
		o := httpapi.Options{Organization: httpapi.Organization{Slug: "acme", Name: "Acme"}}
		r.Use(httpapi.Middleware(env.Svc, o))
		httpapi.Register(r, env.Svc, o)
		r.Get("/repositories", whoami)
		r.Get("/system/status", whoami)
	})
	srv := httptest.NewTLSServer(r)
	t.Cleanup(srv.Close)
	s := &testServer{Server: srv, env: env}

	c := s.client(t)
	resp, body := c.login("admin", authtest.AdminPassword, false)
	expect(t, resp, body, http.StatusOK, "")
	if body["mfa_setup_required"] != true || len(body["privileges"].([]any)) != 0 || body["mfa"].(map[string]any)["required"] != true {
		t.Fatalf("login = %v", body)
	}
	id := body["user"].(map[string]any)["id"].(string)
	for _, rt := range []struct{ method, path string }{
		{http.MethodGet, "/users"},
		{http.MethodGet, "/users/" + id},
		{http.MethodDelete, "/users/" + id + "/mfa"},
		{http.MethodGet, "/tokens"},
		{http.MethodPost, "/tokens"},
		{http.MethodPut, "/me/password"},
		{http.MethodPut, "/me/profile"},
		{http.MethodGet, "/me/sessions"},
		{http.MethodPost, "/me/mfa/recovery-codes"},
		{http.MethodDelete, "/me/mfa"},
		{http.MethodGet, "/roles"},
		{http.MethodGet, "/repositories"},
		{http.MethodGet, "/no/such/route"},
	} {
		resp, body := c.do(rt.method, rt.path, map[string]any{})
		expect(t, resp, body, http.StatusForbidden, "mfa_setup_required")
	}
	resp, body = c.do(http.MethodGet, "/system/status", nil)
	expect(t, resp, body, http.StatusOK, "")
	if body["principal"] != core.AnonymousName {
		t.Fatalf("public route principal = %v", body)
	}
	resp, body = c.do(http.MethodGet, "/me", nil)
	expect(t, resp, body, http.StatusOK, "")
	// HTTP Basic with the password is limited the same way.
	b := s.client(t)
	b.header.Set("Authorization", basicAuth("admin", authtest.AdminPassword))
	resp, body = b.do(http.MethodGet, "/users", nil)
	expect(t, resp, body, http.StatusForbidden, "mfa_setup_required")

	secret, _ := setUpTOTP(t, s, c)
	resp, body = c.do(http.MethodGet, "/users", nil)
	expect(t, resp, body, http.StatusOK, "")
	resp, body = c.do(http.MethodGet, "/auth/session", nil)
	expect(t, resp, body, http.StatusOK, "")
	if body["mfa_setup_required"] != false || len(body["privileges"].([]any)) == 0 {
		t.Fatalf("session after set-up = %v", body)
	}
	// Required: it cannot be turned off.
	resp, body = c.do(http.MethodDelete, "/me/mfa", map[string]any{"password": authtest.AdminPassword, "code": authtest.TOTP(t, secret, s.env.Clock.Now())})
	expect(t, resp, body, http.StatusForbidden, "forbidden")
}

// Kerberos sign-ins are never asked for a code and never limited by the policy.
func TestMFAKerberosNotAsked(t *testing.T) {
	ctx := context.Background()
	kt := keytab.New()
	if err := kt.AddEntry(krbSPN, krbRealm, "service password", time.Now(), 1, etypeID.AES256_CTS_HMAC_SHA1_96); err != nil {
		t.Fatal(err)
	}
	cfg := auth.Config{Kerberos: auth.KerberosConfig{Enabled: true, ServicePrincipal: krbSPN, Realms: []string{krbRealm}}}
	key := authtest.TestKeyring(t)
	env := authtest.New(t, cfg, authtest.WithKeytab(kt), authtest.WithKeyring(key))
	admin := env.Admin(t)
	for _, name := range []string{"jdoe", "kim"} {
		if _, err := env.Svc.CreateUser(admin, auth.UserInput{Username: name, Kind: auth.KindUser}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := env.Pool.Exec(ctx, `UPDATE users SET source = 'ldap' WHERE username IN ('jdoe', 'kim')`); err != nil {
		t.Fatal(err)
	}
	cred := func(user string) core.Credentials {
		return core.Credentials{Negotiate: strings.TrimPrefix(negotiate(t, kt, user, krbRealm), "Negotiate ")}
	}
	p, err := env.Svc.Authenticate(ctx, cred("jdoe"))
	if err != nil {
		t.Fatal(err)
	}
	env.EnableMFA(t, core.WithPrincipal(ctx, p))

	cfg.MFA.Require = auth.MFARequireAll
	strict := authtest.NewOnPool(t, env.Pool, cfg, env.Clock, authtest.WithKeytab(kt), authtest.WithKeyring(key))
	for _, user := range []string{"jdoe", "kim"} {
		if p, err := strict.Svc.Authenticate(ctx, cred(user)); err != nil || p.Restricted() {
			t.Fatalf("kerberos %s = %+v, %v", user, p, err)
		}
	}
	// A browser session started with Kerberos is not limited either.
	r := chi.NewRouter()
	r.Mount("/api/v1", httpapi.Routes(strict.Svc, httpapi.Options{}))
	srv := httptest.NewTLSServer(r)
	t.Cleanup(srv.Close)
	s := &testServer{Server: srv, env: strict}
	c := s.client(t)
	c.hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1"+httpapi.KerberosPath, nil)
	req.Header.Set("Authorization", negotiate(t, kt, "kim", krbRealm))
	resp, err := c.hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound || sessionCookie(t, c) == "" {
		t.Fatalf("kerberos sign-in = %d", resp.StatusCode)
	}
	resp, body := c.do(http.MethodGet, "/auth/session", nil)
	expect(t, resp, body, http.StatusOK, "")
	if body["mfa_setup_required"] != false || body["user"].(map[string]any)["username"] != "kim" {
		t.Fatalf("kerberos session = %v", body)
	}
	// The same user signing in with a password would be limited.
	if !body["mfa"].(map[string]any)["required"].(bool) {
		t.Fatalf("policy does not cover kim: %v", body)
	}
}
