// Package config loads Hangar's configuration from a YAML file and HANGAR_*
// environment variables.
//
// Precedence (highest first): environment, secrets directory, file, defaults.
// Every leaf setting has an environment variable named HANGAR_ + its YAML path
// upper-cased and joined with "_": database.url -> HANGAR_DATABASE_URL,
// storage.fs.path -> HANGAR_STORAGE_FS_PATH. Secrets come from the
// environment or from files in secrets_dir, one file per setting named after
// its YAML path (security.secret_key); see secretfiles.go.
package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/mail"
	"net/netip"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/ismoilovdevml/hangar/internal/auth"
)

// EnvPrefix prefixes every environment variable.
const EnvPrefix = "HANGAR_"

// EnvConfigFile names the config file when --config is not given.
const EnvConfigFile = "HANGAR_CONFIG"

// Config is the whole server configuration. See hangar.example.yaml.
type Config struct {
	// SecretsDir is a directory of secret files, one per setting, named after
	// the setting's YAML path (security.secret_key, database.url). Their
	// contents override this file; environment variables override them.
	// Files whose name has no dot are ignored. Env: HANGAR_SECRETS_DIR.
	SecretsDir string `yaml:"secrets_dir"`

	Server   Server   `yaml:"server"`
	Log      Log      `yaml:"log"`
	Database Database `yaml:"database"`
	Storage  Storage  `yaml:"storage"`
	NATS     NATS     `yaml:"nats"`
	HTTP     HTTP     `yaml:"http"`
	// Auth tunes authentication: password hashing, lockout, sessions, token
	// lifetimes, caches, and external sign-in (auth.oidc, auth.ldap).
	Auth      auth.Config `yaml:"auth"`
	Docker    Docker      `yaml:"docker"`
	Bootstrap Bootstrap   `yaml:"bootstrap"`
	Scanner   Scanner     `yaml:"scanner"`
	Scanning  Scanning    `yaml:"scanning"`
	Metrics   Metrics     `yaml:"metrics"`
	// Security: encryption of stored secrets and HTTP hardening (security.go).
	Security Security `yaml:"security"`
	// Observability configures tracing and access log sampling.
	Observability Observability `yaml:"observability"`
	// UI configures the web UI.
	UI UI `yaml:"ui"`
	// Audit configures how long the audit log is kept.
	Audit Audit `yaml:"audit"`
	// Tasks configures how long task run history is kept.
	Tasks Tasks `yaml:"tasks"`
	// SMTP is the mail server email webhooks send through.
	SMTP SMTP `yaml:"smtp"`
	// Vault provides settings (secrets) from HashiCorp Vault at start.
	Vault Vault `yaml:"vault"`
}

// SMTP is the mail server for email notifications (webhooks of format
// email). Unset Host: email webhooks fail their deliveries with a message
// that says so.
type SMTP struct {
	// Host and Port of the mail server (default port 587).
	Host string `yaml:"host"`
	Port int    `yaml:"port"`
	// TLS is how the connection is protected: starttls (the default; the
	// server must offer STARTTLS), tls (implicit TLS, usually port 465) or
	// none (plain text; only towards a relay on a trusted network).
	TLS string `yaml:"tls"`
	// CAFile is a PEM bundle trusted for the server (a private CA).
	CAFile string `yaml:"ca_file"`
	// Username and Password authenticate (PLAIN); empty sends without
	// authentication. Password from env or a secret file; masked by Redacted.
	Username string `yaml:"username"`
	Password string `yaml:"password"`
	// From is the sender, "Hangar <hangar@example.com>" or an address.
	From string `yaml:"from"`
}

// SMTP TLS modes.
const (
	SMTPStartTLS = "starttls"
	SMTPTLS      = "tls"
	SMTPNone     = "none"
)

// AuditSyslog forwards every audit event to a syslog receiver (a SIEM)
// as an RFC 5424 message whose text is the event as JSON. Unset Address:
// off. The database stays the record; the forwarder drops events it cannot
// queue and says how many.
type AuditSyslog struct {
	// Address is udp://host:514, tcp://host:514 or tls://host:6514.
	Address string `yaml:"address"`
	// Facility of the messages: a name such as local0 (the default),
	// authpriv or security, or 0 to 23.
	Facility string `yaml:"facility"`
	// AppName is the APP-NAME field (default hangar).
	AppName string `yaml:"app_name"`
	// Framing on tcp and tls: octet-counting (RFC 6587, the default) or
	// newline for receivers that only split on line ends.
	Framing string `yaml:"framing"`
	// CAFile is a PEM bundle trusted for a tls:// receiver.
	CAFile string `yaml:"ca_file"`
	// QueueSize is how many events wait for a slow or unreachable receiver
	// before new ones are dropped (default 10000).
	QueueSize int `yaml:"queue_size"`
}

// MinRetention is the shortest accepted audit.retention and
// tasks.run_retention other than 0 (keep everything): a shorter one is
// almost certainly a unit mistake, and it would erase the record of what
// happened yesterday.
const MinRetention = 24 * time.Hour

// Audit configures the audit log.
type Audit struct {
	// Retention is how long audit events are kept; 0 (the default) keeps
	// them forever, so an upgrade never deletes audit history unasked. The log is partitioned by month: the
	// daily audit-partitions task drops a month once all of it is older
	// than Retention, so events are kept at least that long.
	Retention time.Duration `yaml:"retention"`
	// Syslog forwards the audit events to a syslog receiver or SIEM.
	Syslog AuditSyslog `yaml:"syslog"`
}

// Tasks configures background task bookkeeping.
type Tasks struct {
	// RunRetention is how long finished task runs, with their logs, are kept
	// (default 2160h, 90 days); 0 keeps them forever. The newest run of each
	// task is always kept. The hourly auth-purge task deletes the rest.
	RunRetention time.Duration `yaml:"run_retention"`
}

// UI configures the web UI.
type UI struct {
	// ReadmeImages is how images in package READMEs that live on other hosts
	// are shown: "proxy" (default) fetches them through Hangar, so browsers
	// never contact those hosts; "direct" lets browsers load https images
	// from their hosts (the content security policy allows https: images;
	// those hosts see the viewer's IP address and that the README was
	// opened); "off" shows their alternative text only. Images stored
	// inside the package are always served by Hangar.
	ReadmeImages string `yaml:"readme_images"`
	// ReadmeImagesAllowHTTP loads http:// README images as written; by
	// default they are upgraded to https://.
	ReadmeImagesAllowHTTP bool `yaml:"readme_images_allow_http"`
}

