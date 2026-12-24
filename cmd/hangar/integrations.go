package main

import (
	"slices"
	"time"

	"github.com/ismoilovdevml/hangar/internal/api"
	"github.com/ismoilovdevml/hangar/internal/audit"
	"github.com/ismoilovdevml/hangar/internal/config"
)

// integrations reports Kerberos, the audit syslog forwarder and Vault for
// GET /system/status: the settings this node started with and the
// forwarder's live counters.
func integrations(cfg config.Config, auditLog *audit.Log) func() api.Integrations {
	krb := cfg.Auth.Kerberos
	sl := cfg.Audit.Syslog
	v := cfg.Vault
	return func() api.Integrations {
		out := api.Integrations{
			Kerberos: api.KerberosStatus{Enabled: krb.Enabled, Realms: []string{}},
		}
		if krb.Enabled {
			out.Kerberos.ServicePrincipal = krb.ServicePrincipal
			out.Kerberos.Realms = append(out.Kerberos.Realms, krb.Realms...)
		}
		if proto, host, ok := api.SyslogTarget(sl.Address); ok {
			out.Syslog = api.SyslogStatus{Enabled: true, Address: host, Protocol: proto}
			if auditLog != nil {
				if st := auditLog.Stats().Syslog; st != nil {
					out.Syslog.Sent, out.Syslog.Dropped = st.Sent, st.Dropped
				}
			}
		}
		if v.Address != "" {
			method := v.AuthMethod
			if method == "" {
				method = "token"
			}
			out.Vault = api.VaultStatus{Enabled: true, Address: api.VaultAddress(v.Address), AuthMethod: method, Settings: len(v.Secrets)}
			if !v.ReadAt.IsZero() {
				at := v.ReadAt.UTC().Truncate(time.Second)
				out.Vault.ReadAt = &at
			}
		}
		slices.Sort(out.Kerberos.Realms)
		return out
	}
}
