package raw

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/auth"
	"github.com/ismoilovdevml/hangar/internal/auth/authtest"
	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/formats"
)

// A package request with the password of a user who turned on two-factor
// sign-in is refused (the real auth service behind the format); an access
// token keeps working.
func TestPasswordRefusedWithTwoFactor(t *testing.T) {
	a := authtest.New(t, auth.Config{})
	admin := a.Admin(t)
	pw := "a long enough passphrase"
	if _, err := a.Svc.CreateUser(admin, auth.UserInput{Username: "alice", Kind: auth.KindUser, Password: &pw, Roles: []string{"Reader"}}); err != nil {
		t.Fatal(err)
	}
	alice := a.As(t, "alice", pw)
	_, token, err := a.Svc.CreateToken(alice, auth.TokenInput{Name: "ci", ExpiresAt: a.Clock.Now().Add(24 * time.Hour),
		Scopes: []core.Privilege{{Domain: core.DomainRepo, Pattern: "*", Action: core.ActionRead}}})
	if err != nil {
		t.Fatal(err)
	}

	env := coretest.NewEnv(t)
	env.AuthZ.Grant("alice", "repo:*:read")
	env.AddRepo(t, &core.Repository{Name: "raw-hosted", Format: Name, Type: core.RepoHosted})
	deps := env.Deps()
	deps.Auth = a.Svc
	srv := httptest.NewServer(formats.NewHandler(deps, New()))
	t.Cleanup(srv.Close)
	get := func(user, pass string) int {
		t.Helper()
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+"/repository/raw-hosted/missing.bin", nil)
		req.SetBasicAuth(user, pass)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if code := get("alice", pw); code != http.StatusNotFound {
		t.Fatalf("password before two-factor sign-in: %d", code)
	}
	a.EnableMFA(t, alice)
	if code := get("alice", pw); code != http.StatusUnauthorized {
		t.Fatalf("password with two-factor sign-in on: %d", code)
	}
	if code := get("alice", token); code != http.StatusNotFound {
		t.Fatalf("token with two-factor sign-in on: %d", code)
	}
}
