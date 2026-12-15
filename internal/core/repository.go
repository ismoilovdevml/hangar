package core

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// RepoType is how a repository gets its content.
type RepoType string

const (
	// RepoHosted: clients publish into it.
	RepoHosted RepoType = "hosted"
	// RepoProxy: fetches from a remote on demand and caches.
	RepoProxy RepoType = "proxy"
	// RepoGroup: an ordered list of member repositories of the same format behind one URL.
	RepoGroup RepoType = "group"
)

// Valid reports whether t is one of the known types.
func (t RepoType) Valid() bool {
	return t == RepoHosted || t == RepoProxy || t == RepoGroup
}

// WritePolicy controls publishing into a hosted repository.
type WritePolicy string

const (
	// WriteAllow: publish and overwrite freely.
	WriteAllow WritePolicy = "allow"
	// WriteAllowOnce: a path can be written once; re-uploading identical bytes
	// is accepted (idempotent), different bytes are rejected with ErrWriteDenied.
	// Assets of kind AssetMetadata are exempt (formats regenerate them).
	WriteAllowOnce WritePolicy = "allow_once"
	// WriteDeny: read-only.
	WriteDeny WritePolicy = "deny"
)

// Valid reports whether p is one of the known policies.
func (p WritePolicy) Valid() bool {
	return p == WriteAllow || p == WriteAllowOnce || p == WriteDeny
}

// DefaultWritePolicy is the policy a new hosted repository of format gets
// when none is given: allow_once, so a published release cannot be replaced
// by different bytes. Docker is the exception: a tag is a mutable pointer
// (latest, a branch name) that clients expect to move, and image content is
// addressed by digest anyway.
func DefaultWritePolicy(format string) WritePolicy {
	if format == "docker" {
		return WriteAllow
	}
	return WriteAllowOnce
}

var repoNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,62}$`)

// ValidateRepositoryName enforces the repository naming rule `^[a-z0-9][a-z0-9-]{1,62}$`.
func ValidateRepositoryName(name string) error {
	if !repoNameRE.MatchString(name) {
		return fmt.Errorf("repository name %q must match %s: %w", name, repoNameRE.String(), ErrInvalid)
	}
	return nil
}

// DefaultBlobStore is the name of the blob store built from the storage
// section of the configuration. A hosted or proxy repository created without
// a blob store uses it.
const DefaultBlobStore = "default"

// Repository is a named container of one format and one type.
type Repository struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Format      string     `json:"format"` // Format.Name() of the handler, e.g. "npm"
	Type        RepoType   `json:"type"`
	Description string     `json:"description,omitempty"`
	BlobStore   string     `json:"blob_store,omitempty"` // blob store name; empty for groups
	Online      bool       `json:"online"`
	Config      RepoConfig `json:"config"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

// RepoConfig is the type- and format-specific configuration of a repository.
// Exactly one of Hosted, Proxy, Group is set, matching Repository.Type.
type RepoConfig struct {
	Hosted *HostedConfig `json:"hosted,omitempty" yaml:"hosted,omitempty"`
	Proxy  *ProxyConfig  `json:"proxy,omitempty" yaml:"proxy,omitempty"`
	Group  *GroupConfig  `json:"group,omitempty" yaml:"group,omitempty"`

	// AnonymousRead lets unauthenticated principals read (repo:<name>:read).
	AnonymousRead bool `json:"anonymous_read" yaml:"anonymous_read"`
	// ScanOnArrival enqueues a vulnerability scan for every published component.
	ScanOnArrival bool `json:"scan_on_arrival" yaml:"scan_on_arrival"`
	// QuarantineCritical blocks components with critical findings.
	QuarantineCritical bool `json:"quarantine_critical" yaml:"quarantine_critical"`
	// Scanning holds further vulnerability scanning settings.
	Scanning *ScanningConfig `json:"scanning,omitempty" yaml:"scanning,omitempty"`
	// LicensePolicy quarantines versions whose licenses it does not accept.
	LicensePolicy *LicensePolicy `json:"license_policy,omitempty" yaml:"license_policy,omitempty"`
	// Connector optionally exposes the repository on its own host name or port.
	Connector *ConnectorConfig `json:"connector,omitempty" yaml:"connector,omitempty"`
	// CleanupPolicies lists cleanup policy names applied to this repository.
	CleanupPolicies []string `json:"cleanup_policies,omitempty" yaml:"cleanup_policies,omitempty"`
	// Routing restricts which package names a proxy fetches and serves, or
	// which group member serves which names (dependency confusion guard).
	Routing *RoutingRules `json:"routing,omitempty" yaml:"routing,omitempty"`

	// Format holds format-specific settings (e.g. Maven version policy). Its
	// shape is owned by the format package, which validates it in
	// Format.Validate and reads it with DecodeFormat.
	Format map[string]any `json:"format,omitempty" yaml:"format,omitempty"`
}

