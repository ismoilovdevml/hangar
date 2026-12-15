// Package saml is SAML 2.0 single sign-on: Hangar as a service provider
// of an identity provider such as Okta, Microsoft Entra ID, ADFS, Keycloak
// or Google Workspace.
//
// The flow is SP-initiated web browser SSO: /auth/saml/start sends the
// browser to the provider with an AuthnRequest (HTTP-Redirect binding) and
// a state cookie sealed with a key derived from security.secret_key, which
// holds the request ID; the provider posts the signed response to
// /auth/saml/acs (HTTP-POST binding), where the response must answer that
// request ID, carry a signature by a certificate of the provider's
// metadata, be addressed to Hangar and be inside its validity window.
// Unsolicited (IdP-initiated) responses are refused. Signature and XML
// checks are crewjam/saml's.
package saml

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	crewsaml "github.com/crewjam/saml"
	"github.com/crewjam/saml/samlsp"

	"github.com/ismoilovdevml/hangar/internal/auth"
	"github.com/ismoilovdevml/hangar/internal/auth/oidc"
)

// Paths under /api/v1.
const (
	StartPath    = "/auth/saml/start"
	ACSPath      = "/auth/saml/acs"
	MetadataPath = "/auth/saml/metadata"
)

const (
	// CookieName is the state cookie.
	CookieName = "hangar_saml_state"
	// StateTTL is how long a started sign-in may take.
	StateTTL = 10 * time.Minute
	// metadataTTL is how long fetched provider metadata is used before it
	// is read again.
	metadataTTL = 24 * time.Hour
	// retryInterval spaces failed metadata fetches.
	retryInterval = 15 * time.Second
	maxMetadata   = 1 << 20
	cookieAAD     = "hangar saml state cookie v1"
)

// Error codes, the error query parameter of the login page (as OIDC's).
const (
	CodeUnavailable = oidc.CodeUnavailable
	CodeState       = oidc.CodeState
	CodeFailed      = oidc.CodeFailed
)

// Error is a failed sign-in: Code for the login page, Reason for the logs
// and the audit trail.
type Error struct {
	Code   string
	Reason string
	Err    error
}

func (e *Error) Error() string {
	if e.Err != nil {
		return e.Reason + ": " + e.Err.Error()
	}
	return e.Reason
}

func (e *Error) Unwrap() error { return e.Err }

func fail(code, reason string, err error) *Error { return &Error{Code: code, Reason: reason, Err: err} }

// Options are the collaborators of a Provider.
type Options struct {
	// BaseURL is server.base_url: the service provider's URLs are under
	// BaseURL + /api/v1.
	BaseURL string
	// StateKey seals the state cookie; 32 bytes, the same on every node.
	// Nil: a random per-process key (single node only).
	StateKey []byte
	// HTTPClient fetches the provider's metadata (the SSRF-guarded client
	// of the server); nil uses a client with a 10s timeout.
	HTTPClient *http.Client
	Logger     *slog.Logger
	// Now overrides the clock (tests).
	Now func() time.Time
}

// DeriveStateKey derives the state cookie key from security.secret_key.
func DeriveStateKey(secret []byte) ([]byte, error) {
	return hkdf.Key(sha256.New, secret, nil, "hangar saml state v1", 32)
}

// Provider is a configured SAML identity provider.
type Provider struct {
	cfg    auth.SAMLConfig
	opts   Options
	aead   cipher.AEAD
	client *http.Client
	log    *slog.Logger
	now    func() time.Time

	mu      sync.Mutex
	sp      *crewsaml.ServiceProvider
	loaded  time.Time
	lastErr error
	lastTry time.Time
}

