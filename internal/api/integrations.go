package api

import (
	"net/url"
	"time"
)

// Integrations are the security integrations of the node that answers, for
// SystemStatus.integrations: what hangar.yaml turned on and the syslog
// forwarder's counters. Nothing secret is reported: no keytab, token, role
// or Vault secret path.
type Integrations struct {
	Kerberos KerberosStatus `json:"kerberos"`
	Syslog   SyslogStatus   `json:"syslog"`
	Vault    VaultStatus    `json:"vault"`
}

// KerberosStatus is Kerberos (SPNEGO) sign-in (auth.kerberos).
type KerberosStatus struct {
	Enabled bool `json:"enabled"`
	// ServicePrincipal is the keytab entry used; empty uses the ticket's.
	ServicePrincipal string `json:"service_principal,omitempty"`
	// Realms are the client realms accepted; empty accepts any the keytab trusts.
	Realms []string `json:"realms"`
}

// SyslogStatus is the audit event forwarder to a SIEM (audit.syslog).
type SyslogStatus struct {
	Enabled bool `json:"enabled"`
	// Address is the receiver, host:port, without the scheme.
	Address string `json:"address,omitempty"`
	// Protocol is udp, tcp or tls.
	Protocol string `json:"protocol,omitempty"`
	// Sent and Dropped count events since this node started; dropped ones
	// found the queue full (the database still has them).
	Sent    uint64 `json:"sent"`
	Dropped uint64 `json:"dropped"`
}

// VaultStatus is the settings read from HashiCorp Vault at start (vault).
type VaultStatus struct {
	Enabled bool `json:"enabled"`
	// Address is the Vault server, without credentials.
	Address string `json:"address,omitempty"`
	// AuthMethod is token, approle or kubernetes.
	AuthMethod string `json:"auth_method,omitempty"`
	// Settings is how many settings Vault provides.
	Settings int `json:"settings"`
	// ReadAt is when this node last read them; a failed read stops the start.
	ReadAt *time.Time `json:"read_at,omitempty"`
}

// SyslogTarget splits an audit.syslog address (udp://, tcp:// or
// tls://host:port) into the protocol and the host:port; ok is false when
// it is not one.
func SyslogTarget(address string) (protocol, hostPort string, ok bool) {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" {
		return "", "", false
	}
	switch u.Scheme {
	case "udp", "tcp", "tls":
		return u.Scheme, u.Host, true
	}
	return "", "", false
}

// VaultAddress is a Vault address without user information, query or
// fragment, for display.
func VaultAddress(address string) string {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" {
		return ""
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String()
}