// Docker configures the Docker / OCI format.
type Docker struct {
	// TokenKey signs registry bearer tokens and upload session URLs
	// (HANGAR_DOCKER_TOKEN_KEY). Every node of a cluster must use the same
	// value; use at least 32 random bytes. Empty: a random per-process key,
	// so registry tokens and unfinished uploads do not survive a restart.
	TokenKey string `yaml:"token_key"` // from env; masked by Redacted
	// Challenge is how /v2/ asks clients to authenticate
	// (HANGAR_DOCKER_CHALLENGE): "bearer" (default) offers the registry
	// token service and HTTP Basic; "basic" offers HTTP Basic only. Docker
	// Model Runner refuses token services on private or loopback addresses
	// (CVE-2026-33990), so a registry on an internal network serves it with
	// "basic"; docker, podman, crane and containerd work with either.
	Challenge string `yaml:"challenge"`
}

// Bootstrap creates the first administrator when none exists.
type Bootstrap struct {
	// AdminUser and AdminPassword (HANGAR_BOOTSTRAP_ADMIN_USER /
	// HANGAR_BOOTSTRAP_ADMIN_PASSWORD): when both are set and no enabled
	// administrator exists, `hangar serve` creates this local admin on start.
	// Nothing changes once an administrator exists.
	AdminUser     string `yaml:"admin_user"`
	AdminPassword string `yaml:"admin_password"` // from env; masked by Redacted
	// RequirePasswordChange makes the administrator created from AdminUser
	// and AdminPassword, or by `hangar admin bootstrap`, set a new password
	// at the first sign-in (default true).
	RequirePasswordChange bool `yaml:"require_password_change"`
	// InitialPasswordFile (HANGAR_BOOTSTRAP_INITIAL_PASSWORD_FILE): without
	// AdminUser, the first start of an empty installation creates the local
	// administrator "admin" with a one-time password. If this file holds a
	// password, that one is used; otherwise one is generated, printed once
	// to standard error and written here (mode 0600). The file is deleted
	// after the administrator sets a new password.
	InitialPasswordFile string `yaml:"initial_password_file"`
}

// Server configures the HTTP listener.
type Server struct {
	// Addr is the listen address, e.g. ":8080".
	Addr string `yaml:"addr"`
	// BaseURL is the external URL clients use, without trailing slash. Every
	// absolute link Hangar generates (npm tarball URLs, the OCI token realm,
	// Maven/PyPI links) is built from it, never from the request Host header.
	BaseURL string `yaml:"base_url"`
	// InstanceName is shown in the UI header and system status.
	InstanceName      string        `yaml:"instance_name"`
	ReadHeaderTimeout time.Duration `yaml:"read_header_timeout"`
	// IdleTimeout closes idle keep-alive connections.
	IdleTimeout time.Duration `yaml:"idle_timeout"`
	// ShutdownTimeout bounds graceful shutdown: the time in-flight requests
	// (large uploads) get to finish once the listener stops, 1s to 24h.
	ShutdownTimeout time.Duration `yaml:"shutdown_timeout"`
	// DrainDelay is how long a node keeps serving after SIGTERM with /readyz
	// failing before it stops accepting connections, so load balancers that
	// poll /readyz take it out of rotation first; 0 (default) to 5m.
	DrainDelay time.Duration `yaml:"drain_delay"`
	// TrustedProxies are CIDRs whose X-Forwarded-For is honoured for client IPs.
	TrustedProxies []string `yaml:"trusted_proxies"`
	// NodeID names this process on the System status and System logs
	// screens; unique per node. Empty: the host name.
	NodeID string `yaml:"node_id"`
	// NodeURL is where the other nodes reach this one (http://10.0.0.5:8080),
	// for the System logs of a cluster. Empty: the address this node uses
	// to reach the database and the port of server.addr, unless
	// server.addr names a host.
	NodeURL string `yaml:"node_url"`
	// DevMode marks a development server: it may start with the keys
	// published in deploy/docker-compose.yml, which anyone can use to forge
	// registry tokens and open stored secrets. Never set it in production.
	DevMode bool `yaml:"dev_mode"`
}

// Log configures structured logging.
type Log struct {
	Level  string `yaml:"level"`  // debug, info, warn, error
	Format string `yaml:"format"` // json or text
	// BufferSize is how many recent records each node keeps in memory for
	// the System logs screen (100 to 100000).
	BufferSize int `yaml:"buffer_size"`
}

// Database configures PostgreSQL.
type Database struct {
	URL          string        `yaml:"url"`
	MaxConns     int32         `yaml:"max_conns"`
	MinConns     int32         `yaml:"min_conns"`
	ConnLifetime time.Duration `yaml:"conn_lifetime"`
	// LockConns bounds the connections that hold cluster-wide named locks
	// (index regeneration, npm package state), in addition to MaxConns: a
	// held lock pins a connection. Default 16; at most 1024.
	LockConns int `yaml:"lock_conns"`
	// MigrateOnStart applies pending migrations when `hangar serve` starts.
	MigrateOnStart bool `yaml:"migrate_on_start"`
}

// Storage configures the default blob store, created on first start.
type Storage struct {
	Kind string    `yaml:"kind"` // fs or s3
	FS   FSStorage `yaml:"fs"`
	S3   S3Storage `yaml:"s3"`
	GC   GC        `yaml:"gc"`
	// Cache keeps blobs of S3 stores on this node's disk (see BlobCache).
	Cache BlobCache `yaml:"cache"`
	// AllowAmbientCredentials lets S3 blob stores that administrators add,
	// change or test through the API/UI without access keys use this
	// server's ambient AWS credentials (environment, shared config, IRSA /
	// EKS Pod Identity, the instance profile). Off (the default), such stores
	// need static keys, so the server's own cloud identity is never used to
	// sign requests to an endpoint chosen through the API. The default store
	// configured here (storage.s3) always may use them.
	AllowAmbientCredentials bool `yaml:"allow_ambient_credentials"`
}

// BlobCache is storage.cache: a bounded per-node disk cache of blobs read
// from or written to S3 blob stores, evicting the least recently used.
// Off while MaxSize is 0.
type BlobCache struct {
	// Path is the cache directory, on a local disk of this node (an NVMe
	// volume or emptyDir); required with MaxSize.
	Path string `yaml:"path"`
	// MaxSize is the bound in bytes, at least 64 MiB. A single blob may use
	// at most a quarter of it.
	MaxSize int64 `yaml:"max_size"`
}

// MaxDrainDelay is the longest accepted server.drain_delay.
const MaxDrainDelay = 5 * time.Minute

