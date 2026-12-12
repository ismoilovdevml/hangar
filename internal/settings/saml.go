package settings

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/ismoilovdevml/hangar/internal/auth"
	"github.com/ismoilovdevml/hangar/internal/core"
)

const keySAML = "auth.saml"

// AuditSAMLUpdate is the audit action of PUT /identity-providers/saml.
const AuditSAMLUpdate = "settings.saml.update"

// SAMLSettings are the editable SAML settings (schema SAMLSettings).
type SAMLSettings struct {
	Enabled           bool   `json:"enabled"`
	DisplayName       string `json:"display_name"`
	IDPMetadataURL    string `json:"idp_metadata_url"`
	IDPMetadataXML    string `json:"idp_metadata_xml"`
	EntityID          string `json:"entity_id"`
	UsernameAttribute string `json:"username_attribute"`
	EmailAttribute    string `json:"email_attribute"`
	NameAttribute     string `json:"name_attribute"`
	GroupsAttribute   string `json:"groups_attribute"`
	// Preset is like OIDCSettings.Preset ("entra-id", "okta", ...).
	Preset string `json:"preset"`
	Mapping
}

// SAML is the SAML provider as GET returns it (schema SAMLProviderSettings):
// the settings and the service provider URLs to register at the identity
// provider.
type SAML struct {
	SAMLSettings
	// SPEntityID is the entity ID in effect (entity_id, or MetadataURL).
	SPEntityID  string `json:"sp_entity_id"`
	ACSURL      string `json:"acs_url"`
	MetadataURL string `json:"metadata_url"`
	Meta
}

func (o SAMLSettings) config() auth.SAMLConfig {
	c := auth.SAMLConfig{Enabled: o.Enabled, DisplayName: o.DisplayName, IDPMetadataURL: o.IDPMetadataURL, IDPMetadataXML: o.IDPMetadataXML,
		EntityID: o.EntityID, UsernameAttribute: o.UsernameAttribute, EmailAttribute: o.EmailAttribute, NameAttribute: o.NameAttribute,
		GroupsAttribute: o.GroupsAttribute}
	c.GroupRoles, c.DefaultRoles, c.AllowedGroups, c.AutoCreate = o.roleMapping()
	return c
}

func samlSettingsFrom(c auth.SAMLConfig) SAMLSettings {
	c = c.WithDefaults()
	return SAMLSettings{Enabled: c.Enabled, DisplayName: c.DisplayName, IDPMetadataURL: c.IDPMetadataURL, IDPMetadataXML: c.IDPMetadataXML,
		EntityID: c.EntityID, UsernameAttribute: c.UsernameAttribute, EmailAttribute: c.EmailAttribute, NameAttribute: c.NameAttribute,
		GroupsAttribute: c.GroupsAttribute, Mapping: mappingFrom(c.Mapping())}
}

func (o *SAMLSettings) normalize() {
	o.Preset = strings.TrimSpace(o.Preset)
	for _, p := range []*string{&o.DisplayName, &o.IDPMetadataURL, &o.EntityID, &o.UsernameAttribute, &o.EmailAttribute, &o.NameAttribute, &o.GroupsAttribute} {
		*p = strings.TrimSpace(*p)
	}
	o.IDPMetadataXML = strings.TrimSpace(o.IDPMetadataXML)
	o.Mapping.normalize()
}

func (s *Service) samlURLs(entityID string) (sp, acs, metadata string) {
	base := strings.TrimSuffix(s.opts.BaseURL, "/") + "/api/v1/auth/saml"
	metadata, acs = base+"/metadata", base+"/acs"
	sp = entityID
	if sp == "" {
		sp = metadata
	}
	return sp, acs, metadata
}

// GetSAML returns the stored SAML settings, else the defaults.
func (s *Service) GetSAML(ctx context.Context) (*SAML, error) {
	if err := s.authorize(ctx, core.ActionRead, AuditRead, "settings:saml"); err != nil {
		return nil, err
	}
	var doc SAMLSettings
	meta, found, err := s.loadDoc(ctx, s.pool, keySAML, &doc, false)
	if err != nil {
		return nil, err
	}
	set := samlSettingsFrom(doc.config())
	set.Preset = doc.Preset
	if !found {
		set = samlSettingsFrom(auth.SAMLConfig{})
	}
	out := &SAML{SAMLSettings: set, Meta: meta}
	out.SPEntityID, out.ACSURL, out.MetadataURL = s.samlURLs(set.EntityID)
	return out, nil
}

// PutSAML validates and stores the SAML settings and puts them into effect.
func (s *Service) PutSAML(ctx context.Context, in SAMLSettings) (*SAML, error) {
	if err := s.authorize(ctx, core.ActionAdmin, AuditSAMLUpdate, "settings:saml"); err != nil {
		return nil, err
	}
	in.normalize()
	var changed []string
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var old SAMLSettings
		if _, _, err := s.loadDoc(ctx, tx, keySAML, &old, true); err != nil {
			return err
		}
		fe := FieldErrors{}
		cfg := in.config()
		s.problems(fe, cfg.WithDefaults().Problems())
		checkPreset(fe, in.Preset)
		if err := s.checkMapping(ctx, fe, auth.SourceSAML, in.Mapping, in.Enabled, AuditSAMLUpdate, "settings:saml"); err != nil {
			return err
		}
		if err := fe.err(); err != nil {
			return err
		}
		doc := samlSettingsFrom(cfg)
		doc.Preset = in.Preset
		changed = diffFields(old, doc, false, "")
		return saveDoc(ctx, tx, keySAML, doc, core.PrincipalFrom(ctx).Name)
	})
	if err != nil {
		return nil, err
	}
	s.record(ctx, core.AuditEvent{Action: AuditSAMLUpdate, Target: "settings:saml",
		Details: map[string]any{"changed": changed, "enabled": in.Enabled}})
	if err := s.changed(ctx, keySAML); err != nil {
		return nil, fmt.Errorf("saved, but not applied: %w", err)
	}
	return s.GetSAML(ctx)
}

// effectiveSAML returns the stored SAML settings to apply.
func (s *Service) effectiveSAML(ctx context.Context) (auth.SAMLConfig, error) {
	var doc SAMLSettings
	if _, found, err := s.loadDoc(ctx, s.pool, keySAML, &doc, false); err != nil || !found {
		return auth.SAMLConfig{}, err
	}
	return doc.config(), nil
}
