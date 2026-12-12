package core

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

// BlobStore stores content-addressed bytes. Implementations: storage/fs, storage/s3.
//
// Put streams r to temporary storage while hashing it, then commits it under
// its sha256 digest; if a blob with that digest already exists the new bytes are
// discarded (deduplication). Put never buffers the whole blob in memory.
// A blob that no asset references is garbage and is reclaimed by GC; callers
// that reject content after Put (e.g. digest mismatch) simply drop the digest.
type BlobStore interface {
	Put(ctx context.Context, r io.Reader) (Digest, int64, error)
	// Get opens the blob for reading. ErrNotFound if absent.
	Get(ctx context.Context, d Digest) (io.ReadSeekCloser, error)
	// Stat returns size and creation time. ErrNotFound if absent.
	Stat(ctx context.Context, d Digest) (BlobInfo, error)
	// Delete removes the blob. Only GC and compaction call it. ErrNotFound if absent.
	Delete(ctx context.Context, d Digest) error
}

// BlobStores resolves the blob store that holds a repository's content.
type BlobStores interface {
	// ForRepository returns the store for repo (repo.BlobStore). Groups have
	// no store of their own: resolve the member first.
	ForRepository(ctx context.Context, repo *Repository) (BlobStore, error)
}

// Format is one package format (docker, npm, maven, raw, ...). Implementations
// live in internal/formats/<name> and are registered in internal/formats.
type Format interface {
	// Name is the stable identifier stored in repositories.format: "docker", "npm", ...
	Name() string
	// Mount registers the protocol routes for repositories of this format.
	// r is served under /repository/{repo}/ with paths relative to the
	// repository root: a request for /repository/npm-hosted/@acme%2fui reaches
	// the route "/{name}" on r. Before any route runs, the dispatcher has
	// resolved the repository (RepositoryFrom(ctx)), checked that its format is
	// this one and that it is online. Mount is called once at startup.
	Mount(r chi.Router, deps Deps)
	// Validate checks format-specific repository config (Repository.Config.Format,
	// supported types). Called by RepositoryService on create and update.
	Validate(repo *Repository) error
	// Coordinates renders an asset's component coordinates for the UI and search.
	Coordinates(asset *Asset) Coordinates
}

// RootMounter is implemented by formats whose clients require routes outside
// /repository/{repo}/ — OCI clients only talk to /v2/ at the host root.
// MountRoot receives the top-level router; the format must then resolve the
// repository itself (e.g. from the first path segment or the Host header).
type RootMounter interface {
	MountRoot(r chi.Router, deps Deps)
}

// Promoter is implemented by formats whose versions need more than their
// component's own assets to be promoted (copied to another repository of
// the same format, see the promote service), or whose repository metadata
// must learn about a version that arrived that way.
type Promoter interface {
	// PromotionAssets returns the assets besides the component's own that
	// the version needs in the target, as stored in src: a Docker tag's
	// manifest by digest, its child manifests, layers, config and
	// referrers. They are published to the target without a component,
	// under the same paths.
	PromotionAssets(ctx context.Context, deps Deps, src *Repository, c *Component) ([]*Asset, error)
	// Promoted runs after the version was published to dst: npm records it
	// in the package's dist-tags and times, Maven regenerates
	// maven-metadata.xml.
	Promoted(ctx context.Context, deps Deps, dst *Repository, c *Component) error
}

// Challenger is implemented by formats whose clients expect the format's own
// 401 answer. A request to a repository that carries Basic or Bearer
// credentials which fail authentication answers 401 on every route, public
// ones included (a service index, a signing key), before any route runs, so
// clients report the bad credentials instead of failing later. The dispatcher
// calls Challenge to write that answer; err wraps ErrUnauthenticated. Formats
// without it answer a JSON error with a Basic challenge.
type Challenger interface {
	Challenge(w http.ResponseWriter, r *http.Request, deps Deps, err error)
}

// Conditional carries validators for conditional upstream requests.
type Conditional struct {
	ETag         string
	LastModified time.Time
}