// DecodeFormat decodes the format-specific settings into v (a pointer to the
// format's own config struct, with json tags).
func (c RepoConfig) DecodeFormat(v any) error {
	if len(c.Format) == 0 {
		return nil
	}
	b, err := json.Marshal(c.Format)
	if err != nil {
		return fmt.Errorf("encode format config: %w", err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("decode format config: %w: %w", err, ErrInvalid)
	}
	return nil
}

// HostedConfig configures a hosted repository.
type HostedConfig struct {
	WritePolicy WritePolicy `json:"write_policy" yaml:"write_policy"`
	// QuotaBytes caps the repository's stored size: a publish that would
	// take it over fails with ErrQuotaExceeded. 0 = no quota.
	QuotaBytes int64 `json:"quota_bytes,omitempty" yaml:"quota_bytes,omitempty"`
	// PromotionApproval makes a promotion into the repository a request
	// that a second person approves (four eyes) before anything is copied.
	PromotionApproval bool `json:"promotion_approval,omitempty" yaml:"promotion_approval,omitempty"`
}

// ProxyConfig configures a proxy repository.
type ProxyConfig struct {
	// RemoteURL is the upstream base URL, e.g. https://registry.npmjs.org.
	RemoteURL string `json:"remote_url" yaml:"remote_url"`
	// MetadataTTL: how long index/metadata documents (packuments, maven-metadata.xml,
	// tag lists) are served from cache before revalidating upstream.
	MetadataTTL Duration `json:"metadata_ttl" yaml:"metadata_ttl"`
	// ContentTTL: how long immutable content is trusted; zero means forever.
	ContentTTL Duration `json:"content_ttl" yaml:"content_ttl"`
	// NegativeCacheTTL: how long a 404 from upstream is remembered.
	NegativeCacheTTL Duration `json:"negative_cache_ttl" yaml:"negative_cache_ttl"`
	// Auth for the remote; secrets are stored encrypted and never returned by the API.
	Auth *UpstreamAuth `json:"auth,omitempty" yaml:"auth,omitempty"`
	// HTTP tunes the outbound client for this remote (proxy, TLS, timeouts);
	// zero values inherit the server-wide http.* configuration.
	HTTP UpstreamHTTP `json:"http,omitzero" yaml:"http,omitempty"`
	// Offline after this many consecutive failures, for CircuitOpenFor.
	CircuitFailures int      `json:"circuit_failures,omitempty" yaml:"circuit_failures,omitempty"`
	CircuitOpenFor  Duration `json:"circuit_open_for,omitempty" yaml:"circuit_open_for,omitempty"`
	// RelatedHosts lists other hosts the remote links to that may be fetched
	// on its behalf (UpstreamRequest.URL): tarball or file CDNs, API hosts.
	// Entries are host names, host:port, or domain suffixes starting with a
	// dot (".example.org" matches its subdomains); see MatchHost. Formats add
	// their own defaults (PyPI's files.pythonhosted.org, the hosts a NuGet
	// service index names). The remote's credentials are never sent there.
	RelatedHosts []string `json:"related_hosts,omitempty" yaml:"related_hosts,omitempty"`
	// Offline switches the repository to offline mode: the remote is never
	// contacted, cached content is served (also when stale) and anything
	// not cached answers 404. Unlike Repository.Online=false, which takes
	// the whole repository out of service, an offline proxy keeps serving
	// its cache (air-gapped sites, planned remote outages).
	Offline bool `json:"offline,omitempty" yaml:"offline,omitempty"`
	// MaxConcurrentRequests bounds the requests in flight to the remote and
	// its related hosts, counting each until its body is read; further
	// requests wait. 0 = unlimited.
	MaxConcurrentRequests int `json:"max_concurrent_requests,omitempty" yaml:"max_concurrent_requests,omitempty"`
}

// MatchHost reports whether host (a URL's host, optionally with port)
// matches one of patterns: a host name or host:port compared
// case-insensitively, or a ".suffix" matching that domain's subdomains.
// A pattern without a port matches the host on any port.
func MatchHost(patterns []string, host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	bare := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		bare = strings.TrimSuffix(h, ".")
	}
	for _, p := range patterns {
		p = strings.ToLower(strings.TrimSpace(p))
		switch {
		case p == "":
		case strings.HasPrefix(p, "."):
			if strings.HasSuffix(bare, p) && len(bare) > len(p) {
				return true
			}
		case p == host || p == bare:
			return true
		}
	}
	return false
}

