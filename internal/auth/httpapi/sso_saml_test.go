package httpapi_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/ismoilovdevml/hangar/internal/auth"
	"github.com/ismoilovdevml/hangar/internal/auth/authtest"
	"github.com/ismoilovdevml/hangar/internal/auth/httpapi"
	"github.com/ismoilovdevml/hangar/internal/auth/saml"
	"github.com/ismoilovdevml/hangar/internal/auth/saml/samltest"
)

// A browser signs in with SAML: start, the provider, the ACS, a session
// whose roles come from the group mapping.
func TestSAMLSignIn(t *testing.T) {
	ctx := context.Background()
	env := authtest.New(t, auth.Config{})
	idp := samltest.New(t, "idp.acme.example")
	cfg := auth.SAMLConfig{Enabled: true, DisplayName: "Entra ID", IDPMetadataXML: idp.Metadata(), AutoCreate: true,
		EmailAttribute: samltest.EmailAttribute, NameAttribute: samltest.NameAttribute, GroupsAttribute: samltest.GroupsAttribute,
		GroupRoles: map[string][]string{"devops": {"Publisher"}}, DefaultRoles: []string{"Reader"}, AllowedGroups: []string{"staff"}}
	if err := env.Svc.SetSAML(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	var h http.Handler
	s := &testServer{env: env}
	s.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	t.Cleanup(s.Close)
	p, err := saml.New(cfg, saml.Options{BaseURL: s.URL, StateKey: make([]byte, 32)})
	if err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	r.Mount("/api/v1", httpapi.Routes(env.Svc, httpapi.Options{Organization: httpapi.Organization{Slug: "acme", Name: "Acme"},
		BaseURL: s.URL, SAMLSource: func() *saml.Provider { return p }}))
	h = r

	c := s.client(t)
	resp, body := c.do(http.MethodGet, "/auth/providers", nil)
	expect(t, resp, body, http.StatusOK, "")
	if sp, _ := body["saml"].(map[string]any); sp["enabled"] != true || sp["start_url"] != "/api/v1/auth/saml/start" || sp["display_name"] != "Entra ID" {
		t.Fatalf("providers = %v", body)
	}
	md, err := c.hc.Get(s.URL + "/api/v1/auth/saml/metadata")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(md.Body)
	_ = md.Body.Close()
	idp.Register(b)

	signIn := func(user string, groups ...string) *http.Response {
		t.Helper()
		noFollow := &http.Client{Transport: c.hc.Transport, Jar: c.hc.Jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := noFollow.Get(s.URL + "/api/v1/auth/saml/start?redirect=" + url.QueryEscape("/repositories"))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		loc := resp.Header.Get("Location")
		if resp.StatusCode != http.StatusFound || !strings.HasPrefix(loc, "https://idp.acme.example/sso?") {
			t.Fatalf("start: %d %s", resp.StatusCode, loc)
		}
		if sc := resp.Header.Get("Set-Cookie"); !strings.Contains(sc, "SameSite=None") || !strings.Contains(sc, "Secure") {
			t.Fatalf("state cookie %q", sc)
		}
		acs, form := idp.Respond(loc, samltest.User(user, groups...))
		resp, err = noFollow.PostForm(acs, form)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp
	}

	if resp := signIn("jdoe", "staff", "devops"); resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/repositories" {
		t.Fatalf("acs: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	resp, body = c.do(http.MethodGet, "/auth/session", nil)
	expect(t, resp, body, http.StatusOK, "")
	user := body["user"].(map[string]any)
	if user["username"] != "jdoe" || user["source"] != "saml" || user["email"] != "jdoe@acme.example" {
		t.Fatalf("session = %v", body)
	}
	if roles := user["roles"].([]any); !slices.Equal(roles, []any{"Publisher", "Reader"}) {
		t.Fatalf("roles = %v", roles)
	}

	// Outside the allowed groups: back to the login page.
	c = s.client(t)
	if resp := signIn("eve", "contractors"); resp.Header.Get("Location") != "/login?error="+auth.CodeGroupDenied {
		t.Fatalf("denied group: %s", resp.Header.Get("Location"))
	}
	// A captured response and state cookie work once: a replay, on this or
	// any other node, is refused.
	{
		c := s.client(t)
		noFollow := &http.Client{Transport: c.hc.Transport, Jar: c.hc.Jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := noFollow.Get(s.URL + "/api/v1/auth/saml/start")
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		var state string
		for _, ck := range resp.Cookies() {
			if ck.Name == saml.CookieName {
				state = ck.Value
			}
		}
		acs, form := idp.Respond(resp.Header.Get("Location"), samltest.User("jdoe", "staff"))
		post := func() string {
			t.Helper()
			req, _ := http.NewRequest(http.MethodPost, acs, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.AddCookie(&http.Cookie{Name: saml.CookieName, Value: state})
			resp, err := (&http.Client{Transport: c.hc.Transport, CheckRedirect: noFollow.CheckRedirect}).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			return resp.Header.Get("Location")
		}
		if loc := post(); loc != "/" {
			t.Fatalf("first use landed on %s", loc)
		}
		if loc := post(); loc != "/login?error="+saml.CodeState {
			t.Fatalf("replayed response landed on %s", loc)
		}
	}

	// A response replayed without its browser's state cookie is refused.
	resp, err = c.hc.PostForm(s.URL+"/api/v1/auth/saml/acs", url.Values{"SAMLResponse": {"x"}, "RelayState": {"y"}})
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if !strings.Contains(resp.Request.URL.String(), "/login?error=sso_state") {
		t.Fatalf("replay landed on %s", resp.Request.URL)
	}
}
