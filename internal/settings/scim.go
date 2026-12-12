package settings

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/ismoilovdevml/hangar/internal/auth"
	"github.com/ismoilovdevml/hangar/internal/core"
)

const keySCIM = "auth.scim"

// AuditSCIMUpdate is the audit action of PUT /identity-providers/scim.
const AuditSCIMUpdate = "settings.scim.update"

// SCIMSettings are the editable SCIM settings (schema SCIMSettings).
type SCIMSettings struct {
	Enabled bool `json:"enabled"`
	// SignIn is the sign-in the provisioned users use: saml, oidc or ldap.
	SignIn string `json:"sign_in"`
}

// SCIM is the SCIM settings as GET returns them, with the base URL to give
// the identity provider.
type SCIM struct {
	SCIMSettings
	BaseURL string `json:"base_url"`
	Meta
}

// GetSCIM returns the stored SCIM settings, else the defaults.
func (s *Service) GetSCIM(ctx context.Context) (*SCIM, error) {
	if err := s.authorize(ctx, core.ActionRead, AuditRead, "settings:scim"); err != nil {
		return nil, err
	}
	var doc SCIMSettings
	meta, _, err := s.loadDoc(ctx, s.pool, keySCIM, &doc, false)
	if err != nil {
		return nil, err
	}
	c := auth.SCIMConfig{Enabled: doc.Enabled, Source: doc.SignIn}.WithDefaults()
	return &SCIM{SCIMSettings: SCIMSettings{Enabled: c.Enabled, SignIn: c.Source},
		BaseURL: strings.TrimSuffix(s.opts.BaseURL, "/") + "/api/v1/scim/v2", Meta: meta}, nil
}

// PutSCIM validates, stores and applies the SCIM settings.
func (s *Service) PutSCIM(ctx context.Context, in SCIMSettings) (*SCIM, error) {
	if err := s.authorize(ctx, core.ActionAdmin, AuditSCIMUpdate, "settings:scim"); err != nil {
		return nil, err
	}
	in.SignIn = strings.TrimSpace(in.SignIn)
	c := auth.SCIMConfig{Enabled: in.Enabled, Source: in.SignIn}.WithDefaults()
	fe := FieldErrors{}
	s.problems(fe, c.Problems())
	if err := fe.err(); err != nil {
		return nil, err
	}
	doc := SCIMSettings{Enabled: c.Enabled, SignIn: c.Source}
	var changed []string
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var old SCIMSettings
		if _, _, err := s.loadDoc(ctx, tx, keySCIM, &old, true); err != nil {
			return err
		}
		changed = diffFields(old, doc, false, "")
		return saveDoc(ctx, tx, keySCIM, doc, core.PrincipalFrom(ctx).Name)
	})
	if err != nil {
		return nil, err
	}
	s.record(ctx, core.AuditEvent{Action: AuditSCIMUpdate, Target: "settings:scim", Details: map[string]any{"changed": changed, "enabled": doc.Enabled}})
	if err := s.changed(ctx, keySCIM); err != nil {
		return nil, fmt.Errorf("saved, but not applied: %w", err)
	}
	return s.GetSCIM(ctx)
}

func (s *Service) effectiveSCIM(ctx context.Context) (auth.SCIMConfig, error) {
	var doc SCIMSettings
	if _, found, err := s.loadDoc(ctx, s.pool, keySCIM, &doc, false); err != nil || !found {
		return auth.SCIMConfig{}, err
	}
	return auth.SCIMConfig{Enabled: doc.Enabled, Source: doc.SignIn}, nil
}