// validateTuning checks related hosts and the numeric limits.
func (c *ProxyConfig) validateTuning() error {
	for _, h := range c.RelatedHosts {
		if err := ValidateHostPattern(h); err != nil {
			return fmt.Errorf("related_hosts: %w", err)
		}
	}
	switch {
	case c.MaxConcurrentRequests < 0:
		return fmt.Errorf("max_concurrent_requests must not be negative: %w", ErrInvalid)
	case c.HTTP.MaxConnsPerHost < 0 || c.HTTP.MaxIdleConnsPerHost < 0:
		return fmt.Errorf("http connection limits must not be negative: %w", ErrInvalid)
	case c.HTTP.ConnectTimeout < 0 || c.HTTP.ReadTimeout < 0 || c.HTTP.BodyTimeout < 0:
		return fmt.Errorf("http timeouts must not be negative: %w", ErrInvalid)
	}
	return nil
}

// ValidateHostPattern checks one RelatedHosts entry.
func ValidateHostPattern(p string) error {
	if strings.ContainsAny(p, "/?#@ *") {
		return fmt.Errorf("host %q: want a host name, host:port or .domain: %w", p, ErrInvalid)
	}
	h := strings.TrimPrefix(p, ".")
	if hn, port, err := net.SplitHostPort(h); err == nil && !strings.HasPrefix(p, ".") {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("host %q: bad port: %w", p, ErrInvalid)
		}
		h = hn
	}
	if h == "" || strings.ContainsAny(h, "/?#@ *:") || strings.HasPrefix(h, ".") {
		return fmt.Errorf("host %q: want a host name, host:port or .domain: %w", p, ErrInvalid)
	}
	return nil
}

// Upstream auth kinds.
const (
	UpstreamAuthBasic  = "basic"  // Username + Password
	UpstreamAuthBearer = "bearer" // Token as "Authorization: Bearer <token>"
	UpstreamAuthHeader = "header" // Token in the header named HeaderName (e.g. "Private-Token", "X-Api-Key")
)

