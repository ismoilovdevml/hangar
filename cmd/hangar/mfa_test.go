package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/ismoilovdevml/hangar/internal/auth"
	"github.com/ismoilovdevml/hangar/internal/auth/authtest"
	"github.com/ismoilovdevml/hangar/internal/auth/httpapi"
	"github.com/ismoilovdevml/hangar/internal/core"
)

// hangar login --username signs in with the password, asks for the
// two-factor code when the server wants one, and saves a new token.
func TestLoginWithPasswordAndCode(t *testing.T) {
	env := authtest.New(t, auth.Config{Session: auth.SessionConfig{Insecure: true}})
	ctx := context.Background()
	admin := env.Admin(t)
	pw := "a long enough passphrase"
	if _, err := env.Svc.CreateUser(admin, auth.UserInput{Username: "alice", Kind: auth.KindUser, Password: &pw, Roles: []string{"Reader"}}); err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	r.Mount("/api/v1", httpapi.Routes(env.Svc, httpapi.Options{}))
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	creds := filepath.Join(t.TempDir(), "credentials.json")
	t.Setenv("HANGAR_CREDENTIALS", creds)
	t.Setenv("HANGAR_URL", "")
	t.Setenv("HANGAR_TOKEN", "")
	login := func(stdin string, args ...string) (int, string, string) {
		var out, errOut bytes.Buffer
		code := run(append([]string{"login", "--server", srv.URL, "--username", "alice", "--password-stdin"}, args...), strings.NewReader(stdin), &out, &errOut)
		return code, out.String(), errOut.String()
	}
	saved := func() string {
		t.Helper()
		b, err := os.ReadFile(creds)
		if err != nil {
			t.Fatal(err)
		}
		var c credentials
		if err := json.Unmarshal(b, &c); err != nil || c.Server != srv.URL {
			t.Fatalf("saved = %s, %v", b, err)
		}
		p, err := env.Svc.Authenticate(ctx, core.Credentials{Token: c.Token})
		if err != nil || p.Name != "alice" {
			t.Fatalf("saved token: %+v, %v", p, err)
		}
		if strings.Contains(string(b), pw) {
			t.Fatal("the password was saved")
		}
		return c.Token
	}

	if code, out, stderr := login(pw + "\n"); code != 0 || !strings.Contains(out, "as alice") {
		t.Fatalf("login without two-factor: %d %s %s", code, out, stderr)
	}
	first := saved()

	secret, _ := env.EnableMFA(t, env.As(t, "alice", pw))
	if code, _, stderr := login(pw + "\n"); code != 1 || !strings.Contains(stderr, "--otp") {
		t.Fatalf("no code: %d %s", code, stderr)
	}
	if code, _, stderr := login(pw + "\n000000\n"); code != 1 || !strings.Contains(stderr, "not accepted") {
		t.Fatalf("wrong code: %d %s", code, stderr)
	}
	code := authtest.TOTP(t, secret, env.Clock.Now())
	if rc, out, stderr := login(pw + "\n" + code + "\n"); rc != 0 || !strings.Contains(out, "as alice") || !strings.Contains(stderr, "Two-factor code") {
		t.Fatalf("code on stdin: %d %s %s", rc, out, stderr)
	}
	if second := saved(); second == first {
		t.Fatal("no new token was saved")
	}
	env.Clock.Advance(30 * time.Second)
	if rc, _, stderr := login(pw+"\n", "--otp", authtest.TOTP(t, secret, env.Clock.Now())); rc != 0 {
		t.Fatalf("--otp: %d %s", rc, stderr)
	}
	saved()
	// The sessions the CLI used are signed out.
	var sessions int
	if err := env.Pool.QueryRow(ctx, `SELECT count(*) FROM sessions s JOIN users u ON u.id = s.user_id WHERE u.username = 'alice'`).Scan(&sessions); err != nil || sessions != 0 {
		t.Fatalf("sessions left: %d, %v", sessions, err)
	}
	if rc, _, stderr := login(pw+"\n", "--token-stdin"); rc == 0 || !strings.Contains(stderr, "--token-stdin") {
		t.Fatalf("--username with --token-stdin: %d %s", rc, stderr)
	}
}

func TestAdminMFAReset(t *testing.T) {
	env := adminEnv(t)
	ctx := context.Background()
	admin := env.Admin(t)
	pw := "a long enough passphrase"
	if _, err := env.Svc.CreateUser(admin, auth.UserInput{Username: "alice", Kind: auth.KindUser, Password: &pw}); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"admin", "mfa", "reset", "--username", "alice"}, nil, &out, &errb); code == 0 || !strings.Contains(errb.String(), "not on") {
		t.Fatalf("reset while off: %d %s", code, errb.String())
	}
	env.EnableMFA(t, env.As(t, "alice", pw))
	if _, err := env.Svc.Login(ctx, "alice", pw); err == nil {
		t.Fatal("password alone signed in with the factor on")
	}
	out.Reset()
	errb.Reset()
	if code := run([]string{"admin", "mfa", "reset", "--username", "alice"}, nil, &out, &errb); code != 0 || !strings.Contains(out.String(), "is off") {
		t.Fatalf("reset: %d %s %s", code, out.String(), errb.String())
	}
	if _, err := env.Svc.Login(ctx, "alice", pw); err != nil {
		t.Fatalf("password after the reset: %v", err)
	}
	if code := run([]string{"admin", "mfa", "reset"}, nil, &out, &errb); code == 0 {
		t.Fatal("reset without --username succeeded")
	}
}
