package httpapi_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	krbclient "github.com/jcmturner/gokrb5/v8/client"
	"github.com/jcmturner/gokrb5/v8/config"
	"github.com/jcmturner/gokrb5/v8/iana/etypeID"
	"github.com/jcmturner/gokrb5/v8/iana/nametype"
	"github.com/jcmturner/gokrb5/v8/keytab"
	"github.com/jcmturner/gokrb5/v8/messages"
	"github.com/jcmturner/gokrb5/v8/spnego"
	"github.com/jcmturner/gokrb5/v8/types"

	"github.com/ismoilovdevml/hangar/internal/auth"
	"github.com/ismoilovdevml/hangar/internal/auth/authtest"
	"github.com/ismoilovdevml/hangar/internal/auth/httpapi"
	"github.com/ismoilovdevml/hangar/internal/core"
)

const (
	krbRealm = "CORP.TEST"
	krbSPN   = "HTTP/hangar.corp.test"
)

// negotiate is the Authorization header value a browser sends for user
// (user@realm), with a ticket for the service in kt, as a KDC would issue.
func negotiate(t *testing.T, kt *keytab.Keytab, user, realm string) string {
	t.Helper()
	now := time.Now().UTC()
	cname := types.NewPrincipalName(nametype.KRB_NT_PRINCIPAL, user)
	sname := types.NewPrincipalName(nametype.KRB_NT_SRV_INST, krbSPN)
	tkt, key, err := messages.NewTicket(cname, realm, sname, krbRealm, types.NewKrbFlags(), kt, etypeID.AES256_CTS_HMAC_SHA1_96, 1,
		now, now, now.Add(time.Hour), now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	cl := krbclient.NewWithPassword(user, realm, "unused", config.New(), krbclient.DisablePAFXFAST(true))
	nti, err := spnego.NewNegTokenInitKRB5(cl, tkt, key)
	if err != nil {
		t.Fatal(err)
	}
	b, err := (&spnego.SPNEGOToken{Init: true, NegTokenInit: nti}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return "Negotiate " + base64.StdEncoding.EncodeToString(b)
}

// Kerberos signs in directory users by their ticket: API requests with
// Authorization: Negotiate, and the browser's sign-in, which starts a
// session. Local accounts, unknown realms, forged and replayed tokens are
// refused.
func TestKerberos(t *testing.T) {
	ctx := context.Background()
	kt := keytab.New()
	if err := kt.AddEntry(krbSPN, krbRealm, "service password", time.Now(), 1, etypeID.AES256_CTS_HMAC_SHA1_96); err != nil {
		t.Fatal(err)
	}
	other := keytab.New()
	if err := other.AddEntry(krbSPN, krbRealm, "another password", time.Now(), 1, etypeID.AES256_CTS_HMAC_SHA1_96); err != nil {
		t.Fatal(err)
	}
	env := authtest.New(t, auth.Config{Kerberos: auth.KerberosConfig{Enabled: true, ServicePrincipal: krbSPN, Realms: []string{krbRealm}}},
		authtest.WithKeytab(kt))
	admin := env.Admin(t)
	pw := "plum orbit lantern 42"
	for _, name := range []string{"jdoe", "localuser"} {
		if _, err := env.Svc.CreateUser(admin, auth.UserInput{Username: name, Kind: auth.KindUser, Password: &pw}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := env.Pool.Exec(ctx, `UPDATE users SET source = 'ldap' WHERE username = 'jdoe'`); err != nil {
		t.Fatal(err)
	}

	r := chi.NewRouter()
	r.Mount("/api/v1", httpapi.Routes(env.Svc, httpapi.Options{Organization: httpapi.Organization{Slug: "acme", Name: "Acme"}}))
	srv := httptest.NewTLSServer(r)
	t.Cleanup(srv.Close)
	noRedirect := srv.Client()
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	get := func(path, authz string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		if authz != "" {
			req.Header.Set("Authorization", authz)
		}
		resp, err := noRedirect.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp
	}

	// An API request with a ticket acts as the user.
	p, err := env.Svc.Authenticate(ctx, core.Credentials{Negotiate: strings.TrimPrefix(negotiate(t, kt, "jdoe", krbRealm), "Negotiate ")})
	if err != nil || p.Name != "jdoe" || p.Source != auth.SourceKerberos {
		t.Fatalf("API principal = %+v, %v", p, err)
	}
	if resp := get("/api/v1/me", negotiate(t, kt, "jdoe", krbRealm)); resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /me with a ticket = %d", resp.StatusCode)
	}
	// A replayed token is refused.
	tok := negotiate(t, kt, "jdoe", krbRealm)
	if resp := get("/api/v1/me", tok); resp.StatusCode != http.StatusOK {
		t.Fatalf("first use = %d", resp.StatusCode)
	}
	if resp := get("/api/v1/me", tok); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("replayed token = %d", resp.StatusCode)
	}
	// Each accepted token is recorded in the database, so another node
	// (whose gokrb5 replay cache is its own) refuses it too.
	var used int
	if err := env.Pool.QueryRow(ctx, `SELECT count(*) FROM oidc_exchanged_ids WHERE issuer = $1`, auth.ReplayKerberos).Scan(&used); err != nil || used < 3 {
		t.Fatalf("recorded kerberos tokens = %d, %v", used, err)
	}
	// The record names the AP-REQ, not the header: the same ticket sent
	// bare instead of in SPNEGO (or re-encoded) is the same record.
	raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(tok, "Negotiate "))
	var st spnego.SPNEGOToken
	var k5 spnego.KRB5Token
	if err := st.Unmarshal(raw); err != nil {
		t.Fatal(err)
	}
	if err := k5.Unmarshal(st.NegTokenInit.MechTokenBytes); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(k5.APReq.EncryptedAuthenticator.Cipher)
	if err := env.Svc.ClaimOnce(ctx, auth.ReplayKerberos, hex.EncodeToString(sum[:]), time.Minute); !errors.Is(err, auth.ErrReplayed) {
		t.Errorf("the AP-REQ of a used token was not recorded: %v", err)
	}
	if err := env.Svc.ClaimOnce(ctx, auth.ReplayKerberos, "same-token", time.Minute); err != nil {
		t.Fatal(err)
	}
	node2 := authtest.NewOnPool(t, env.Pool, auth.Config{}, env.Clock)
	if err := node2.Svc.ClaimOnce(ctx, auth.ReplayKerberos, "same-token", time.Minute); !errors.Is(err, auth.ErrReplayed) {
		t.Errorf("claimed twice across nodes: %v", err)
	}
	// Once expired, the record no longer blocks (purged with the others).
	if _, err := env.Pool.Exec(ctx, `UPDATE oidc_exchanged_ids SET expires_at = now() - interval '1 second' WHERE jti = 'same-token'`); err != nil {
		t.Fatal(err)
	}
	if err := node2.Svc.ClaimOnce(ctx, auth.ReplayKerberos, "same-token", time.Minute); err != nil {
		t.Errorf("expired record still blocks: %v", err)
	}
	for name, h := range map[string]string{
		"local account":       negotiate(t, kt, "localuser", krbRealm),
		"unknown user":        negotiate(t, kt, "nobody", krbRealm),
		"other realm":         negotiate(t, kt, "jdoe", "EVIL.TEST"),
		"another service key": negotiate(t, other, "jdoe", krbRealm),
		"garbage":             "Negotiate bm90IGEgdG9rZW4=",
	} {
		if resp := get("/api/v1/me", h); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s = %d", name, resp.StatusCode)
		}
	}

	// The browser: a challenge first, then the ticket starts a session.
	resp := get("/api/v1/auth/kerberos/login?redirect=/browse", "")
	if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") != "Negotiate" {
		t.Fatalf("challenge = %d %v", resp.StatusCode, resp.Header)
	}
	resp = get("/api/v1/auth/kerberos/login?redirect=/browse", negotiate(t, kt, "jdoe", krbRealm))
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/browse" {
		t.Fatalf("sign-in = %d %v", resp.StatusCode, resp.Header)
	}
	var session *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "hangar_session" {
			session = c
		}
	}
	if session == nil || session.Value == "" {
		t.Fatalf("no session cookie: %v", resp.Cookies())
	}
	resp = get("/api/v1/auth/kerberos/login", negotiate(t, kt, "localuser", krbRealm))
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/login?error=kerberos_failed" {
		t.Fatalf("refused sign-in = %d %v", resp.StatusCode, resp.Header)
	}
	if logins := env.Audit.Events(auth.AuditLogin); len(logins) == 0 || logins[len(logins)-1].Details["method"] != auth.MethodKerberos {
		t.Errorf("audit = %v", logins)
	}
}