// New returns a provider for cfg (defaults applied). It reads no metadata
// yet; see Warm.
func New(cfg auth.SAMLConfig, opts Options) (*Provider, error) {
	if opts.BaseURL == "" {
		return nil, errors.New("saml: server.base_url is required")
	}
	key := opts.StateKey
	if key == nil {
		key = make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("saml: state key: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	p := &Provider{cfg: cfg.WithDefaults(), opts: opts, aead: aead, client: opts.HTTPClient, log: opts.Logger, now: opts.Now}
	if p.client == nil {
		p.client = &http.Client{Timeout: 10 * time.Second}
	}
	if p.log == nil {
		p.log = slog.Default()
	}
	if p.now == nil {
		p.now = time.Now
	}
	return p, nil
}

// Config is the configuration the provider was built from.
func (p *Provider) Config() auth.SAMLConfig { return p.cfg }

// DisplayName labels the sign-in button.
func (p *Provider) DisplayName() string { return p.cfg.DisplayName }

// Warm reads the provider's metadata so the first sign-in does not wait.
func (p *Provider) Warm(ctx context.Context) {
	if _, err := p.serviceProvider(ctx); err != nil {
		p.log.WarnContext(ctx, "saml: identity provider metadata unavailable", "error", err)
	}
}

// Status reports whether the provider's metadata was read, and the last error.
func (p *Provider) Status() (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sp != nil, p.lastErr
}

func (p *Provider) baseURL(path string) url.URL {
	u, _ := url.Parse(strings.TrimSuffix(p.opts.BaseURL, "/") + "/api/v1" + path)
	return *u
}

// EntityID is Hangar's entity ID at the provider.
func (p *Provider) EntityID() string {
	if p.cfg.EntityID != "" {
		return p.cfg.EntityID
	}
	u := p.baseURL(MetadataPath)
	return u.String()
}

// serviceProvider returns the service provider with the identity
// provider's metadata, reading it when absent or older than metadataTTL.
func (p *Provider) serviceProvider(ctx context.Context) (*crewsaml.ServiceProvider, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	if p.sp != nil && (p.cfg.IDPMetadataXML != "" || now.Sub(p.loaded) < metadataTTL) {
		return p.sp, nil
	}
	if p.lastErr != nil && now.Sub(p.lastTry) < retryInterval {
		if p.sp != nil {
			return p.sp, nil // stale metadata beats none while the provider is down
		}
		return nil, p.lastErr
	}
	p.lastTry = now
	md, err := p.metadata(ctx)
	if err != nil {
		p.lastErr = err
		if p.sp != nil {
			return p.sp, nil
		}
		return nil, err
	}
	p.sp = &crewsaml.ServiceProvider{
		EntityID:    p.EntityID(),
		MetadataURL: p.baseURL(MetadataPath),
		AcsURL:      p.baseURL(ACSPath),
		IDPMetadata: md,
		// The response must answer a request this server made.
		AllowIDPInitiated: false,
		// No NameIDPolicy format: the provider sends the one its
		// application is set up with (username, email, UPN). crewjam asks
		// for transient by default, a new random name at every sign-in.
		AuthnNameIDFormat:                crewsaml.UnspecifiedNameIDFormat,
		AssertionConsumerServiceBindings: []string{crewsaml.HTTPPostBinding},
	}
	p.loaded, p.lastErr = now, nil
	return p.sp, nil
}

func (p *Provider) metadata(ctx context.Context) (*crewsaml.EntityDescriptor, error) {
	data := []byte(p.cfg.IDPMetadataXML)
	if strings.TrimSpace(p.cfg.IDPMetadataXML) == "" {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.cfg.IDPMetadataURL, nil)
		if err != nil {
			return nil, err
		}
		resp, err := p.client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("fetch metadata: %w", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("fetch metadata: %s answered %d", p.cfg.IDPMetadataURL, resp.StatusCode)
		}
		if data, err = io.ReadAll(io.LimitReader(resp.Body, maxMetadata+1)); err != nil {
			return nil, fmt.Errorf("fetch metadata: %w", err)
		}
		if len(data) > maxMetadata {
			return nil, errors.New("metadata is larger than 1 MiB")
		}
	}
	md, err := samlsp.ParseMetadata(data)
	if err != nil {
		return nil, fmt.Errorf("parse metadata: %w", err)
	}
	if len(md.IDPSSODescriptors) == 0 {
		return nil, errors.New("the metadata describes no identity provider (IDPSSODescriptor)")
	}
	return md, nil
}

// Metadata is the service provider's metadata document, for the provider.
func (p *Provider) Metadata(ctx context.Context) ([]byte, error) {
	sp, err := p.serviceProvider(ctx)
	if err != nil {
		// The document describes Hangar only; it can be served before the
		// provider's metadata is known.
		sp = &crewsaml.ServiceProvider{EntityID: p.EntityID(), MetadataURL: p.baseURL(MetadataPath), AcsURL: p.baseURL(ACSPath),
			AssertionConsumerServiceBindings: []string{crewsaml.HTTPPostBinding}}
	}
	b, err := xml.MarshalIndent(sp.Metadata(), "", "  ")
	if err != nil {
		return nil, err
	}
	return append([]byte(xml.Header), b...), nil
}

type state struct {
	RequestID string `json:"i"`
	Relay     string `json:"r"`
	Redirect  string `json:"d"`
	Expires   int64  `json:"e"`
}

// Begin starts a sign-in that returns to redirect (a same-origin path). It
// returns the provider URL to send the browser to and the state cookie.
func (p *Provider) Begin(ctx context.Context, redirect string) (authURL, cookie string, err error) {
	sp, err := p.serviceProvider(ctx)
	if err != nil {
		return "", "", fail(CodeUnavailable, "metadata", err)
	}
	sso := sp.GetSSOBindingLocation(crewsaml.HTTPRedirectBinding)
	if sso == "" {
		return "", "", fail(CodeUnavailable, "no_redirect_binding", errors.New("the provider offers no HTTP-Redirect single sign-on service"))
	}
	req, err := sp.MakeAuthenticationRequest(sso, crewsaml.HTTPRedirectBinding, crewsaml.HTTPPostBinding)
	if err != nil {
		return "", "", fail(CodeUnavailable, "authn_request", err)
	}
	relay, err := random()
	if err != nil {
		return "", "", err
	}
	st := state{RequestID: req.ID, Relay: relay, Redirect: oidc.SafeRedirect(redirect), Expires: p.now().Add(StateTTL).Unix()}
	if cookie, err = p.seal(st); err != nil {
		return "", "", err
	}
	u, err := req.Redirect(relay, sp)
	if err != nil {
		return "", "", fail(CodeUnavailable, "authn_request", err)
	}
	return u.String(), cookie, nil
}

// Result is a finished sign-in.
type Result struct {
	Identity *auth.ExternalIdentity
	// RequestID is the sign-in request the response answered: used once.
	RequestID string
	// Redirect is the same-origin path given to Begin.
	Redirect string
}

// Complete checks the response the provider posted to the ACS against the
// state cookie and maps the assertion to an identity.
func (p *Provider) Complete(ctx context.Context, r *http.Request, cookie string) (*Result, error) {
	st, err := p.open(cookie)
	if err != nil {
		return nil, fail(CodeState, "bad_state_cookie", err)
	}
	if p.now().Unix() > st.Expires {
		return nil, fail(CodeState, "expired_state", errors.New("the sign-in took longer than 10 minutes"))
	}
	if err := r.ParseForm(); err != nil {
		return nil, fail(CodeFailed, "bad_form", err)
	}
	if r.PostForm.Get("SAMLart") != "" {
		// Only the HTTP-POST binding is offered; an artifact would make
		// Hangar call out to resolve it.
		return nil, fail(CodeFailed, "artifact_binding", errors.New("the provider sent an artifact; set it to post the response (HTTP-POST binding)"))
	}
	if r.PostForm.Get("RelayState") != st.Relay {
		return nil, fail(CodeState, "relay_state_mismatch", errors.New("RelayState does not match the sign-in this browser started"))
	}
	sp, err := p.serviceProvider(ctx)
	if err != nil {
		return nil, fail(CodeUnavailable, "metadata", err)
	}
	a, err := sp.ParseResponse(r, []string{st.RequestID})
	if err != nil {
		reason := err
		var ire *crewsaml.InvalidResponseError
		if errors.As(err, &ire) && ire.PrivateErr != nil {
			reason = ire.PrivateErr
		}
		return nil, fail(CodeFailed, "invalid_response", reason)
	}
	attrs := map[string][]string{}
	for _, s := range a.AttributeStatements {
		for _, at := range s.Attributes {
			for _, v := range at.Values {
				if v.Value != "" {
					attrs[at.Name] = append(attrs[at.Name], v.Value)
				}
			}
		}
	}
	first := func(name string) string {
		if vs := attrs[name]; len(vs) > 0 {
			return vs[0]
		}
		return ""
	}
	var nameID, format string
	if a.Subject != nil && a.Subject.NameID != nil {
		nameID, format = a.Subject.NameID.Value, a.Subject.NameID.Format
	}
	if nameID == "" {
		return nil, fail(CodeFailed, "no_name_id", errors.New("the assertion has no NameID"))
	}
	if format == string(crewsaml.TransientNameIDFormat) {
		// A transient NameID changes at every sign-in: it can neither be
		// the username nor link the account.
		return nil, fail(CodeFailed, "transient_name_id", errors.New("the provider sent a transient NameID; set it to send the username, "+
			"email or a persistent identifier as NameID"))
	}
	username := nameID
	if p.cfg.UsernameAttribute != "" {
		username = first(p.cfg.UsernameAttribute)
	}
	return &Result{
		Identity: &auth.ExternalIdentity{
			Source:      auth.SourceSAML,
			Issuer:      a.Issuer.Value,
			Subject:     nameID,
			Username:    username,
			Email:       first(p.cfg.EmailAttribute),
			DisplayName: first(p.cfg.NameAttribute),
			Groups:      attrs[p.cfg.GroupsAttribute],
		},
		Redirect:  st.Redirect,
		RequestID: st.RequestID,
	}, nil
}

func (p *Provider) seal(st state) (string, error) {
	plain, err := json.Marshal(st)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, p.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(p.aead.Seal(nonce, nonce, plain, []byte(cookieAAD))), nil
}

func (p *Provider) open(cookie string) (state, error) {
	var st state
	if cookie == "" || len(cookie) > 4096 {
		return st, errors.New("missing state cookie")
	}
	b, err := base64.RawURLEncoding.DecodeString(cookie)
	ns := p.aead.NonceSize()
	if err != nil || len(b) < ns {
		return st, errors.New("malformed state cookie")
	}
	plain, err := p.aead.Open(nil, b[:ns], b[ns:], []byte(cookieAAD))
	if err != nil {
		return st, errors.New("state cookie was not issued by this server")
	}
	return st, json.Unmarshal(plain, &st)
}

func random() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