// UpstreamAuth holds credentials for a proxy remote. They are sent only to the
// remote's own host, never to redirect targets (CDNs) or the outbound proxy.
type UpstreamAuth struct {
	Kind       string `json:"kind" yaml:"kind"`
	Username   string `json:"username,omitempty" yaml:"username,omitempty"`
	Password   string `json:"password,omitempty" yaml:"password,omitempty"` // never logged; encrypted at rest
	Token      string `json:"token,omitempty" yaml:"token,omitempty"`
	HeaderName string `json:"header_name,omitempty" yaml:"header_name,omitempty"`
}

// Validate checks that the fields required by Kind are present.
func (a *UpstreamAuth) Validate() error {
	switch a.Kind {
	case UpstreamAuthBasic:
		if a.Username == "" {
			return fmt.Errorf("upstream auth basic: username required: %w", ErrInvalid)
		}
	case UpstreamAuthBearer:
		if a.Token == "" {
			return fmt.Errorf("upstream auth bearer: token required: %w", ErrInvalid)
		}
	case UpstreamAuthHeader:
		if a.Token == "" || a.HeaderName == "" {
			return fmt.Errorf("upstream auth header: headerName and token required: %w", ErrInvalid)
		}
	default:
		return fmt.Errorf("upstream auth kind %q: want basic, bearer or header: %w", a.Kind, ErrInvalid)
	}
	return nil
}

// Outbound proxy modes for UpstreamHTTP.Proxy (anything else is a proxy URL).
const (
	ProxyInherit = "inherit" // server-wide http.proxy / HTTP(S)_PROXY settings (default)
	ProxyNone    = "none"    // connect directly
)

// UpstreamHTTP tunes the outbound HTTP client of one proxy repository. Zero
// values inherit the server-wide http.* configuration.
type UpstreamHTTP struct {
	// Proxy is "" or "inherit" (server-wide settings, honouring no_proxy),
	// "none" (direct), or a proxy URL: http://, https:// or socks5://, with
	// optional user:password@ (stored encrypted, never returned by the API).
	Proxy string `json:"proxy,omitempty" yaml:"proxy,omitempty"`
	// ProxyName selects a named outbound proxy (GET /proxies) instead; Proxy
	// must then be empty or "inherit".
	ProxyName string `json:"proxy_name,omitempty" yaml:"proxy_name,omitempty"`
	// CABundle is PEM certificates trusted for this remote in addition to the
	// system roots and http.ca_file (corporate TLS-inspecting proxies, private CAs).
	CABundle string `json:"ca_bundle,omitempty" yaml:"ca_bundle,omitempty"`
	// InsecureSkipVerify disables TLS verification for this remote. Audited; avoid.
	InsecureSkipVerify bool `json:"insecure_skip_verify,omitempty" yaml:"insecure_skip_verify,omitempty"`
	// ConnectTimeout bounds TCP connect + TLS handshake; ReadTimeout bounds the
	// wait for response headers. Body transfer has no overall limit (large
	// blobs stream for minutes) but BodyTimeout bounds each wait for more
	// body bytes: a transfer that stalls that long is aborted or, when the
	// remote supports ranges, resumed.
	ConnectTimeout Duration `json:"connect_timeout,omitempty" yaml:"connect_timeout,omitempty"`
	ReadTimeout    Duration `json:"read_timeout,omitempty" yaml:"read_timeout,omitempty"`
	BodyTimeout    Duration `json:"body_timeout,omitempty" yaml:"body_timeout,omitempty"`
	// MaxConnsPerHost caps connections (idle and active) per remote host;
	// 0 = unlimited. MaxIdleConnsPerHost overrides the server-wide
	// http.max_idle_conns_per_host keep-alive pool size.
	MaxConnsPerHost     int `json:"max_conns_per_host,omitempty" yaml:"max_conns_per_host,omitempty"`
	MaxIdleConnsPerHost int `json:"max_idle_conns_per_host,omitempty" yaml:"max_idle_conns_per_host,omitempty"`
	// DisableHTTP2 speaks HTTP/1.1 only, for remotes or TLS-inspecting
	// proxies with broken HTTP/2.
	DisableHTTP2 bool `json:"disable_http2,omitempty" yaml:"disable_http2,omitempty"`
}

