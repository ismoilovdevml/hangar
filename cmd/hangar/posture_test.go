package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/auth"
	"github.com/ismoilovdevml/hangar/internal/scanning/osvdb"
)

type fakeSignIn struct {
	oidc, ldap, saml, scim, krb bool
	cfg                         auth.Config
}

func (f fakeSignIn) External() (auth.OIDCConfig, auth.LDAPConfig) {
	return auth.OIDCConfig{Enabled: f.oidc}, auth.LDAPConfig{Enabled: f.ldap}
}
func (f fakeSignIn) SAML() auth.SAMLConfig { return auth.SAMLConfig{Enabled: f.saml} }
func (f fakeSignIn) SCIM() auth.SCIMConfig { return auth.SCIMConfig{Enabled: f.scim} }
func (f fakeSignIn) Kerberos() bool        { return f.krb }
func (f fakeSignIn) Config() auth.Config   { return f.cfg }

type fakeDatasets struct {
	ds  []osvdb.Dataset
	err error
}

func (f fakeDatasets) Datasets(context.Context) ([]osvdb.Dataset, error) { return f.ds, f.err }

func TestPosture(t *testing.T) {
	ctx := context.Background()
	got, err := posture(fakeSignIn{cfg: auth.DefaultConfig()}, fakeDatasets{}, false)(ctx)
	if err != nil {
		t.Fatal(err)
	}
	in := got.SignIn
	if !in.Local || in.OIDC || in.LDAP || in.SAML || in.Kerberos || in.SCIM || in.PasswordMinLength != 12 || !in.GuessableRefused || in.LockoutAttempts != 5 {
		t.Errorf("defaults: sign-in = %+v", in)
	}
	if got.Advisories.Source != "api" || got.Advisories.Datasets != 0 || got.Advisories.NewestImportAt != nil {
		t.Errorf("defaults: advisories = %+v", got.Advisories)
	}

	cfg := auth.DefaultConfig()
	cfg.Lockout.MaxAttempts = -1 // off
	cfg.Password.AllowWeak = true
	older, newer := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC), time.Date(2026, 12, 20, 9, 30, 0, 700, time.UTC)
	got, err = posture(fakeSignIn{oidc: true, ldap: true, saml: true, scim: true, krb: true, cfg: cfg},
		fakeDatasets{ds: []osvdb.Dataset{{Name: "npm", ImportedAt: newer}, {Name: "PyPI", ImportedAt: older}}}, true)(ctx)
	if err != nil {
		t.Fatal(err)
	}
	in = got.SignIn
	if !in.OIDC || !in.LDAP || !in.SAML || !in.Kerberos || !in.SCIM || in.GuessableRefused || in.LockoutAttempts != 0 {
		t.Errorf("all on: sign-in = %+v", in)
	}
	a := got.Advisories
	if a.Source != "offline" || a.Datasets != 2 || a.NewestImportAt == nil || !a.NewestImportAt.Equal(newer.Truncate(time.Second)) {
		t.Errorf("offline: advisories = %+v", a)
	}

	if _, err := posture(fakeSignIn{}, fakeDatasets{err: errors.New("boom")}, true)(ctx); err == nil {
		t.Error("dataset error not returned")
	}
}
