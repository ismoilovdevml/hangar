// Package samltest is a SAML identity provider for tests: it answers
// AuthnRequests with signed responses (crewjam/saml's IdentityProvider).
package samltest

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/xml"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	crewsaml "github.com/crewjam/saml"
)

// Attribute names the IdP sends (crewjam/saml's defaults).
const (
	EmailAttribute  = "urn:oid:0.9.2342.19200300.100.1.3"
	NameAttribute   = "urn:oid:2.5.4.3"
	GroupsAttribute = "urn:oid:1.3.6.1.4.1.5923.1.1.1.1"
)

// IDP is an identity provider at https://<host>.
type IDP struct {
	t   testing.TB
	idp *crewsaml.IdentityProvider
	// SP is the registered service provider's metadata (Register).
	SP *crewsaml.EntityDescriptor
}

// New returns an IDP with a fresh RSA key and self-signed certificate.
func New(t testing.TB, host string) *IDP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	i := &IDP{t: t}
	i.idp = &crewsaml.IdentityProvider{Key: key, Signer: key, Certificate: cert,
		MetadataURL:             url.URL{Scheme: "https", Host: host, Path: "/metadata"},
		SSOURL:                  url.URL{Scheme: "https", Host: host, Path: "/sso"},
		ServiceProviderProvider: i}
	return i
}

// GetServiceProvider implements crewsaml.ServiceProviderProvider.
func (i *IDP) GetServiceProvider(_ *http.Request, id string) (*crewsaml.EntityDescriptor, error) {
	if i.SP == nil || i.SP.EntityID != id {
		return nil, os.ErrNotExist
	}
	return i.SP, nil
}

// Metadata is the IdP's metadata document.
func (i *IDP) Metadata() string {
	b, err := xml.Marshal(i.idp.Metadata())
	if err != nil {
		i.t.Fatal(err)
	}
	return string(b)
}

// Register trusts a service provider by its metadata document.
func (i *IDP) Register(spMetadata []byte) {
	var ed crewsaml.EntityDescriptor
	if err := xml.Unmarshal(spMetadata, &ed); err != nil {
		i.t.Fatal(err)
	}
	i.SP = &ed
}

// User is a session at the IdP.
func User(name string, groups ...string) *crewsaml.Session {
	now := time.Now()
	return &crewsaml.Session{ID: "s-" + name, CreateTime: now, ExpireTime: now.Add(time.Hour), Index: "1",
		NameID: name, NameIDFormat: string(crewsaml.UnspecifiedNameIDFormat), UserName: name, UserEmail: name + "@acme.example", UserCommonName: strings.ToUpper(name), Groups: groups}
}

// Respond answers the AuthnRequest of authURL (the redirect to /sso) for
// user: the ACS URL and the form fields the browser posts there.
func (i *IDP) Respond(authURL string, user *crewsaml.Session) (acs string, form url.Values) {
	i.t.Helper()
	req, err := crewsaml.NewIdpAuthnRequest(i.idp, httptest.NewRequestWithContext(context.Background(), http.MethodGet, authURL, nil))
	if err != nil {
		i.t.Fatal(err)
	}
	if err := req.Validate(); err != nil {
		i.t.Fatalf("validate the AuthnRequest: %v", err)
	}
	if err := (crewsaml.DefaultAssertionMaker{}).MakeAssertion(req, user); err != nil {
		i.t.Fatal(err)
	}
	f, err := req.PostBinding()
	if err != nil {
		i.t.Fatal(err)
	}
	return f.URL, url.Values{"SAMLResponse": {f.SAMLResponse}, "RelayState": {f.RelayState}}
}