// MinGCGracePeriod is the shortest accepted storage.gc.grace_period. It must
// exceed the Docker upload session lifetime (24h), or blobs of an upload that
// is still allowed to finish could be collected before its manifest commits.
const MinGCGracePeriod = 24 * time.Hour

// GC configures blob garbage collection (job blob.gc, run daily by the leader).
type GC struct {
	// GracePeriod is how long an unreferenced blob is kept before its bytes
	// are deleted. Must be longer than MinGCGracePeriod.
	GracePeriod time.Duration `yaml:"grace_period"`
	// BatchSize is the number of candidate blobs listed at a time; each is
	// deleted in its own short transaction.
	BatchSize int `yaml:"batch_size"`
	// TempMaxAge is the age after which abandoned temporary uploads are
	// removed; negative disables temp cleanup.
	TempMaxAge time.Duration `yaml:"temp_max_age"`
}

// FSStorage is the filesystem driver.
type FSStorage struct {
	Path string `yaml:"path"`
}

// S3Storage is the S3-compatible driver (AWS S3, MinIO).
type S3Storage struct {
	Endpoint        string `yaml:"endpoint"`
	Region          string `yaml:"region"`
	Bucket          string `yaml:"bucket"`
	Prefix          string `yaml:"prefix"`
	AccessKeyID     string `yaml:"access_key_id"`
	SecretAccessKey string `yaml:"secret_access_key"` // from env; masked by Redacted
	SessionToken    string `yaml:"session_token"`     // temporary credentials; masked by Redacted
	UsePathStyle    bool   `yaml:"use_path_style"`
	// CAFile is a PEM bundle trusted for the endpoint (private CA).
	CAFile string `yaml:"ca_file"`
	// PartSize is the multipart part size in bytes (5 MiB to 5 GiB, default 16 MiB).
	PartSize int64 `yaml:"part_size"`
	// RedirectDownloads sends clients to a presigned URL for blobs of at
	// least RedirectMinBytes (default 64 MiB), at RedirectEndpoint (default
	// Endpoint), instead of streaming them through Hangar.
	RedirectDownloads bool   `yaml:"redirect_downloads"`
	RedirectEndpoint  string `yaml:"redirect_endpoint"`
	RedirectMinBytes  int64  `yaml:"redirect_min_bytes"`
}

// NATS is the former event bus and job queue section.
//
// Deprecated: since v0.2.0 events and jobs go through PostgreSQL (ADR
// 0011). The keys are still accepted, so existing configuration files and
// HANGAR_NATS_* variables keep loading, and are ignored; the server logs a
// warning when any is set (DeprecationWarnings).
type NATS struct {
	Embedded bool   `yaml:"embedded"`
	URL      string `yaml:"url"`
	DataDir  string `yaml:"data_dir"`
	Listen   string `yaml:"listen"`
	Replicas int    `yaml:"replicas"`
}

// set reports whether any nats.* key has a value.
func (n NATS) set() bool { return n != NATS{} }

// DeprecationWarnings lists the settings that are accepted but no longer
// used, for one warning each at startup.
func (c Config) DeprecationWarnings() []string {
	var out []string
	if c.NATS.set() {
		out = append(out, "nats.* (HANGAR_NATS_*) is ignored since v0.2.0: events and jobs go through PostgreSQL; "+
			"remove the nats settings and the NATS server (docs/adr/0011-postgresql-events-and-jobs.md)")
	}
	return out
}

// HTTP configures outbound HTTP for proxy repositories (corporate networks).
// Proxy repositories inherit it and may override proxy, CA and timeouts per remote.
type HTTP struct {
	// Proxy is an http://, https:// or socks5:// URL for all outbound requests.
	Proxy         string `yaml:"proxy"`
	ProxyUsername string `yaml:"proxy_username"`
	ProxyPassword string `yaml:"proxy_password"` // from env; masked by Redacted
	// NoProxy lists hosts, domain suffixes (.corp.example) and CIDRs reached directly.
	NoProxy []string `yaml:"no_proxy"`
	// UseEnvironment honours HTTP_PROXY / HTTPS_PROXY / NO_PROXY when Proxy is empty.
	UseEnvironment bool `yaml:"use_environment"`
	// CAFile is a PEM bundle trusted in addition to the system roots.
	CAFile              string        `yaml:"ca_file"`
	ConnectTimeout      time.Duration `yaml:"connect_timeout"`
	ReadTimeout         time.Duration `yaml:"read_timeout"`
	IdleConnTimeout     time.Duration `yaml:"idle_conn_timeout"`
	MaxIdleConns        int           `yaml:"max_idle_conns"`
	MaxIdleConnsPerHost int           `yaml:"max_idle_conns_per_host"`
	// UserAgent sent upstream; default "Hangar/<version>".
	UserAgent string `yaml:"user_agent"`
	// AllowPrivateNetworks lets proxy repositories reach internal addresses,
	// which the outbound address policy blocks by default (loopback, private,
	// link-local and cloud metadata ranges): CIDRs, IPs, host names or domain
	// suffixes starting with "." (e.g. an internal mirror).
	AllowPrivateNetworks []string `yaml:"allow_private_networks"`
	// DNS caches the host name lookups of outbound requests.
	DNS DNS `yaml:"dns"`
}

// DNS configures the in-process cache of upstream host name lookups, which
// keeps bursts of proxy requests from each asking the DNS servers.
type DNS struct {
	// Cache turns the cache on (default true).
	Cache bool `yaml:"cache"`
	// TTL is how long an answer is used (1s to 1h, default 60s).
	TTL time.Duration `yaml:"ttl"`
	// NegativeTTL is how long a failed lookup is remembered (0 to 5m,
	// default 5s; 0 turns negative caching off).
	NegativeTTL time.Duration `yaml:"negative_ttl"`
	// StaleTTL is how long past TTL the last answer is still used while the
	// DNS servers time out or fail (0 to 24h, default 10m; 0 turns it off).
	StaleTTL time.Duration `yaml:"stale_ttl"`
}

