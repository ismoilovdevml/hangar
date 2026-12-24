package main

import (
	"context"
	"fmt"
	"time"

	"github.com/ismoilovdevml/hangar/internal/api"
	"github.com/ismoilovdevml/hangar/internal/auth"
	"github.com/ismoilovdevml/hangar/internal/scanning/osvdb"
)

// signInSettings are the sign-in settings in effect (*auth.Service): those
// of hangar.yaml and those changed at run time.
type signInSettings interface {
	External() (auth.OIDCConfig, auth.LDAPConfig)
	SAML() auth.SAMLConfig
	SCIM() auth.SCIMConfig
	Kerberos() bool
	Config() auth.Config
}

// osvDatasets lists the imported offline OSV exports (*osvdb.Store).
type osvDatasets interface {
	Datasets(ctx context.Context) ([]osvdb.Dataset, error)
}

// posture reports, for GET /security/posture, the sign-in methods in effect
// with the local password rules, and where the scanner reads advisories
// (offline: from the imported datasets).
func posture(signIn signInSettings, datasets osvDatasets, offline bool) func(ctx context.Context) (*api.PostureSettings, error) {
	return func(ctx context.Context) (*api.PostureSettings, error) {
		oidc, ldap := signIn.External()
		cfg := signIn.Config()
		out := &api.PostureSettings{
			SignIn: api.PostureSignIn{
				Local: true, OIDC: oidc.Enabled, LDAP: ldap.Enabled, SAML: signIn.SAML().Enabled,
				Kerberos: signIn.Kerberos(), SCIM: signIn.SCIM().Enabled,
				PasswordMinLength: cfg.Password.MinLength, GuessableRefused: !cfg.Password.AllowWeak,
				LockoutAttempts: max(cfg.Lockout.MaxAttempts, 0),
			},
			Advisories: api.PostureAdvisories{Source: "api"},
		}
		if offline {
			out.Advisories.Source = "offline"
		}
		ds, err := datasets.Datasets(ctx)
		if err != nil {
			return nil, fmt.Errorf("offline advisory datasets: %w", err)
		}
		out.Advisories.Datasets = len(ds)
		for _, d := range ds {
			if at := d.ImportedAt.UTC().Truncate(time.Second); out.Advisories.NewestImportAt == nil || at.After(*out.Advisories.NewestImportAt) {
				out.Advisories.NewestImportAt = &at
			}
		}
		return out, nil
	}
}
