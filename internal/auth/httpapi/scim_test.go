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
	"github.com/ismoilovdevml/hangar/internal/core"
)

// The provisioning an identity provider such as Entra ID runs: find, create
// and group a user, who then signs in with SAML and gets the group's roles
// without the assertion carrying groups; deactivation disables, group
// removal drops the role, deletion deletes.
func TestSCIMProvisioning(t *testing.T) {
	ctx := context.Background()
	env := authtest.New(t, auth.Config{})
	idp := samltest.New(t, "idp.acme.example")
	cfg := auth.SAMLConfig{Enabled: true, IDPMetadataXML: idp.Metadata(), EmailAttribute: samltest.EmailAttribute,
		GroupRoles: map[string][]string{"hangar-devops": {"Publisher"}, "hangar-admins": {"Admin"}}, DefaultRoles: []string{"Reader"}}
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

	env.Admin(t)
	admin := s.client(t)
	if resp, body := admin.login("admin", authtest.AdminPassword, false); resp.StatusCode != http.StatusOK {
		t.Fatalf("admin login: %v", body)
	}
	// Off: 404.
	resp, body := admin.do(http.MethodGet, "/scim/v2/Users", nil)
	expect(t, resp, body, http.StatusNotFound, "")
	if err := env.Svc.SetSCIM(auth.SCIMConfig{Enabled: true, Source: auth.SourceSAML}); err != nil {
		t.Fatal(err)
	}
	if resp, _ := admin.do(http.MethodGet, "/scim/v2/ServiceProviderConfig", nil); resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/scim+json" {
		t.Fatalf("service provider config: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	resp, body = admin.do(http.MethodGet, "/scim/v2/Users?filter="+url.QueryEscape(`userName eq "jdoe"`), nil)
	if resp.StatusCode != http.StatusOK || body["totalResults"] != float64(0) {
		t.Fatalf("lookup before create: %d %v", resp.StatusCode, body)
	}
	resp, body = admin.do(http.MethodPost, "/scim/v2/Users", map[string]any{
		"schemas": []string{"urn:ietf:params:scim:schemas:core:2.0:User"}, "userName": "jdoe", "externalId": "e-1",
		"name": map[string]string{"givenName": "John", "familyName": "Doe"}, "active": true,
		"emails": []map[string]any{{"value": "jdoe@acme.example", "type": "work", "primary": true}}})
	if resp.StatusCode != http.StatusCreated || body["userName"] != "jdoe" || body["displayName"] != "John Doe" || body["externalId"] != "e-1" {
		t.Fatalf("create: %d %v", resp.StatusCode, body)
	}
	uid := body["id"].(string)
	resp, body = admin.do(http.MethodPost, "/scim/v2/Users", map[string]any{"userName": "jdoe"})
	if resp.StatusCode != http.StatusConflict || body["scimType"] != "uniqueness" {
		t.Fatalf("duplicate: %d %v", resp.StatusCode, body)
	}
	resp, body = admin.do(http.MethodPost, "/scim/v2/Groups", map[string]any{"displayName": "hangar-devops", "members": []map[string]string{{"value": uid}}})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("group: %d %v", resp.StatusCode, body)
	}
	gid := body["id"].(string)
	roles := func() []string {
		t.Helper()
		u, err := env.Svc.GetUserByName(ctx, "jdoe")
		if err != nil {
			t.Fatal(err)
		}
		return u.Roles
	}
	if got := roles(); !slices.Equal(got, []string{"Publisher", "Reader"}) {
		t.Fatalf("roles from the SCIM group = %v", got)
	}
	resp, body = admin.do(http.MethodGet, "/scim/v2/Users/"+uid, nil)
	if g, _ := body["groups"].([]any); resp.StatusCode != http.StatusOK || len(g) != 1 {
		t.Fatalf("user groups: %v", body)
	}

	// A token the user made survives neither deactivation nor reactivation.
	if _, err := env.Pool.Exec(ctx, `INSERT INTO tokens (user_id, name, hash, prefix, expires_at)
		VALUES ($1, 'laptop', decode(repeat('0a', 32), 'hex'), 'hgr_x', now() + interval '1 day')`, uid); err != nil {
		t.Fatal(err)
	}
	// Entra ID deactivates with a string boolean.
	resp, body = admin.do(http.MethodPatch, "/scim/v2/Users/"+uid, map[string]any{"schemas": []string{"urn:ietf:params:scim:api:messages:2.0:PatchOp"},
		"Operations": []map[string]any{{"op": "Replace", "path": "active", "value": "False"}}})
	if resp.StatusCode != http.StatusOK || body["active"] != false {
		t.Fatalf("deactivate: %d %v", resp.StatusCode, body)
	}
	var live int
	if err := env.Pool.QueryRow(ctx, `SELECT count(*) FROM tokens WHERE user_id = $1 AND revoked_at IS NULL`, uid).Scan(&live); err != nil || live != 0 {
		t.Fatalf("tokens alive after deactivation: %d, %v", live, err)
	}
	browser := s.client(t)
	signIn := func() string {
		t.Helper()
		noFollow := &http.Client{Transport: browser.hc.Transport, Jar: browser.hc.Jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		md, err := noFollow.Get(s.URL + "/api/v1/auth/saml/metadata")
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(md.Body)
		_ = md.Body.Close()
		idp.Register(b)
		resp, err := noFollow.Get(s.URL + "/api/v1/auth/saml/start")
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		acs, form := idp.Respond(resp.Header.Get("Location"), samltest.User("jdoe")) // no groups in the assertion
		resp, err = noFollow.PostForm(acs, form)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.Header.Get("Location")
	}
	if loc := signIn(); loc != "/login?error="+auth.CodeAccountDisabled {
		t.Fatalf("disabled user signed in: %s", loc)
	}
	admin.do(http.MethodPatch, "/scim/v2/Users/"+uid, map[string]any{"Operations": []map[string]any{{"op": "replace", "value": map[string]any{"active": true}}}})
	if loc := signIn(); loc != "/" {
		t.Fatalf("sign-in after reactivation: %s", loc)
	}
	// The SAML sign-in linked the provisioned account and kept the SCIM group's roles.
	if got := roles(); !slices.Equal(got, []string{"Publisher", "Reader"}) {
		t.Fatalf("roles after sign-in = %v", got)
	}

	resp, body = admin.do(http.MethodPatch, "/scim/v2/Groups/"+gid, map[string]any{
		"Operations": []map[string]any{{"op": "Remove", "path": `members[value eq "` + uid + `"]`}}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("remove member: %d %v", resp.StatusCode, body)
	}
	if got := roles(); !slices.Equal(got, []string{"Reader"}) {
		t.Fatalf("roles after leaving the group = %v", got)
	}

	// Only administrators of users.
	reader := s.client(t)
	pw := "plum orbit lantern 42"
	if _, err := env.Svc.CreateUser(env.Admin(t), auth.UserInput{Username: "reader", Kind: auth.KindUser, Password: &pw, Roles: []string{"Reader"}}); err != nil {
		t.Fatal(err)
	}
	reader.login("reader", pw, false)
	if resp, _ := reader.do(http.MethodGet, "/scim/v2/Users", nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("reader listed users: %d", resp.StatusCode)
	}

	// An administrator of users only cannot reach Admin through a group that
	// maps to it, nor put an account of another source in a group.
	if _, err := env.Svc.CreateRole(env.Admin(t), auth.RoleInput{Name: "User admins",
		Privileges: []core.Privilege{core.MustParsePrivilege("system:users:admin")}}); err != nil {
		t.Fatal(err)
	}
	if _, err := env.Svc.CreateUser(env.Admin(t), auth.UserInput{Username: "useradmin", Kind: auth.KindUser, Password: &pw, Roles: []string{"User admins"}}); err != nil {
		t.Fatal(err)
	}
	ua := s.client(t)
	ua.login("useradmin", pw, false)
	local, err := env.Svc.GetUserByName(ctx, "useradmin")
	if err != nil {
		t.Fatal(err)
	}
	resp, body = ua.do(http.MethodPost, "/scim/v2/Groups", map[string]any{"displayName": "hangar-devops-2", "members": []map[string]string{{"value": local.ID}}})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("local account in a SCIM group: %d %v", resp.StatusCode, body)
	}
	resp, body = ua.do(http.MethodPost, "/scim/v2/Groups", map[string]any{"displayName": "hangar-admins", "members": []map[string]string{{"value": uid}}})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("group mapped to Admin by an administrator of users: %d %v", resp.StatusCode, body)
	}
	if got := roles(); slices.Contains(got, "Admin") {
		t.Fatalf("roles after the refused group = %v", got)
	}
	// Admin, who covers it, can.
	resp, body = admin.do(http.MethodPost, "/scim/v2/Groups", map[string]any{"displayName": "hangar-admins", "members": []map[string]string{{"value": uid}}})
	if resp.StatusCode != http.StatusCreated || !slices.Contains(roles(), "Admin") {
		t.Fatalf("group mapped to Admin by Admin: %d %v %v", resp.StatusCode, body, roles())
	}
	adminsGroup := body["id"].(string)
	resp, body = ua.do(http.MethodPatch, "/scim/v2/Groups/"+adminsGroup, map[string]any{
		"Operations": []map[string]any{{"op": "Remove", "path": `members[value eq "` + uid + `"]`}}})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("administrator of users took Admin away: %d %v", resp.StatusCode, body)
	}

	if resp, _ := admin.do(http.MethodDelete, "/scim/v2/Users/"+uid, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete: %d", resp.StatusCode)
	}
	if resp, body := admin.do(http.MethodGet, "/scim/v2/Users/"+uid, nil); resp.StatusCode != http.StatusNotFound || !strings.Contains(body["schemas"].([]any)[0].(string), "Error") {
		t.Fatalf("deleted user: %d %v", resp.StatusCode, body)
	}
}