// Scanner configures container image scanning with Trivy in client/server
// mode. Package scanning is configured in Scanning. Guide:
// docs/guides/vulnerabilities.md.
type Scanner struct {
	// TrivyURL is the Trivy server (trivy server --listen), e.g.
	// http://trivy:4954. Empty: images are not scanned ("image scanning
	// not configured").
	TrivyURL string `yaml:"trivy_url"`
	// TrivyToken is the server's --token, if it has one (secret).
	TrivyToken string `yaml:"trivy_token"`
	// AdapterURL is the scan adapter (the hangar-scanner image), which runs
	// the Trivy client for Hangar. Required with TrivyURL.
	AdapterURL string `yaml:"adapter_url"`
	// AdapterToken authenticates Hangar to the adapter (secret, at least
	// 16 characters; the adapter's HANGAR_SCANNER_TOKEN).
	AdapterToken string `yaml:"adapter_token"`
	// RegistryURL is where the adapter pulls images from Hangar: the main
	// /v2/ endpoint as the adapter reaches it (e.g. http://hangar:8080).
	// Default: server.base_url.
	RegistryURL string `yaml:"registry_url"`
	// Platforms of multi-platform images: "all" (default) scans every
	// platform, "default" only linux/amd64 (or the first platform).
	Platforms string `yaml:"platforms"`
	// Timeout bounds the scan of one image (1m to 2h).
	Timeout time.Duration `yaml:"timeout"`
	// Workers is how many images are scanned at once (1 to 16).
	Workers int `yaml:"workers"`
}

// ImageScanning reports whether container image scanning is configured.
func (s Scanner) ImageScanning() bool { return s.TrivyURL != "" }

// Scanning configures vulnerability scanning of package components (npm,
// Maven, PyPI, NuGet, Go) against an OSV advisory database.
type Scanning struct {
	// Enabled turns scanning on (arrival scans, the rescan task, scan now).
	Enabled bool `yaml:"enabled"`
	// RescanInterval is how old a component's last scan may get before the
	// hourly rescan task checks it again against new advisories.
	RescanInterval time.Duration `yaml:"rescan_interval"`
	// InUseWindow: a vulnerable version downloaded within it counts as "in
	// use" in the fix plan of the Vulnerabilities screen (1 to 90 days).
	InUseWindow time.Duration `yaml:"in_use_window"`
	OSV         OSV           `yaml:"osv"`
}

// OSV is the advisory database the scanner queries.
type OSV struct {
	// URL is the API root: https://api.osv.dev or an internal mirror serving
	// the same API (/v1/querybatch, /v1/vulns/{id}). Requests go through the
	// outbound HTTP settings (http.proxy, http.ca_file); a mirror on a
	// private address must be listed in http.allow_private_networks.
	URL string `yaml:"url"`
	// Source is where advisories come from: "api" (default), the OSV API at
	// URL, or "offline", the OSV exports imported into this server's
	// database (PUT /api/v1/scanning/osv-database/{ecosystem}), for
	// servers without internet access.
	Source string `yaml:"source"`
}

// OSV advisory sources (scanning.osv.source).
const (
	OSVSourceAPI     = "api"
	OSVSourceOffline = "offline"
)

func (s *Scanner) validate() []error {
	if s.TrivyURL == "" {
		return nil
	}
	var errs []error
	httpURL := func(name, raw string) {
		if u, err := url.Parse(raw); err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			errs = append(errs, fmt.Errorf("%s %q must be an http:// or https:// URL", name, redactURL(raw)))
		}
	}
	httpURL("scanner.trivy_url", s.TrivyURL)
	if s.AdapterURL == "" {
		errs = append(errs, errors.New("scanner.adapter_url is required with scanner.trivy_url: the scan adapter runs the Trivy client"))
	} else {
		httpURL("scanner.adapter_url", s.AdapterURL)
	}
	if len(s.AdapterToken) < 16 {
		errs = append(errs, errors.New("scanner.adapter_token must be at least 16 characters (the adapter's HANGAR_SCANNER_TOKEN)"))
	}
	if s.RegistryURL != "" {
		httpURL("scanner.registry_url", s.RegistryURL)
	}
	switch s.Platforms = strings.ToLower(strings.TrimSpace(s.Platforms)); s.Platforms {
	case "":
		s.Platforms = "all"
	case "all", "default":
	default:
		errs = append(errs, fmt.Errorf("scanner.platforms %q: want all or default", s.Platforms))
	}
	if s.Timeout < time.Minute || s.Timeout > 2*time.Hour {
		errs = append(errs, fmt.Errorf("scanner.timeout %s must be between 1m and 2h", s.Timeout))
	}
	if s.Workers < 1 || s.Workers > 16 {
		errs = append(errs, fmt.Errorf("scanner.workers %d: want 1 to 16", s.Workers))
	}
	return errs
}

// Metrics configures the Prometheus endpoint.
type Metrics struct {
	Enabled bool   `yaml:"enabled"`
	Path    string `yaml:"path"`
	// Auth protects the endpoint: "none" (default), "bearer" (an
	// Authorization: Bearer token) or "basic" (HTTP basic authentication).
	Auth string `yaml:"auth"`
	// BearerToken for auth=bearer, at least 16 characters; or
	// BearerTokenFile, a file holding it (read on start).
	BearerToken     string `yaml:"bearer_token"` // secret; masked by Redacted
	BearerTokenFile string `yaml:"bearer_token_file"`
	// Username and Password for auth=basic; the password (at least 16
	// characters) may come from PasswordFile instead (read on start).
	Username     string `yaml:"username"`
	Password     string `yaml:"password"` // secret; masked by Redacted
	PasswordFile string `yaml:"password_file"`
	// AllowedCIDRs, if not empty, limits the endpoint to clients in these
	// networks (CIDRs or IPs), in addition to Auth. The client address
	// honours X-Forwarded-For only from server.trusted_proxies.
	AllowedCIDRs []string `yaml:"allowed_cidrs"`
}

// Metrics authentication modes.
const (
	MetricsAuthNone   = "none"
	MetricsAuthBearer = "bearer"
	MetricsAuthBasic  = "basic"
)

// minMetricsSecret is the shortest accepted metrics token or password.
const minMetricsSecret = 16

// readFiles loads BearerToken and Password from their files.
func (m *Metrics) readFiles() error {
	var errs []error
	for _, f := range []struct {
		name, file string
		value      *string
	}{
		{"metrics.bearer_token", m.BearerTokenFile, &m.BearerToken},
		{"metrics.password", m.PasswordFile, &m.Password},
	} {
		if f.file == "" {
			continue
		}
		if *f.value != "" {
			errs = append(errs, fmt.Errorf("%s and %s_file are both set: use one", f.name, f.name))
			continue
		}
		v, err := readSecretFile(f.file)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s_file: %w", f.name, err))
			continue
		}
		*f.value = v
	}
	return errors.Join(errs...)
}