// UpstreamRequest is a request to a proxy repository's remote.
type UpstreamRequest struct {
	// Method is GET (default), HEAD, or POST for a read-only query that
	// carries Body (npm's audit endpoints). POST requests are never
	// collapsed with others nor negatively cached; they are retried like
	// GET, so they must be idempotent.
	Method string
	// Path is relative to ProxyConfig.RemoteURL, e.g. "lodash" or "v2/library/nginx/manifests/1.27".
	Path string
	// URL, when set, is an absolute http(s) URL requested instead of Path:
	// a resource the remote links to, such as a PyPI file on
	// files.pythonhosted.org or nuget.org's search service. Its host must be
	// the remote's own host or match ProxyConfig.RelatedHosts or RelatedHosts
	// below (see MatchHost); anything else fails with ErrInvalid. Related
	// hosts get the same SSRF guard, outbound proxy, TLS settings, retries
	// and request collapsing as the remote, but never its credentials.
	URL string
	// RelatedHosts are host patterns the format trusts for this request in
	// addition to ProxyConfig.RelatedHosts: format defaults (PyPI's
	// file_hosts) or hosts the remote itself declared (a NuGet service index).
	RelatedHosts []string
	// Body is the request body of a POST (required there, refused elsewhere).
	Body []byte
	// Header is added to the outgoing request (e.g. Accept for OCI manifests).
	Header      http.Header
	Conditional Conditional
	// Package is the routing identity (see RoutingName) of the package the
	// request is about. A proxy repository with routing rules refuses the
	// request with a *RoutingBlock, without contacting the remote, when its
	// rules exclude the name.
	Package string
	// Index marks a request that is not about one package: a service index,
	// a search, repository-wide metadata. A proxy repository with routing
	// rules refuses requests that set neither Package nor Index, so a format
	// cannot leak a name to the remote by forgetting to declare it.
	Index bool
}

// UpstreamResponse is the remote's answer. The caller must close Body.
// On 304 NotModified is true and Body is empty.
type UpstreamResponse struct {
	StatusCode    int
	Header        http.Header
	Body          io.ReadCloser
	ContentLength int64 // -1 if unknown
	NotModified   bool
	ETag          string
	LastModified  time.Time
}

// Upstream fetches from one proxy repository's remote. The core implementation
// applies the repository's upstream auth (basic, bearer, and the OCI/Docker
// token-challenge flow), the SSRF allow-list, the circuit breaker and
// per-path singleflight. A 404 is returned as a response, not an error;
// transport failures and an open circuit return ErrUpstream.
//
// A remote that keeps answering 429 Too Many Requests (after bounded
// Retry-After waits) yields an error wrapping both ErrRateLimited and
// ErrUpstream that carries the remote's Retry-After (see RetryAfter):
// formats serve a cached copy when they have one, otherwise answer 429.
// A repository in offline mode (ProxyConfig.Offline) never contacts the
// remote: Fetch fails with an error wrapping ErrNotFound and ErrUpstream, so
// cached content is still served and a cache miss answers 404.
type Upstream interface {
	Fetch(ctx context.Context, req UpstreamRequest) (*UpstreamResponse, error)
}

// HTTPClientFactory builds the outbound HTTP clients used for proxy remotes,
// so every format reaches the internet the same way: server-wide outbound
// proxy (http.proxy or HTTP_PROXY/HTTPS_PROXY/NO_PROXY), no_proxy list, extra
// CA certificates, timeouts and connection pooling, overridden per remote by
// UpstreamHTTP. Upstream implementations use it; formats rarely need it directly.
type HTTPClientFactory interface {
	// ForUpstream returns a client for requests to remoteURL. auth (may be nil)
	// is attached only to requests for remoteURL's own scheme and host, and
	// never overrides an Authorization header the caller set (e.g. an OCI
	// bearer token obtained from the remote's token service). Clients are
	// cached and shared: do not modify the returned client.
	ForUpstream(remoteURL string, cfg UpstreamHTTP, auth *UpstreamAuth) (*http.Client, error)
}

// Upstreams builds the Upstream for a proxy repository.
type Upstreams interface {
	ForRepository(ctx context.Context, repo *Repository) (Upstream, error)
}

// RepositoryQuery filters RepositoryService.List.
type RepositoryQuery struct {
	Format string   // exact; empty = all
	Type   RepoType // empty = all
	Name   string   // substring match; empty = all
	Limit  int
	Cursor string
}

// RepositoryService manages repositories. Reads do not authorize (format
// handlers and internal jobs need them); Create, Update and Delete authorize
// the context principal (system:repos:admin or repo:<name>:admin) and audit.
type RepositoryService interface {
	Get(ctx context.Context, name string) (*Repository, error)
	GetByID(ctx context.Context, id string) (*Repository, error)
	List(ctx context.Context, q RepositoryQuery) (Page[*Repository], error)
	Create(ctx context.Context, r *Repository) (*Repository, error)
	Update(ctx context.Context, r *Repository) (*Repository, error)
	Delete(ctx context.Context, name string) error
	// Members returns a group's member repositories in resolution order.
	Members(ctx context.Context, group *Repository) ([]*Repository, error)
}

