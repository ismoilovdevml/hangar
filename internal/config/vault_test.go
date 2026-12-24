package config

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeVault serves KV v2 at secret/, KV v1 at kv/, AppRole and Kubernetes
// sign-in, and checks the token on reads.
func fakeVault(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply := func(code int, v any) {
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(v)
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/approle/login":
			var b map[string]string
			_ = json.NewDecoder(r.Body).Decode(&b)
			if b["role_id"] != "hangar-role" || b["secret_id"] != "hangar-secret-id" {
				reply(400, map[string]any{"errors": []string{"invalid role or secret ID"}})
				return
			}
			reply(200, map[string]any{"auth": map[string]any{"client_token": "s.approle"}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/k8s-prod/login":
			var b map[string]string
			_ = json.NewDecoder(r.Body).Decode(&b)
			if b["role"] != "hangar" || b["jwt"] != "eyJ.sa.token" {
				reply(403, map[string]any{"errors": []string{"permission denied"}})
				return
			}
			reply(200, map[string]any{"auth": map[string]any{"client_token": "s.k8s"}})
		case r.Method == http.MethodGet:
			tok := r.Header.Get("X-Vault-Token")
			if tok != "s.root" && tok != "s.approle" && tok != "s.k8s" {
				reply(403, map[string]any{"errors": []string{"permission denied"}})
				return
			}
			if r.Header.Get("X-Vault-Namespace") != "platform" {
				reply(404, map[string]any{"errors": []string{}})
				return
			}
			switch r.URL.Path {
			case "/v1/secret/data/hangar":
				reply(200, map[string]any{"data": map[string]any{
					"data":     map[string]any{"database_url": "postgres://hangar:from-vault@db:5432/hangar", "secret_key": vaultTestKey, "port": 2525},
					"metadata": map[string]any{"version": 3}}})
			case "/v1/kv/hangar":
				reply(200, map[string]any{"data": map[string]any{"smtp_password": "mail-from-vault"}})
			default:
				reply(404, map[string]any{"errors": []string{}})
			}
		default:
			reply(405, map[string]any{"errors": []string{"unsupported"}})
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestApplyVault(t *testing.T) {
	srv := fakeVault(t)
	dir := t.TempDir()
	write := func(name, v string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(v+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	secrets := map[string]string{
		"database.url":        "secret/data/hangar#database_url",
		"security.secret_key": "secret/data/hangar#secret_key",
		"smtp.port":           "secret/data/hangar#port",
		"smtp.password":       "/kv/hangar#smtp_password",
	}
	for name, v := range map[string]Vault{
		"token":      {AuthMethod: "token", TokenFile: write("token", "s.root")},
		"approle":    {AuthMethod: "approle", RoleID: "hangar-role", SecretIDFile: write("secret-id", "hangar-secret-id")},
		"kubernetes": {AuthMethod: "kubernetes", AuthMount: "k8s-prod", Role: "hangar", JWTFile: write("jwt", "eyJ.sa.token")},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := Default()
			v.Address, v.Namespace, v.Secrets = srv.URL, "platform", secrets
			cfg.Vault = v
			if err := ApplyVault(context.Background(), &cfg); err != nil {
				t.Fatal(err)
			}
			if cfg.Database.URL != "postgres://hangar:from-vault@db:5432/hangar" || cfg.Security.SecretKey != vaultTestKey ||
				cfg.SMTP.Password != "mail-from-vault" || cfg.SMTP.Port != 2525 {
				t.Errorf("cfg: db %q, key %q, smtp %q %d", cfg.Database.URL, cfg.Security.SecretKey, cfg.SMTP.Password, cfg.SMTP.Port)
			}
			if time.Since(cfg.Vault.ReadAt) > time.Minute {
				t.Errorf("read at = %v, want now", cfg.Vault.ReadAt)
			}
		})
	}

	bad := []struct {
		name string
		v    Vault
		want string
	}{
		{"wrong secret id", Vault{AuthMethod: "approle", RoleID: "hangar-role", SecretID: "nope", Secrets: secrets}, "invalid role or secret ID"},
		{"no token", Vault{Secrets: secrets}, "needs vault.token"},
		{"unknown setting", Vault{Token: "s.root", Secrets: map[string]string{"database.urll": "secret/data/hangar#database_url"}}, "not a setting"},
		{"vault itself", Vault{Token: "s.root", Secrets: map[string]string{"vault.token": "secret/data/hangar#secret_key"}}, "not a setting"},
		{"no field", Vault{Token: "s.root", Secrets: map[string]string{"database.url": "secret/data/hangar#nope"}}, `no field "nope"`},
		{"no #", Vault{Token: "s.root", Secrets: map[string]string{"database.url": "secret/data/hangar"}}, "want <path>#<field>"},
		{"kv2 without data/", Vault{Token: "s.root", Secrets: map[string]string{"database.url": "secret/hangar#database_url"}}, "<mount>/data/<path>"},
		{"wrong token", Vault{Token: "s.nope", Secrets: secrets}, "permission denied"},
	}
	for _, c := range bad {
		cfg := Default()
		c.v.Address, c.v.Namespace = srv.URL, "platform"
		cfg.Vault = c.v
		if err := ApplyVault(context.Background(), &cfg); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.name, err)
		}
		if !cfg.Vault.ReadAt.IsZero() {
			t.Errorf("%s: a failed read set read at %v", c.name, cfg.Vault.ReadAt)
		}
	}
	cfg := Default()
	cfg.Vault.Secrets = secrets
	if err := ApplyVault(context.Background(), &cfg); err == nil || !strings.Contains(err.Error(), "vault.address") {
		t.Errorf("secrets without address: %v", err)
	}
}

// Load: Vault over the file, the environment over Vault; Vault's token
// from the environment.
func TestLoadWithVault(t *testing.T) {
	srv := fakeVault(t)
	file := filepath.Join(t.TempDir(), "hangar.yaml")
	if err := os.WriteFile(file, []byte(`
database:
  url: postgres://from-file/hangar
vault:
  address: `+srv.URL+`
  namespace: platform
  secrets:
    database.url: secret/data/hangar#database_url
    security.secret_key: secret/data/hangar#secret_key
`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HANGAR_VAULT_TOKEN", "s.root")
	cfg, err := Load(file)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Database.URL != "postgres://hangar:from-vault@db:5432/hangar" {
		t.Errorf("database.url = %q", cfg.Database.URL)
	}
	if r := cfg.Redacted(); r.Vault.Token != "REDACTED" {
		t.Errorf("token not redacted: %q", r.Vault.Token)
	}
	t.Setenv("HANGAR_DATABASE_URL", "postgres://from-env/hangar")
	if cfg, err = Load(file); err != nil || cfg.Database.URL != "postgres://from-env/hangar" {
		t.Errorf("env over vault: %q, %v", cfg.Database.URL, err)
	}
}

// vaultTestKey is a valid security.secret_key (32 bytes, base64).
const vaultTestKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