func (m *Metrics) validate() []error {
	var errs []error
	if m.Path == "" || !strings.HasPrefix(m.Path, "/") {
		errs = append(errs, fmt.Errorf("metrics.path %q must start with /", m.Path))
	}
	m.Auth = strings.ToLower(strings.TrimSpace(m.Auth))
	if m.Auth == "" {
		m.Auth = MetricsAuthNone
	}
	switch m.Auth {
	case MetricsAuthNone:
		if m.BearerToken != "" || m.Username != "" || m.Password != "" {
			errs = append(errs, errors.New("metrics.bearer_token, metrics.username or metrics.password is set but metrics.auth is none: set metrics.auth to bearer or basic"))
		}
	case MetricsAuthBearer:
		if len(m.BearerToken) < minMetricsSecret {
			errs = append(errs, fmt.Errorf("metrics.auth=bearer needs metrics.bearer_token (HANGAR_METRICS_BEARER_TOKEN) or metrics.bearer_token_file with at least %d characters", minMetricsSecret))
		}
		if m.Username != "" || m.Password != "" {
			errs = append(errs, errors.New("metrics.username and metrics.password are for metrics.auth=basic"))
		}
	case MetricsAuthBasic:
		if m.Username == "" || strings.Contains(m.Username, ":") {
			errs = append(errs, errors.New("metrics.auth=basic needs metrics.username (without a colon)"))
		}
		if len(m.Password) < minMetricsSecret {
			errs = append(errs, fmt.Errorf("metrics.auth=basic needs metrics.password (HANGAR_METRICS_PASSWORD) or metrics.password_file with at least %d characters", minMetricsSecret))
		}
		if m.BearerToken != "" {
			errs = append(errs, errors.New("metrics.bearer_token is for metrics.auth=bearer"))
		}
	default:
		errs = append(errs, fmt.Errorf("metrics.auth %q: want none, bearer or basic", m.Auth))
	}
	for _, c := range m.AllowedCIDRs {
		if !validCIDROrIP(c) {
			errs = append(errs, fmt.Errorf("metrics.allowed_cidrs: %q is not a CIDR or IP", c))
		}
	}
	return errs
}

func validCIDROrIP(s string) bool {
	if _, _, err := net.ParseCIDR(s); err == nil {
		return true
	}
	return net.ParseIP(s) != nil
}

// Observability configures tracing and the access log.
type Observability struct {
	Tracing   Tracing   `yaml:"tracing"`
	AccessLog AccessLog `yaml:"access_log"`
}

// Tracing exports OpenTelemetry traces over OTLP/HTTP.
type Tracing struct {
	Enabled bool `yaml:"enabled"`
	// Endpoint is the OTLP/HTTP collector URL, e.g. http://otel-collector:4318
	// (path defaults to /v1/traces). Collector auth headers come from
	// OTEL_EXPORTER_OTLP_HEADERS.
	Endpoint string `yaml:"endpoint"`
	// SampleRatio is the share of new traces recorded (0 to 1); requests with
	// a sampled W3C traceparent are always recorded.
	SampleRatio float64 `yaml:"sample_ratio"`
	// ServiceName is the service.name resource attribute.
	ServiceName string `yaml:"service_name"`
}

// AccessLog configures the per-request log line.
type AccessLog struct {
	// SampleRatio is the share of requests logged (0 to 1); server errors
	// are always logged.
	SampleRatio float64 `yaml:"sample_ratio"`
}

// Default returns the built-in defaults: single node, filesystem blobs
// under ./data.
func Default() Config {
	return Config{
		Server: Server{
			Addr:              ":8080",
			BaseURL:           "http://localhost:8080",
			InstanceName:      "hangar",
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       120 * time.Second,
			ShutdownTimeout:   30 * time.Second,
		},
		Log:      Log{Level: "info", Format: "json", BufferSize: 5000},
		Database: Database{MaxConns: 20, MinConns: 2, ConnLifetime: time.Hour, LockConns: 16},
		Storage: Storage{Kind: "fs", FS: FSStorage{Path: "./data/blobs"},
			GC: GC{GracePeriod: 48 * time.Hour, BatchSize: 100, TempMaxAge: 24 * time.Hour}},
		Auth: auth.DefaultConfig(),
		HTTP: HTTP{
			UseEnvironment:      true,
			ConnectTimeout:      10 * time.Second,
			ReadTimeout:         60 * time.Second,
			IdleConnTimeout:     90 * time.Second,
			MaxIdleConns:        200,
			MaxIdleConnsPerHost: 32,
			DNS:                 DNS{Cache: true, TTL: 60 * time.Second, NegativeTTL: 5 * time.Second, StaleTTL: 10 * time.Minute},
		},
		Metrics:  Metrics{Enabled: true, Path: "/metrics", Auth: MetricsAuthNone},
		Scanning: Scanning{Enabled: true, RescanInterval: 24 * time.Hour, InUseWindow: 30 * 24 * time.Hour, OSV: OSV{URL: "https://api.osv.dev"}},
		Scanner:  Scanner{Platforms: "all", Timeout: 15 * time.Minute, Workers: 2},
		Security: DefaultSecurity(),
		UI:       UI{ReadmeImages: "proxy"},
		Observability: Observability{
			Tracing:   Tracing{SampleRatio: 0.1, ServiceName: "hangar"},
			AccessLog: AccessLog{SampleRatio: 1},
		},
		Bootstrap: Bootstrap{RequirePasswordChange: true},
		Audit:     Audit{Retention: 0},
		Tasks:     Tasks{RunRetention: 90 * 24 * time.Hour},
	}
}

// Load reads path (if non-empty) over the defaults, then applies the
// environment, then validates. If path is empty, $HANGAR_CONFIG is used; if
// that is empty too, only defaults and environment apply.
func Load(path string) (Config, error) {
	cfg := Default()
	if path == "" {
		path = os.Getenv(EnvConfigFile)
	}
	if path != "" {
		b, err := os.ReadFile(path) //nolint:gosec // operator-supplied config path
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return cfg, fmt.Errorf("config file %s not found", path)
			}
			return cfg, fmt.Errorf("read config: %w", err)
		}
		dec := yaml.NewDecoder(bytes.NewReader(b))
		dec.KnownFields(true)
		// An empty file decodes as io.EOF: no settings.
		if err := dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
			return cfg, fmt.Errorf("parse %s: %w", path, err)
		}
	}
	secretsDir := cfg.SecretsDir
	if v, ok := os.LookupEnv(EnvPrefix + "SECRETS_DIR"); ok {
		secretsDir = v
	}
	if err := ApplySecretsDir(&cfg, secretsDir); err != nil {
		return cfg, err
	}
	if err := ApplyEnv(&cfg, os.LookupEnv); err != nil {
		return cfg, err
	}
	if cfg.Vault.Address != "" || len(cfg.Vault.Secrets) > 0 {
		// Vault's own settings may come from the environment; what Vault
		// provides then yields to the environment again.
		if err := ApplyVault(context.Background(), &cfg); err != nil {
			return cfg, err
		}
		if err := ApplyEnv(&cfg, os.LookupEnv); err != nil {
			return cfg, err
		}
	}
	if err := cfg.Metrics.readFiles(); err != nil {
		return cfg, err
	}
	cfg.Server.NodeURL = bracketIPv6Host(cfg.Server.NodeURL)
	if err := cfg.Validate(); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// bracketIPv6Host puts brackets around a bare IPv6 host in an http(s) URL