// ComponentQuery filters ComponentService.ListComponents. RepositoryID is required.
type ComponentQuery struct {
	RepositoryID string
	Namespace    *string // nil = any; pointer so "" (no namespace) can be selected
	Name         string  // exact; empty = all
	// QuarantinedOnly selects only quarantined components (formats use it to
	// leave those versions out of the metadata they advertise).
	QuarantinedOnly bool
	Limit           int
	Cursor          string
}

// AssetQuery filters ComponentService.ListAssets. RepositoryID is required.
type AssetQuery struct {
	RepositoryID string
	ComponentID  string // empty = all
	PathPrefix   string // e.g. "com/acme/" for a directory listing
	Limit        int
	Cursor       string
}

// PublishRequest is one atomic publish: an optional component plus its assets.
type PublishRequest struct {
	// Component is created if absent, otherwise its Attributes are merged.
	// Nil publishes loose assets (repository metadata, raw files).
	Component *Component
	// Assets are inserted or replaced by path, subject to the repository's write
	// policy. RepositoryID and ComponentID are filled by the service.
	// BlobDigest must already be in the repository's blob store.
	Assets []*Asset
	// Loose are assets published in the same transaction without the
	// component (a promoted image's layers and manifests by digest): the
	// version and what it needs land together or not at all.
	Loose []*Asset
	// Replace lets these assets overwrite existing ones with different
	// content under the allow_once write policy. Formats set it for paths
	// that are mutable by protocol (a non-unique Maven SNAPSHOT file), so the
	// replacement is one transaction instead of a delete and a publish.
	// It has no effect under deny.
	Replace bool
}

// ComponentService manages components and assets. Reads do not authorize.
// Publish and the Delete methods authorize the context principal
// (repo:<name>:write for hosted, repo:<name>:read for proxy cache fills /
// repo:<name>:delete), enforce the write policy (hosted only), run in one
// database transaction, update blob reference counts, emit an audit event and
// publish component.published / component.deleted.
type ComponentService interface {
	// Publish writes req into repo (a hosted repository, or a proxy repository
	// caching remote content). Returns the stored component (nil if
	// req.Component was nil) and assets.
	Publish(ctx context.Context, repo *Repository, req PublishRequest) (*Component, []*Asset, error)

	GetComponent(ctx context.Context, repoID, namespace, name, version string) (*Component, error)
	GetComponentByID(ctx context.Context, id string) (*Component, error)
	ListComponents(ctx context.Context, q ComponentQuery) (Page[*Component], error)
	DeleteComponent(ctx context.Context, repo *Repository, id string) error

	// GetAsset finds an asset by repository and path (CleanPath applied). ErrNotFound if absent.
	GetAsset(ctx context.Context, repoID, path string) (*Asset, error)
	ListAssets(ctx context.Context, q AssetQuery) (Page[*Asset], error)
	DeleteAsset(ctx context.Context, repo *Repository, path string) error

	// RecordDownload notes that asset was served to the context principal. It is
	// cheap and non-blocking (batched asynchronously) and never fails the
	// request; formats call it after a successful content response.
	RecordDownload(ctx context.Context, asset *Asset)
}

// Credentials are what a client presented.
type Credentials struct {
	// Username/Password from HTTP Basic auth (password may itself be a token).
	Username string
	Password string
	// Token from "Authorization: Bearer" or a format-specific header.
	Token string
	// Negotiate is the base64 Kerberos (SPNEGO) token of
	// "Authorization: Negotiate".
	Negotiate string
}

// Empty reports whether no credentials were presented.
func (c Credentials) Empty() bool {
	return c.Username == "" && c.Password == "" && c.Token == "" && c.Negotiate == ""
}

// CredentialsFromRequest extracts Basic or Bearer credentials from r.
func CredentialsFromRequest(r *http.Request) Credentials {
	if u, p, ok := r.BasicAuth(); ok {
		return Credentials{Username: u, Password: p}
	}
	const bearer = "bearer "
	if h := r.Header.Get("Authorization"); len(h) > len(bearer) && strings.EqualFold(h[:len(bearer)], bearer) {
		return Credentials{Token: strings.TrimSpace(h[len(bearer):])}
	}
	const negotiate = "negotiate "
	if h := r.Header.Get("Authorization"); len(h) > len(negotiate) && strings.EqualFold(h[:len(negotiate)], negotiate) {
		return Credentials{Negotiate: strings.TrimSpace(h[len(negotiate):])}
	}
	return Credentials{}
}

