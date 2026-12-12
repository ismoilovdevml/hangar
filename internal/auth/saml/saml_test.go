package saml_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/auth"
	"github.com/ismoilovdevml/hangar/internal/auth/saml"
	"github.com/ismoilovdevml/hangar/internal/auth/saml/samltest"
)

const base = "https://hangar.example.com"

func post(acs string, form url.Values) *http.Request {
	r := httptest.NewRequest(http.MethodPost, acs, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

func provider(t *testing.T, metadata string) *saml.Provider {
	t.Helper()
	p, err := saml.New(auth.SAMLConfig{Enabled: true, DisplayName: "Acme SSO", IDPMetadataXML: metadata,
		EmailAttribute: samltest.EmailAttribute, NameAttribute: samltest.NameAttribute, GroupsAttribute: samltest.GroupsAttribute},
		saml.Options{BaseURL: base, StateKey: make([]byte, 32)})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSignIn(t *testing.T) {
	ctx := context.Background()
	id := samltest.New(t, "idp.example")
	p := provider(t, id.Metadata())
	md, err := p.Metadata(ctx)
	if err != nil {
		t.Fatal(err)
	}
	id.Register(md)
	if id.SP.EntityID != base+"/api/v1/auth/saml/metadata" {
		t.Fatalf("entity ID %q", id.SP.EntityID)
	}

	authURL, cookie, err := p.Begin(ctx, "/repositories?x=1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(authURL, "https://idp.example/sso?SAMLRequest=") {
		t.Fatalf("auth URL %s", authURL)
	}
	acs, form := id.Respond(authURL, samltest.User("alice", "devops", "staff"))
	if acs != base+"/api/v1/auth/saml/acs" {
		t.Fatalf("ACS %s", acs)
	}
	res, err := p.Complete(ctx, post(acs, form), cookie)
	if err != nil {
		t.Fatal(err)
	}
	got := res.Identity
	if got.Source != auth.SourceSAML || got.Username != "alice" || got.Subject != "alice" || got.Email != "alice@acme.example" ||
		got.DisplayName != "ALICE" || !slices.Equal(got.Groups, []string{"devops", "staff"}) || got.Issuer != "https://idp.example/metadata" ||
		res.Redirect != "/repositories?x=1" {
		t.Fatalf("identity %+v, redirect %q", got, res.Redirect)
	}

	// Refused: the response of one sign-in with the cookie of another (its
	// request ID is not the one asked), a wrong RelayState, no cookie, and
	// a response signed by another key.
	_, cookie2, err := p.Begin(ctx, "/")
	if err != nil {
		t.Fatal(err)
	}
	other := samltest.New(t, "idp.example")
	other.SP = id.SP
	authURL3, cookie3, _ := p.Begin(ctx, "/")
	wrongRelay := func(f url.Values) url.Values { f.Set("RelayState", "x"); return f }
	authURL4, cookie4, _ := p.Begin(ctx, "/")
	transient := samltest.User("alice")
	transient.NameIDFormat = "urn:oasis:names:tc:SAML:2.0:nameid-format:transient"
	_, transientForm := id.Respond(authURL4, transient)
	respond := func(i *samltest.IDP, u string) url.Values { _, f := i.Respond(u, samltest.User("mallory")); return f }
	for name, c := range map[string]struct {
		form   url.Values
		cookie string
		code   string
	}{
		"another request":  {respond(id, authURL), cookie2, saml.CodeState},
		"wrong relay":      {wrongRelay(respond(id, authURL)), cookie, saml.CodeState},
		"no cookie":        {respond(id, authURL), "", saml.CodeState},
		"forged signature": {respond(other, authURL3), cookie3, saml.CodeFailed},
		"transient NameID": {transientForm, cookie4, saml.CodeFailed},
	} {
		_, err := p.Complete(ctx, post(acs, c.form), c.cookie)
		var se *saml.Error
		if !errors.As(err, &se) || se.Code != c.code {
			t.Errorf("%s: %v, want code %s", name, err, c.code)
		}
	}
}

func TestBadMetadata(t *testing.T) {
	p := provider(t, "<not metadata/>")
	if _, _, err := p.Begin(context.Background(), "/"); err == nil {
		t.Fatal("began a sign-in without provider metadata")
	}
	if ok, err := p.Status(); ok || err == nil {
		t.Fatalf("status %v %v", ok, err)
	}
	// Hangar's own metadata is served anyway, for the provider's setup.
	if md, err := p.Metadata(context.Background()); err != nil || !strings.Contains(string(md), "/api/v1/auth/saml/acs") {
		t.Fatalf("metadata %s %v", md, err)
	}
}
