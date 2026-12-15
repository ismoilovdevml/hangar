package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/jcmturner/gokrb5/v8/keytab"
	"github.com/jcmturner/gokrb5/v8/service"
	"github.com/jcmturner/gokrb5/v8/spnego"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// SourceKerberos is the principal source of a Kerberos (SPNEGO) sign-in.
const SourceKerberos = "kerberos"

// MethodKerberos is the audit method of a Kerberos sign-in.
const MethodKerberos = "kerberos"

// KerberosConfig turns on Kerberos (SPNEGO, "Negotiate") sign-in: browsers
// on domain-joined machines sign in without a password, and clients send
// "Authorization: Negotiate" (curl --negotiate). It signs in existing users
// only: the client principal's name, without its realm, is the username.
type KerberosConfig struct {
	Enabled bool `yaml:"enabled"`
	// Keytab is the keytab file of Hangar's service principal
	// (HTTP/<host>@REALM), such as ktpass or kadmin export.
	Keytab string `yaml:"keytab"`
	// ServicePrincipal picks the keytab entry ("HTTP/hangar.example.com");
	// empty uses the ticket's service name.
	ServicePrincipal string `yaml:"service_principal"`
	// Realms are the client realms accepted (CORP.EXAMPLE.COM); empty
	// accepts any realm the keytab's key is trusted by.
	Realms []string `yaml:"realms"`
	// Sources are the user sources Kerberos may sign in (default: ldap), so a
	// directory account cannot take over a local one of the same name.
	Sources []string `yaml:"sources"`
	// MaxClockSkew between Hangar and the KDC (default 5m).
	MaxClockSkew time.Duration `yaml:"max_clock_skew"`
}

// kerberos verifies SPNEGO tokens with Hangar's keytab.
type kerberos struct {
	cfg      KerberosConfig
	settings *service.Settings
}

func newKerberos(cfg KerberosConfig) (*kerberos, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	if cfg.Keytab == "" {
		return nil, errors.New("auth.kerberos.keytab: the keytab file of Hangar's HTTP service principal")
	}
	b, err := os.ReadFile(cfg.Keytab)
	if err != nil {
		return nil, fmt.Errorf("auth.kerberos.keytab: %w", err)
	}
	kt := keytab.New()
	if err := kt.Unmarshal(b); err != nil {
		return nil, fmt.Errorf("auth.kerberos.keytab: not a keytab: %w", err)
	}
	return newKerberosWith(cfg, kt), nil
}

func newKerberosWith(cfg KerberosConfig, kt *keytab.Keytab) *kerberos {
	if len(cfg.Sources) == 0 {
		cfg.Sources = []string{SourceLDAP}
	}
	if cfg.MaxClockSkew <= 0 {
		cfg.MaxClockSkew = 5 * time.Minute
	}
	opts := []func(*service.Settings){service.MaxClockSkew(cfg.MaxClockSkew), service.DecodePAC(false)}
	if cfg.ServicePrincipal != "" {
		opts = append(opts, service.KeytabPrincipal(cfg.ServicePrincipal))
	}
	return &kerberos{cfg: cfg, settings: service.NewSettings(kt, opts...)}
}

// errNegotiate is a refused Negotiate token.
var errNegotiate = fmt.Errorf("kerberos: the Negotiate token was not accepted: %w", core.ErrUnauthenticated)

// verify checks a Negotiate token (SPNEGO, or a bare Kerberos AP-REQ) and
// returns the client's name and realm, and the replay key of the AP-REQ: a
// digest of its encrypted authenticator, which is the same however the
// token wraps it and cannot be changed without failing verification.
func (k *kerberos) verify(token string) (string, string, string, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(token))
	if err != nil {
		return "", "", "", errNegotiate
	}
	var mech []byte
	var st spnego.SPNEGOToken
	if st.Unmarshal(raw) == nil && st.Init {
		mech = st.NegTokenInit.MechTokenBytes
	} else {
		mech = raw
	}
	var k5 spnego.KRB5Token
	if err := k5.Unmarshal(mech); err != nil || !k5.IsAPReq() {
		return "", "", "", errNegotiate
	}
	ok, creds, err := service.VerifyAPREQ(&k5.APReq, k.settings)
	if err != nil || !ok || creds == nil {
		return "", "", "", errNegotiate
	}
	realm := creds.Domain()
	if len(k.cfg.Realms) > 0 && !slices.ContainsFunc(k.cfg.Realms, func(r string) bool { return strings.EqualFold(r, realm) }) {
		return "", "", "", fmt.Errorf("kerberos: realm %s is not accepted: %w", realm, core.ErrUnauthenticated)
	}
	sum := sha256.Sum256(k5.APReq.EncryptedAuthenticator.Cipher)
	return creds.UserName(), realm, hex.EncodeToString(sum[:]), nil
}