// Authenticator turns credentials into a principal.
type Authenticator interface {
	// Authenticate returns Anonymous() for empty credentials and
	// ErrUnauthenticated for wrong, expired or revoked ones. Basic auth accepts
	// a password or a token as the password. Failed attempts are audited and
	// count towards lockout.
	Authenticate(ctx context.Context, c Credentials) (*Principal, error)
}

// TokenRequest asks for a short-lived session token (OCI registry bearer token
// flow, `npm login`, `hangar login`).
type TokenRequest struct {
	Scopes []Privilege    // nil = the principal's full rights
	TTL    time.Duration  // 0 = default
	Name   string         // optional label shown in the UI
	Extra  map[string]any // format-specific claims (e.g. OCI access list), returned in Principal.Claims
}

// TokenIssuer mints tokens that Authenticator later accepts.
type TokenIssuer interface {
	Issue(ctx context.Context, p *Principal, req TokenRequest) (secret string, expiresAt time.Time, err error)
}

// TokenRevoker is implemented by TokenIssuers that can take back a token
// they issued, for client logouts (npm logout). Formats type-assert
// Deps.Tokens to it.
type TokenRevoker interface {
	// RevokeIssued revokes the token with id that Issue minted for the
	// context principal. Tokens of other kinds (personal access tokens) and
	// other users' tokens are refused with ErrNotFound.
	RevokeIssued(ctx context.Context, id string) error
}

// AuthZ decides whether a principal may act on a resource.
type AuthZ interface {
	// Authorize returns nil if allowed, ErrUnauthenticated if p is anonymous and
	// not allowed (the client should log in), or ErrForbidden. Anonymous read is
	// allowed when the repository has AnonymousRead. Token scopes narrow roles.
	Authorize(ctx context.Context, p *Principal, action Action, res Resource) error
}

// Subscription is an active EventBus subscription.
type Subscription interface {
	Unsubscribe() error
}

// EventBus distributes events between components and nodes. Delivery is
// best effort: subscribers on the publishing node always receive an event;
// other nodes receive it unless their connection to the bus is down, and
// then receive EventResync once it is back.
type EventBus interface {
	// Publish sends e. ID and At are filled if empty.
	Publish(ctx context.Context, e Event) error
	// Subscribe calls h for every event whose type matches pattern (tokens
	// separated by '.', '*' = one token, '>' = the rest), e.g.
	// "component.*" or ">", and for every EventResync. h runs on a
	// goroutine of the subscription, one event at a time; keep it short.
	Subscribe(ctx context.Context, pattern string, h func(context.Context, Event)) (Subscription, error)
}

// JobHandler executes one job. Returning an error schedules a retry with
// backoff up to the queue's max attempts. Handlers must be idempotent.
type JobHandler func(ctx context.Context, job Job) error

// JobQueue is the durable background work queue shared by every node (a
// PostgreSQL table). A job runs on one node at a time; the job of a node
// that dies runs again on another.
type JobQueue interface {
	// Enqueue stores j durably and returns its ID. Type is required.
	Enqueue(ctx context.Context, j Job) (string, error)
	// Handle registers the worker for a job type on this node. Call before
	// jobs arrive; workers stop when the queue is closed.
	Handle(jobType string, h JobHandler) error
}

// AuditLog appends audit records.
type AuditLog interface {
	// Record appends e. At, Actor and IP default from ctx (WithPrincipal,
	// WithRequestInfo) when empty; Outcome defaults to success.
	Record(ctx context.Context, e AuditEvent) error
}

// Deps is everything a format package may use. Formats never import storage
// drivers, the database or other formats directly.
type Deps struct {
	Repos      RepositoryService
	Components ComponentService
	Blobs      BlobStores
	Upstreams  Upstreams
	// HTTPClients builds outbound clients honouring the corporate proxy/CA settings.
	HTTPClients HTTPClientFactory
	Auth        Authenticator
	Tokens      TokenIssuer
	AuthZ       AuthZ
	Events      EventBus
	Jobs        JobQueue
	Audit       AuditLog
	// Locks serialises read-modify-write sequences across every node of a
	// cluster (e.g. npm dist-tag updates). Nil means in-process locking only.
	Locks  Locker
	Logger *slog.Logger
	// BaseURL is the externally visible URL of this server without a trailing
	// slash (server.base_url, e.g. "https://hangar.acme.io"). Use it for every
	// absolute link Hangar generates: npm tarball URLs, the OCI
	// WWW-Authenticate realm, Maven/PyPI links. Do not derive links from the
	// request Host; RequestInfoFrom(ctx).Host is only for connector routing.
	BaseURL string
}
