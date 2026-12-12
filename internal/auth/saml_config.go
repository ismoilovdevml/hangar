package auth

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// SourceSAML and MethodSAML name SAML 2.0 single sign-on.
const (
	SourceSAML = "saml"
	MethodSAML = "saml" // SP-initiated web browser SSO, HTTP-POST response
)

// SAMLConfig is the SAML 2.0 identity provider (Okta, Microsoft Entra ID,
// ADFS, Keycloak, Google Workspace). Hangar is the service provider: its
// metadata is served at /api/v1/auth/saml/metadata, assertions are posted
// to /api/v1/auth/saml/acs.
type SAMLConfig struct {
	Enabled bool `yaml:"enabled" json:"enabled"`
	// DisplayName labels the "Continue with ..." button.
	DisplayName string `yaml:"display_name" json:"display_name"`
	// IDPMetadataURL is where the provider publishes its metadata; read
	// when the settings are applied and again when a sign-in finds it
	// stale. IDPMetadataXML, when set, is used instead.
	IDPMetadataURL string `yaml:"idp_metadata_url" json:"idp_metadata_url"`
	IDPMetadataXML string `yaml:"idp_metadata_xml" json:"idp_metadata_xml"`
	// EntityID is Hangar's entity ID at the provider; empty means the
	// metadata URL.
	EntityID string `yaml:"entity_id" json:"entity_id"`
	// Attributes read from the assertion, by Name. An empty
	// UsernameAttribute takes the NameID.
	UsernameAttribute string `yaml:"username_attribute" json:"username_attribute"`
	EmailAttribute    string `yaml:"email_attribute" json:"email_attribute"`
	NameAttribute     string `yaml:"name_attribute" json:"name_attribute"`
	GroupsAttribute   string `yaml:"groups_attribute" json:"groups_attribute"`

	// GroupRoles, DefaultRoles, AllowedGroups and AutoCreate: see RoleMapping.
	GroupRoles    map[string][]string `yaml:"group_roles" json:"group_roles"`
	DefaultRoles  []string            `yaml:"default_roles" json:"default_roles"`
	AllowedGroups []string            `yaml:"allowed_groups" json:"allowed_groups"`
	AutoCreate    bool                `yaml:"auto_create" json:"auto_create"`
}

// Default SAML attribute names: the claim URIs Microsoft Entra ID and ADFS
// send; Okta, Keycloak and Google are configured to send them or their own.
const (
	samlDefaultEmail  = "http://schemas.xmlsoap.org/ws/2005/05/identity/claims/emailaddress"
	samlDefaultName   = "http://schemas.xmlsoap.org/ws/2005/05/identity/claims/name"
	samlDefaultGroups = "http://schemas.microsoft.com/ws/2008/06/identity/claims/groups"
)

// WithDefaults fills empty settings with their defaults.
func (c SAMLConfig) WithDefaults() SAMLConfig {
	if c.DisplayName == "" {
		c.DisplayName = "SSO"
	}
	if c.EmailAttribute == "" {
		c.EmailAttribute = samlDefaultEmail
	}
	if c.NameAttribute == "" {
		c.NameAttribute = samlDefaultName
	}
	if c.GroupsAttribute == "" {
		c.GroupsAttribute = samlDefaultGroups
	}
	return c
}

// Mapping returns the role mapping of the SAML provider.
func (c SAMLConfig) Mapping() RoleMapping {
	return RoleMapping{GroupRoles: c.GroupRoles, DefaultRoles: c.DefaultRoles, AllowedGroups: c.AllowedGroups, AutoCreate: c.AutoCreate}
}

// Problems lists what is wrong with the settings (defaults applied).
func (c SAMLConfig) Problems() []FieldError {
	var out []FieldError
	add := func(field, msg string) { out = append(out, FieldError{field, msg}) }
	if c.IDPMetadataURL != "" {
		u, err := url.Parse(c.IDPMetadataURL)
		switch {
		case err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http"):
			add("idp_metadata_url", fmt.Sprintf("%q must be an absolute https:// URL", c.IDPMetadataURL))
		case u.Scheme == "http" && !isLoopbackHost(u.Hostname()):
			add("idp_metadata_url", fmt.Sprintf("%q must use https (http is accepted for localhost only)", c.IDPMetadataURL))
		}
	}
	if c.Enabled && c.IDPMetadataURL == "" && strings.TrimSpace(c.IDPMetadataXML) == "" {
		add("idp_metadata_url", "is required (or give idp_metadata_xml)")
	}
	if len(c.IDPMetadataXML) > 1<<20 {
		add("idp_metadata_xml", "is larger than 1 MiB")
	}
	if len(c.DisplayName) > 64 {
		add("display_name", "is longer than 64 characters")
	}
	if len(c.EntityID) > 1024 {
		add("entity_id", "is longer than 1024 characters")
	}
	return append(out, c.Mapping().Problems()...)
}

func (c SAMLConfig) validate() []error {
	if !c.Enabled {
		return nil
	}
	return prefixed("auth.saml", c.Problems())
}

// SetSAML replaces the SAML settings in effect, like SetExternal for OIDC
// and LDAP.
func (s *Service) SetSAML(ctx context.Context, c SAMLConfig) error {
	c = c.WithDefaults()
	if errs := c.validate(); len(errs) > 0 {
		return fmt.Errorf("auth: %w: %w", errors.Join(errs...), core.ErrInvalid)
	}
	s.extMu.Lock()
	defer s.extMu.Unlock()
	cur := s.ext.Load()
	next := &external{oidc: cur.oidc, ldap: cur.ldap, dir: cur.dir, saml: c, scim: cur.scim}
	if err := s.prepareExternal(ctx, next, false); err != nil {
		return err
	}
	s.ext.Store(next)
	return nil
}

// SAML returns the SAML settings in effect.
func (s *Service) SAML() SAMLConfig { return s.ext.Load().saml }