// Kerberos reports whether Kerberos sign-in is on.
func (s *Service) Kerberos() bool { return s.krb != nil }

// RecordKerberosLogin audits an interactive sign-in of p, which a
// Negotiate token authenticated (the web UI's "Sign in with Kerberos").
func (s *Service) RecordKerberosLogin(ctx context.Context, p *core.Principal) {
	s.record(core.WithPrincipal(ctx, p), core.AuditEvent{
		Action: AuditLogin, Target: "user:" + p.Name, Details: map[string]any{"method": MethodKerberos},
	})
}

// authenticateKerberos signs in the user a Negotiate token names.
func (s *Service) authenticateKerberos(ctx context.Context, token string) (*core.Principal, error) {
	if s.krb == nil {
		return nil, fmt.Errorf("kerberos sign-in is not enabled: %w", core.ErrUnauthenticated)
	}
	name, realm, replayKey, err := s.krb.verify(token)
	if err != nil {
		s.RecordLoginFailure(ctx, "", MethodKerberos, "invalid_token")
		return nil, err
	}
	// gokrb5 refuses a replayed token on the node that saw it; this refuses
	// it on every node, for as long as its timestamp would be accepted.
	if err := s.ClaimOnce(ctx, ReplayKerberos, replayKey, 2*s.krb.cfg.MaxClockSkew); err != nil {
		s.RecordLoginFailure(ctx, "", MethodKerberos, "replayed_token")
		return nil, fmt.Errorf("kerberos: %w: %w", err, core.ErrUnauthenticated)
	}
	username := strings.ToLower(name)
	u, err := s.userByName(ctx, s.pool, username)
	if err == nil && !slices.Contains(s.krb.cfg.Sources, u.Source) {
		err = fmt.Errorf("user %q signs in with %s, not Kerberos: %w", username, u.Source, core.ErrNotFound)
	}
	if err == nil && u.Disabled {
		err = fmt.Errorf("user %q is disabled: %w", username, core.ErrNotFound)
	}
	if err != nil {
		s.RecordLoginFailure(ctx, username, MethodKerberos, "unknown_user")
		return nil, fmt.Errorf("kerberos: %s@%s has no Hangar account that may sign in with Kerberos: %w", name, realm, core.ErrUnauthenticated)
	}
	p := u.principal(SourceKerberos)
	p.PasswordChangeRequired = false
	return p, nil
}

// Issuers of one-time identifiers outside OIDC token exchange.
const (
	ReplayKerberos = "hangar:kerberos"
	ReplaySAML     = "hangar:saml"
)

// ErrReplayed refuses a sign-in token or response used before, on any node.
var ErrReplayed = errors.New("this sign-in was already used")

// ClaimOnce records id of issuer as used for ttl, cluster-wide, and fails
// with ErrReplayed if it was used before. The database's clock decides, so
// nodes agree. Expired records are purged with the exchanged OIDC IDs.
func (s *Service) ClaimOnce(ctx context.Context, issuer, id string, ttl time.Duration) error {
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO oidc_exchanged_ids (issuer, jti, expires_at) VALUES ($1, $2, now() + make_interval(secs => $3))
		ON CONFLICT (issuer, jti) DO UPDATE SET expires_at = EXCLUDED.expires_at
		WHERE oidc_exchanged_ids.expires_at < now()`, issuer, id, ttl.Seconds())
	if err != nil {
		return dbErr(err, "record a used sign-in")
	}
	if tag.RowsAffected() == 0 {
		return ErrReplayed
	}
	return nil
}