// ValidateProxy checks the Proxy and ProxyName field syntax.
func (h UpstreamHTTP) ValidateProxy() error {
	if h.ProxyName != "" {
		if !ValidProxyName(h.ProxyName) {
			return fmt.Errorf("proxy_name %q: want lower-case letters, digits, '.', '_' or '-': %w", h.ProxyName, ErrInvalid)
		}
		if h.Proxy != "" && h.Proxy != ProxyInherit {
			return fmt.Errorf("proxy and proxy_name cannot both be set: %w", ErrInvalid)
		}
		return nil
	}
	switch h.Proxy {
	case "", ProxyInherit, ProxyNone:
		return nil
	}
	u, err := url.Parse(h.Proxy)
	if err != nil || u.Host == "" {
		return fmt.Errorf("proxy %q: want inherit, none or a proxy URL: %w", RedactURL(h.Proxy), ErrInvalid)
	}
	switch u.Scheme {
	case "http", "https", "socks5", "socks5h":
		return nil
	}
	return fmt.Errorf("proxy scheme %q: want http, https or socks5: %w", u.Scheme, ErrInvalid)
}

// ValidProxyName reports whether name may name an outbound proxy: 1 to 63
// lower-case letters, digits, '.', '_' or '-', starting with a letter or
// digit.
func ValidProxyName(name string) bool {
	if name == "" || len(name) > 63 {
		return false
	}
	for i, c := range name {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case i > 0 && (c == '.' || c == '_' || c == '-'):
		default:
			return false
		}
	}
	return true
}

// RedactURL replaces the password in a URL with "REDACTED", for logs and API responses.
func RedactURL(s string) string {
	u, err := url.Parse(s)
	if err != nil || u.User == nil {
		return s
	}
	if _, ok := u.User.Password(); ok {
		u.User = url.UserPassword(u.User.Username(), "REDACTED")
	}
	return u.String()
}

// ConnectorConfig gives a repository its own entry point, for clients that
// cannot address a repository by path. OCI clients only speak /v2/ at a host
// root, so a Docker repository is reached either through a dedicated port or
// a dedicated host name (cr.example.com) routed to Hangar by DNS/reverse proxy.
type ConnectorConfig struct {
	// Host is a virtual host name; requests whose effective Host (after trusted
	// X-Forwarded-Host) equals it are served by this repository.
	Host string `json:"host,omitempty" yaml:"host,omitempty"`
	// HTTPPort opens an extra plain-HTTP listener serving only this repository
	// (TLS terminated in front). 0 = none.
	HTTPPort int `json:"http_port,omitempty" yaml:"http_port,omitempty"`
}

// GroupConfig configures a group repository.
type GroupConfig struct {
	// Members are repository names, resolved in this order.
	Members []string `json:"members" yaml:"members"`
	// WriteMember is the hosted member that receives writes sent to the group
	// (formats that publish through a group: docker, npm, maven, pypi, nuget,
	// go, cargo, helm, composer, rubygems, ansible, mcp, apt, rpm). Empty =
	// read-only.
	WriteMember string `json:"write_member,omitempty" yaml:"write_member,omitempty"`
}

// WritePolicy returns the effective write policy: the hosted policy, or
// WriteDeny for proxy and group repositories.
func (r *Repository) WritePolicy() WritePolicy {
	if r.Type == RepoHosted && r.Config.Hosted != nil && r.Config.Hosted.WritePolicy != "" {
		return r.Config.Hosted.WritePolicy
	}
	if r.Type == RepoHosted {
		return WriteAllow
	}
	return WriteDeny
}

// QuotaBytes is the hosted repository's size cap; 0 = none.
func (r *Repository) QuotaBytes() int64 {
	if r.Type == RepoHosted && r.Config.Hosted != nil {
		return r.Config.Hosted.QuotaBytes
	}
	return 0
}