// ("http://fd00::5:8080" becomes "http://[fd00::5]:8080"). The Helm chart
// builds server.node_url from the pod IP, and on an IPv6 cluster that is
// a bare IPv6 address, which url.Parse rejects. The last colon is the
// port separator only when the URL then has a numeric port; anything else
// is returned unchanged for Validate to judge.
func bracketIPv6Host(raw string) string {
	scheme, rest, ok := strings.Cut(raw, "://")
	if !ok || (scheme != "http" && scheme != "https") {
		return raw
	}
	hostport, path, _ := strings.Cut(rest, "/")
	if strings.Count(hostport, ":") < 2 || strings.ContainsAny(hostport, "[]@") {
		return raw
	}
	host, port := hostport, ""
	if i := strings.LastIndexByte(hostport, ':'); i > 0 {
		if p := hostport[i+1:]; p != "" && strings.Trim(p, "0123456789") == "" {
			if a, err := netip.ParseAddr(hostport[:i]); err == nil && a.Is6() {
				host, port = hostport[:i], p
			}
		}
	}
	if a, err := netip.ParseAddr(host); err != nil || !a.Is6() {
		return raw
	}
	out := scheme + "://[" + host + "]"
	if port != "" {
		out += ":" + port
	}
	if path != "" || strings.HasSuffix(rest, "/") {
		out += "/" + path
	}
	return out
}

