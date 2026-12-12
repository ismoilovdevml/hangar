package settings_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/auth"
	"github.com/ismoilovdevml/hangar/internal/auth/authtest"
	"github.com/ismoilovdevml/hangar/internal/auth/httpapi"
	"github.com/ismoilovdevml/hangar/internal/auth/ldap"
	"github.com/ismoilovdevml/hangar/internal/auth/oidc"
	"github.com/ismoilovdevml/hangar/internal/auth/saml"
	"github.com/ismoilovdevml/hangar/internal/auth/saml/samltest"
	"github.com/ismoilovdevml/hangar/internal/settings"
)

// SAML settings are checked, stored and put into effect on save.
func TestSAMLGoesLive(t *testing.T) {
	ae := authtest.New(t, auth.Config{})
	admin := ae.Admin(t)
	runtime := settings.NewAuthRuntime(ae.Svc, nil, oidc.Options{RedirectURL: "https://hangar.example.com" + oidc.CallbackPath}, ldap.Options{}).
		WithSAML(saml.Options{BaseURL: "https://hangar.example.com", StateKey: make([]byte, 32)})
	svc, _ := newNode(t, ae, settings.Options{Keyring: testKeyring(t), ApplyAuth: runtime.Apply, ApplySAML: runtime.ApplySAML})
	routes := httpapi.Routes(ae.Svc, httpapi.Options{SAMLSource: runtime.SAMLProvider})
	samlOn := func() bool {
		t.Helper()
		rr := httptest.NewRecorder()
		routes.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/auth/providers", nil))
		var out struct {
			SAML struct {
				Enabled bool `json:"enabled"`
			} `json:"saml"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.SAML.Enabled
	}

	got, err := svc.GetSAML(admin)
	if err != nil || got.Enabled || got.ACSURL != "https://hangar.example.com/api/v1/auth/saml/acs" ||
		got.SPEntityID != "https://hangar.example.com/api/v1/auth/saml/metadata" || got.GroupsAttribute == "" {
		t.Fatalf("defaults = %+v %v", got, err)
	}
	// Enabled without metadata, a plain-http metadata URL and a role that
	// does not exist are refused at their fields.
	in := settings.SAMLSettings{Enabled: true, Mapping: settings.Mapping{DefaultRoles: []string{"Nope"}}}
	if fe := fieldErrors(t, func() error { _, err := svc.PutSAML(admin, in); return err }()); fe["idp_metadata_url"] == "" || fe["default_roles"] == "" {
		t.Fatalf("field errors = %v", fe)
	}
	in = settings.SAMLSettings{Enabled: true, IDPMetadataURL: "http://idp.example.com/metadata"}
	if fe := fieldErrors(t, func() error { _, err := svc.PutSAML(admin, in); return err }()); fe["idp_metadata_url"] == "" {
		t.Fatalf("field errors = %v", fe)
	}
	if samlOn() {
		t.Fatal("SAML on after refused saves")
	}

	idp := samltest.New(t, "idp.example.com")
	in = settings.SAMLSettings{Enabled: true, DisplayName: "Okta", IDPMetadataXML: idp.Metadata(), Preset: "okta",
		Mapping: settings.Mapping{GroupRoles: []settings.GroupRole{{Group: "devops", Roles: []string{"Publisher"}}}, DefaultRoles: []string{"Reader"}, AutoCreate: true}}
	got, err = svc.PutSAML(admin, in)
	if err != nil || !got.Enabled || got.DisplayName != "Okta" || got.Preset != "okta" || got.Source != settings.SourceDatabase {
		t.Fatalf("saved = %+v %v", got, err)
	}
	if !samlOn() || !ae.Svc.SAML().Enabled || runtime.SAMLProvider() == nil {
		t.Fatal("SAML not in effect after the save")
	}
	first := runtime.SAMLProvider()
	if err := svc.Reload(context.Background()); err != nil || runtime.SAMLProvider() != first {
		t.Fatalf("reload replaced the provider: %v", err)
	}
	// A reader may not change it.
	if _, err := svc.PutSAML(newEnvReader(t, ae), in); err == nil {
		t.Fatal("a reader changed the SAML settings")
	}
	in.Enabled = false
	if _, err := svc.PutSAML(admin, in); err != nil || samlOn() || runtime.SAMLProvider() != nil {
		t.Fatalf("still on after disabling: %v", err)
	}
}

func newEnvReader(t *testing.T, ae *authtest.Env) context.Context {
	t.Helper()
	pw := "correct horse battery 42"
	if _, err := ae.Svc.CreateUser(ae.Admin(t), auth.UserInput{Username: "reader", Kind: auth.KindUser, Password: &pw, Roles: []string{"Reader"}}); err != nil {
		t.Fatal(err)
	}
	return ae.As(t, "reader", pw)
}