// Validate checks the format-independent rules. Format-specific rules are
// checked by Format.Validate.
func (r *Repository) Validate() error {
	if err := ValidateRepositoryName(r.Name); err != nil {
		return err
	}
	if r.Format == "" {
		return fmt.Errorf("repository %q: format is required: %w", r.Name, ErrInvalid)
	}
	if !r.Type.Valid() {
		return fmt.Errorf("repository %q: unknown type %q: %w", r.Name, r.Type, ErrInvalid)
	}
	switch r.Type {
	case RepoHosted:
		if r.Config.Hosted != nil && r.Config.Hosted.WritePolicy != "" && !r.Config.Hosted.WritePolicy.Valid() {
			return fmt.Errorf("repository %q: unknown write policy %q: %w", r.Name, r.Config.Hosted.WritePolicy, ErrInvalid)
		}
		if r.Config.Hosted != nil && r.Config.Hosted.QuotaBytes < 0 {
			return fmt.Errorf("repository %q: quota_bytes must not be negative: %w", r.Name, ErrInvalid)
		}
	case RepoProxy:
		if r.Config.Proxy == nil || r.Config.Proxy.RemoteURL == "" {
			return fmt.Errorf("repository %q: proxy requires remoteUrl: %w", r.Name, ErrInvalid)
		}
		if u, err := url.Parse(r.Config.Proxy.RemoteURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("repository %q: remoteUrl must be an absolute http(s) URL: %w", r.Name, ErrInvalid)
		}
		if err := r.Config.Proxy.HTTP.ValidateProxy(); err != nil {
			return fmt.Errorf("repository %q: %w", r.Name, err)
		}
		if a := r.Config.Proxy.Auth; a != nil {
			if err := a.Validate(); err != nil {
				return fmt.Errorf("repository %q: %w", r.Name, err)
			}
		}
		if err := r.Config.Proxy.validateTuning(); err != nil {
			return fmt.Errorf("repository %q: %w", r.Name, err)
		}
	case RepoGroup:
		if r.Config.Group == nil || len(r.Config.Group.Members) == 0 {
			return fmt.Errorf("repository %q: group requires at least one member: %w", r.Name, ErrInvalid)
		}
	}
	if err := r.Config.Scanning.validate(r.Format); err != nil {
		return fmt.Errorf("repository %q: %w", r.Name, err)
	}
	if err := r.Config.LicensePolicy.Validate(); err != nil {
		return fmt.Errorf("repository %q: %w", r.Name, err)
	}
	if c := r.Config.Connector; c != nil && (c.HTTPPort < 0 || c.HTTPPort > 65535) {
		return fmt.Errorf("repository %q: connector http_port out of range: %w", r.Name, ErrInvalid)
	}
	if r.Type != RepoGroup && r.BlobStore == "" {
		return fmt.Errorf("repository %q: blob_store is required: %w", r.Name, ErrInvalid)
	}
	if err := r.validateRouting(); err != nil {
		return fmt.Errorf("repository %q: %w", r.Name, err)
	}
	return nil
}

// Duration is a time.Duration that encodes as a Go duration string ("24h", "90s")
// in JSON and YAML, so repository config round-trips through config-as-code.
type Duration time.Duration

// D returns the value as a time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

// MarshalText implements encoding.TextMarshaler.
func (d Duration) MarshalText() ([]byte, error) { return []byte(time.Duration(d).String()), nil }

// UnmarshalText implements encoding.TextUnmarshaler.
func (d *Duration) UnmarshalText(b []byte) error {
	if len(b) == 0 {
		*d = 0
		return nil
	}
	v, err := time.ParseDuration(string(b))
	if err != nil {
		return fmt.Errorf("duration %q: %w", string(b), ErrInvalid)
	}
	*d = Duration(v)
	return nil
}