// Validate reports configuration errors an operator must fix.
func (c *Config) Validate() error {
	var errs []error
	if c.Database.URL == "" {
		errs = append(errs, errors.New("database.url (HANGAR_DATABASE_URL) is required"))
	}
	if c.Server.Addr == "" {
		errs = append(errs, errors.New("server.addr is required"))
	}
	if u, err := url.Parse(c.Server.BaseURL); err != nil || u.Scheme == "" || u.Host == "" {
		errs = append(errs, fmt.Errorf("server.base_url %q must be an absolute URL", c.Server.BaseURL))
	}
	c.Server.BaseURL = strings.TrimSuffix(c.Server.BaseURL, "/")
	switch c.Docker.Challenge {
	case "", "bearer", "basic":
	default:
		errs = append(errs, fmt.Errorf("docker.challenge %q: want bearer or basic", c.Docker.Challenge))
	}
	if c.Log.BufferSize < 100 || c.Log.BufferSize > 100000 {
		errs = append(errs, fmt.Errorf("log.buffer_size %d: want 100 to 100000", c.Log.BufferSize))
	}
	if t := c.Server.ShutdownTimeout; t < time.Second || t > 24*time.Hour {
		errs = append(errs, fmt.Errorf("server.shutdown_timeout %s: want 1s to 24h", t))
	}
	if d := c.Server.DrainDelay; d < 0 || d > MaxDrainDelay {
		errs = append(errs, fmt.Errorf("server.drain_delay %s: want 0 to %s", d, MaxDrainDelay))
	}
	if n := c.Database.LockConns; n < 0 || n > 1024 {
		errs = append(errs, fmt.Errorf("database.lock_conns %d: want 1 to 1024 (0 = the default, 16)", n))
	}
	if n := c.Database.MaxConns; n != 0 && n < 2 {
		errs = append(errs, fmt.Errorf("database.max_conns %d: want at least 2 (schema migrations hold one connection for their lock)", n))
	}
	if len(c.Server.NodeID) > 128 {
		errs = append(errs, errors.New("server.node_id: at most 128 characters"))
	}
	errs = append(errs, c.SMTP.validate()...)
	errs = append(errs, c.Audit.Syslog.validate()...)
	if c.Server.NodeURL != "" {
		u, err := url.Parse(c.Server.NodeURL)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
			errs = append(errs, fmt.Errorf("server.node_url %q must be an http:// or https:// URL without credentials", redactURL(c.Server.NodeURL)))
		}
	}
	switch c.Storage.Kind {
	case "fs":
		if c.Storage.FS.Path == "" {
			errs = append(errs, errors.New("storage.fs.path is required for storage.kind=fs"))
		}
	case "s3":
		if c.Storage.S3.Bucket == "" {
			errs = append(errs, errors.New("storage.s3.bucket is required for storage.kind=s3"))
		}
	default:
		errs = append(errs, fmt.Errorf("storage.kind %q: want fs or s3", c.Storage.Kind))
	}
	switch {
	case c.Storage.Cache.MaxSize < 0, c.Storage.Cache.MaxSize > 0 && c.Storage.Cache.MaxSize < 64<<20:
		errs = append(errs, fmt.Errorf("storage.cache.max_size %d: want 0 (off) or at least 64 MiB", c.Storage.Cache.MaxSize))
	case c.Storage.Cache.MaxSize > 0 && c.Storage.Cache.Path == "":
		errs = append(errs, errors.New("storage.cache.path is required with storage.cache.max_size"))
	}
	if c.Storage.S3.PartSize != 0 && (c.Storage.S3.PartSize < 5<<20 || c.Storage.S3.PartSize > 5<<30) {
		errs = append(errs, fmt.Errorf("storage.s3.part_size %d: want between 5 MiB and 5 GiB", c.Storage.S3.PartSize))
	}
	if c.Storage.GC.GracePeriod <= MinGCGracePeriod {
		errs = append(errs, fmt.Errorf("storage.gc.grace_period %s must be longer than %s (the docker upload lifetime)",
			c.Storage.GC.GracePeriod, MinGCGracePeriod))
	}
	if c.Storage.GC.BatchSize <= 0 {
		errs = append(errs, errors.New("storage.gc.batch_size must be positive"))
	}
	if err := c.Auth.WithDefaults().Validate(); err != nil {
		errs = append(errs, err)
	}
	if r := c.Auth.MFA.Require; r != "" && r != auth.MFARequireNone && c.Security.SecretKey == "" {
		errs = append(errs, fmt.Errorf("auth.mfa.require %q needs security.secret_key (HANGAR_SECRET_KEY): the second-factor secrets are sealed with it", r))
	}
	if (c.Bootstrap.AdminUser == "") != (c.Bootstrap.AdminPassword == "") {
		errs = append(errs, errors.New("bootstrap.admin_user and bootstrap.admin_password must be set together"))
	}
	if c.HTTP.Proxy != "" {
		u, err := url.Parse(c.HTTP.Proxy)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5" && u.Scheme != "socks5h") {
			errs = append(errs, fmt.Errorf("http.proxy %q must be an http://, https:// or socks5:// URL", redactURL(c.HTTP.Proxy)))
		}
	}
	if d := c.HTTP.DNS; d.Cache {
		if d.TTL < time.Second || d.TTL > time.Hour {
			errs = append(errs, fmt.Errorf("http.dns.ttl %s: want 1s to 1h", d.TTL))
		}
		if d.NegativeTTL < 0 || d.NegativeTTL > 5*time.Minute {
			errs = append(errs, fmt.Errorf("http.dns.negative_ttl %s: want 0 to 5m", d.NegativeTTL))
		}
		if d.StaleTTL < 0 || d.StaleTTL > 24*time.Hour {
			errs = append(errs, fmt.Errorf("http.dns.stale_ttl %s: want 0 to 24h", d.StaleTTL))
		}
	}
	for _, cidr := range c.Server.TrustedProxies {
		if _, _, err := net.ParseCIDR(cidr); err != nil {
			if net.ParseIP(cidr) == nil {
				errs = append(errs, fmt.Errorf("server.trusted_proxies: %q is not a CIDR or IP", cidr))
			}
		}
	}
	switch strings.ToLower(c.Log.Level) {
	case "debug", "info", "warn", "error":
	default:
		errs = append(errs, fmt.Errorf("log.level %q: want debug, info, warn or error", c.Log.Level))
	}
	if c.Log.Format != "json" && c.Log.Format != "text" {
		errs = append(errs, fmt.Errorf("log.format %q: want json or text", c.Log.Format))
	}
	errs = append(errs, c.Metrics.validate()...)
	errs = append(errs, c.Security.validate()...)
	errs = append(errs, c.devKeys()...)
	switch c.UI.ReadmeImages = strings.ToLower(strings.TrimSpace(c.UI.ReadmeImages)); c.UI.ReadmeImages {
	case "":
		c.UI.ReadmeImages = "proxy"
	case "proxy", "direct", "off":
	default:
		errs = append(errs, fmt.Errorf("ui.readme_images %q: want proxy, direct or off", c.UI.ReadmeImages))
	}
	if w := c.Scanning.InUseWindow; w < 24*time.Hour || w > 90*24*time.Hour {
		errs = append(errs, fmt.Errorf("scanning.in_use_window %s must be between 24h and 2160h (90 days)", w))
	}
	switch c.Scanning.OSV.Source {
	case "", OSVSourceAPI, OSVSourceOffline:
	default:
		errs = append(errs, fmt.Errorf("scanning.osv.source %q: want api or offline", c.Scanning.OSV.Source))
	}
	if c.Scanning.Enabled && c.Scanning.OSV.Source != OSVSourceOffline {
		if u, err := url.Parse(c.Scanning.OSV.URL); err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			errs = append(errs, fmt.Errorf("scanning.osv.url %q must be an http:// or https:// URL", redactURL(c.Scanning.OSV.URL)))
		}
	}
	if c.Scanning.Enabled {
		if c.Scanning.RescanInterval < time.Hour {
			errs = append(errs, fmt.Errorf("scanning.rescan_interval %s must be at least 1h", c.Scanning.RescanInterval))
		}
	}
	errs = append(errs, c.Scanner.validate()...)
	if t := c.Observability.Tracing; t.Enabled {
		if u, err := url.Parse(t.Endpoint); err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			errs = append(errs, fmt.Errorf("observability.tracing.endpoint %q must be an http:// or https:// URL when tracing is enabled",
				redactURL(t.Endpoint)))
		}
	}
	if r := c.Observability.Tracing.SampleRatio; r < 0 || r > 1 {
		errs = append(errs, fmt.Errorf("observability.tracing.sample_ratio %v: want 0 to 1", r))
	}
	if r := c.Observability.AccessLog.SampleRatio; r < 0 || r > 1 {
		errs = append(errs, fmt.Errorf("observability.access_log.sample_ratio %v: want 0 to 1", r))
	}
	for _, r := range []struct {
		key string
		d   time.Duration
	}{{"audit.retention", c.Audit.Retention}, {"tasks.run_retention", c.Tasks.RunRetention}} {
		if r.d != 0 && r.d < MinRetention {
			errs = append(errs, fmt.Errorf("%s %s: want 0 (keep everything) or at least %s", r.key, r.d, MinRetention))
		}
	}
	return errors.Join(errs...)
}

// ApplyEnv overrides fields of cfg from environment variables found by lookup.
func ApplyEnv(cfg *Config, lookup func(string) (string, bool)) error {
	var errs []error
	walk(reflect.ValueOf(cfg).Elem(), EnvPrefix, func(name string, v reflect.Value) {
		raw, ok := lookup(name)
		if !ok {
			return
		}
		if err := setValue(v, raw); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	})
	applySecretKeyAlias(cfg, lookup)
	return errors.Join(errs...)
}

// EnvVars lists every supported environment variable name, for docs and tests.
func EnvVars() []string {
	var out []string
	cfg := Default()
	walk(reflect.ValueOf(&cfg).Elem(), EnvPrefix, func(name string, _ reflect.Value) { out = append(out, name) })
	return out
}

var durationType = reflect.TypeFor[time.Duration]()

// walk calls fn with the environment variable name of every leaf setting.
func walk(v reflect.Value, prefix string, fn func(string, reflect.Value)) {
	walkPath(v, nil, func(path []string, fv reflect.Value) {
		fn(prefix+strings.ToUpper(strings.Join(path, "_")), fv)
	})
}

// walkPath calls fn with the YAML path of every leaf setting.
func walkPath(v reflect.Value, path []string, fn func([]string, reflect.Value)) {
	t := v.Type()
	for i := range t.NumField() {
		f := t.Field(i)
		tag, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if tag == "" || tag == "-" {
			continue
		}
		p := append(slices.Clip(path), tag)
		fv := v.Field(i)
		if fv.Kind() == reflect.Struct && fv.Type() != durationType {
			walkPath(fv, p, fn)
			continue
		}
		fn(p, fv)
	}
}

