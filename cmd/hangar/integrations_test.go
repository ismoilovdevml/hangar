package main

import (
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/config"
)

func TestIntegrations(t *testing.T) {
	off := integrations(config.Default(), nil)()
	if off.Kerberos.Enabled || off.Syslog.Enabled || off.Vault.Enabled || off.Kerberos.Realms == nil {
		t.Fatalf("defaults = %+v", off)
	}

	cfg := config.Default()
	cfg.Auth.Kerberos.Enabled = true
	cfg.Auth.Kerberos.Keytab = "/etc/hangar/hangar.keytab"
	cfg.Auth.Kerberos.ServicePrincipal = "HTTP/hangar.example.com"
	cfg.Auth.Kerberos.Realms = []string{"EU.EXAMPLE.COM", "CORP.EXAMPLE.COM"}
	cfg.Audit.Syslog.Address = "tls://siem.example.com:6514"
	cfg.Vault.Address = "https://vault.example.com:8200"
	cfg.Vault.Token = "s.secret"
	cfg.Vault.Secrets = map[string]string{"database.url": "secret/data/hangar#database_url"}
	cfg.Vault.ReadAt = time.Date(2026, 12, 24, 8, 0, 0, 500, time.UTC)
	got := integrations(cfg, nil)()
	if !got.Kerberos.Enabled || got.Kerberos.ServicePrincipal != "HTTP/hangar.example.com" ||
		len(got.Kerberos.Realms) != 2 || got.Kerberos.Realms[0] != "CORP.EXAMPLE.COM" {
		t.Errorf("kerberos = %+v", got.Kerberos)
	}
	if !got.Syslog.Enabled || got.Syslog.Protocol != "tls" || got.Syslog.Address != "siem.example.com:6514" {
		t.Errorf("syslog = %+v", got.Syslog)
	}
	if !got.Vault.Enabled || got.Vault.AuthMethod != "token" || got.Vault.Settings != 1 ||
		got.Vault.ReadAt == nil || !got.Vault.ReadAt.Equal(time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)) {
		t.Errorf("vault = %+v", got.Vault)
	}
	// The realms of the config are not reordered under the server's feet.
	if cfg.Auth.Kerberos.Realms[0] != "EU.EXAMPLE.COM" {
		t.Errorf("config realms changed: %v", cfg.Auth.Kerberos.Realms)
	}
}