func setValue(v reflect.Value, raw string) error {
	if v.Type() == durationType {
		d, err := time.ParseDuration(raw)
		if err != nil {
			return err
		}
		v.SetInt(int64(d))
		return nil
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString(raw)
	case reflect.Bool:
		b, err := strconv.ParseBool(raw)
		if err != nil {
			return err
		}
		v.SetBool(b)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, err := strconv.ParseInt(raw, 10, v.Type().Bits())
		if err != nil {
			return err
		}
		v.SetInt(n)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, err := strconv.ParseUint(raw, 10, v.Type().Bits())
		if err != nil {
			return err
		}
		v.SetUint(n)
	case reflect.Float32, reflect.Float64:
		n, err := strconv.ParseFloat(raw, v.Type().Bits())
		if err != nil {
			return err
		}
		v.SetFloat(n)
	case reflect.Map:
		// Maps (auth.*.group_roles) are JSON objects:
		// HANGAR_AUTH_OIDC_GROUP_ROLES='{"hangar-admins":["Admin"]}'.
		m := reflect.New(v.Type())
		if err := json.Unmarshal([]byte(raw), m.Interface()); err != nil {
			return fmt.Errorf("want a JSON object: %w", err)
		}
		v.Set(m.Elem())
	case reflect.Slice:
		if v.Type().Elem().Kind() != reflect.String {
			return fmt.Errorf("unsupported slice type %s", v.Type())
		}
		var items []string
		for s := range strings.SplitSeq(raw, ",") {
			if s = strings.TrimSpace(s); s != "" {
				items = append(items, s)
			}
		}
		v.Set(reflect.ValueOf(items))
	default:
		return fmt.Errorf("unsupported type %s", v.Type())
	}
	return nil
}

// Redacted returns a copy safe to log: secrets and URL passwords masked.
func (c Config) Redacted() Config {
	for _, p := range []*string{&c.Storage.S3.SecretAccessKey, &c.Storage.S3.SessionToken, &c.Docker.TokenKey, &c.Bootstrap.AdminPassword,
		&c.Auth.OIDC.ClientSecret, &c.Auth.LDAP.BindPassword, &c.Metrics.BearerToken, &c.Metrics.Password,
		&c.Scanner.TrivyToken, &c.Scanner.AdapterToken, &c.SMTP.Password, &c.Vault.Token, &c.Vault.SecretID} {
		if *p != "" {
			*p = "REDACTED"
		}
	}
	if c.HTTP.ProxyPassword != "" {
		c.HTTP.ProxyPassword = "REDACTED"
	}
	c.HTTP.Proxy = redactURL(c.HTTP.Proxy)
	c.Database.URL = redactURL(c.Database.URL)
	c.NATS.URL = redactURL(c.NATS.URL)
	c.Security = c.Security.redacted()
	c.Observability.Tracing.Endpoint = redactURL(c.Observability.Tracing.Endpoint)
	return c
}

func redactURL(s string) string {
	u, err := url.Parse(s)
	if err != nil || u.User == nil {
		return s
	}
	if _, ok := u.User.Password(); ok {
		u.User = url.UserPassword(u.User.Username(), "REDACTED")
	}
	return u.String()
}

func (m *SMTP) validate() []error {
	if m.Host == "" {
		return nil
	}
	var errs []error
	if m.Port == 0 {
		m.Port = 587
	}
	if m.Port < 1 || m.Port > 65535 {
		errs = append(errs, fmt.Errorf("smtp.port %d: want 1 to 65535", m.Port))
	}
	switch m.TLS {
	case "":
		m.TLS = SMTPStartTLS
	case SMTPStartTLS, SMTPTLS, SMTPNone:
	default:
		errs = append(errs, fmt.Errorf("smtp.tls %q: want starttls, tls or none", m.TLS))
	}
	if _, err := mail.ParseAddress(m.From); err != nil {
		errs = append(errs, fmt.Errorf("smtp.from %q: want an address such as \"Hangar <hangar@example.com>\"", m.From))
	}
	if (m.Username == "") != (m.Password == "") {
		errs = append(errs, errors.New("smtp.username and smtp.password: set both, or neither"))
	}
	return errs
}

// SyslogFacilities are the RFC 5424 facility names and numbers.
var SyslogFacilities = map[string]int{
	"kern": 0, "user": 1, "mail": 2, "daemon": 3, "auth": 4, "syslog": 5, "lpr": 6, "news": 7, "uucp": 8, "cron": 9,
	"authpriv": 10, "ftp": 11, "ntp": 12, "security": 13, "console": 14, "solaris-cron": 15,
	"local0": 16, "local1": 17, "local2": 18, "local3": 19, "local4": 20, "local5": 21, "local6": 22, "local7": 23,
}

// FacilityNumber is the facility's number: a name or 0 to 23.
func (a AuditSyslog) FacilityNumber() (int, bool) {
	if a.Facility == "" {
		return SyslogFacilities["local0"], true
	}
	if n, ok := SyslogFacilities[strings.ToLower(a.Facility)]; ok {
		return n, true
	}
	n, err := strconv.Atoi(a.Facility)
	return n, err == nil && n >= 0 && n <= 23
}

func (a *AuditSyslog) validate() []error {
	if a.Address == "" {
		return nil
	}
	var errs []error
	u, err := url.Parse(a.Address)
	if err != nil || u.Host == "" || u.Port() == "" || (u.Scheme != "udp" && u.Scheme != "tcp" && u.Scheme != "tls") || u.Path != "" {
		errs = append(errs, fmt.Errorf("audit.syslog.address %q: want udp://host:514, tcp://host:514 or tls://host:6514", a.Address))
	}
	if _, ok := a.FacilityNumber(); !ok {
		errs = append(errs, fmt.Errorf("audit.syslog.facility %q: want a name such as local0 or authpriv, or 0 to 23", a.Facility))
	}
	if a.AppName == "" {
		a.AppName = "hangar"
	}
	if len(a.AppName) > 48 || strings.ContainsFunc(a.AppName, func(r rune) bool { return r <= ' ' || r > '~' }) {
		errs = append(errs, fmt.Errorf("audit.syslog.app_name %q: 1 to 48 printable ASCII characters", a.AppName))
	}
	switch a.Framing {
	case "":
		a.Framing = "octet-counting"
	case "octet-counting", "newline":
	default:
		errs = append(errs, fmt.Errorf("audit.syslog.framing %q: want octet-counting or newline", a.Framing))
	}
	if a.QueueSize == 0 {
		a.QueueSize = 10000
	}
	if a.QueueSize < 100 || a.QueueSize > 1000000 {
		errs = append(errs, fmt.Errorf("audit.syslog.queue_size %d: want 100 to 1000000", a.QueueSize))
	}
	return errs
}
