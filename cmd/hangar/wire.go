package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ismoilovdevml/hangar/internal/api"
	"github.com/ismoilovdevml/hangar/internal/api/catalog"
	"github.com/ismoilovdevml/hangar/internal/api/labels"
	"github.com/ismoilovdevml/hangar/internal/api/pkginfo"
	"github.com/ismoilovdevml/hangar/internal/api/readmeimg"
	"github.com/ismoilovdevml/hangar/internal/audit"
	"github.com/ismoilovdevml/hangar/internal/auth"
	"github.com/ismoilovdevml/hangar/internal/auth/federation"
	"github.com/ismoilovdevml/hangar/internal/auth/httpapi"
	"github.com/ismoilovdevml/hangar/internal/auth/ldap"
	"github.com/ismoilovdevml/hangar/internal/auth/oidc"
	"github.com/ismoilovdevml/hangar/internal/auth/saml"
	"github.com/ismoilovdevml/hangar/internal/config"
	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/events"
	"github.com/ismoilovdevml/hangar/internal/formats/builtin"
	"github.com/ismoilovdevml/hangar/internal/formats/docker"
	"github.com/ismoilovdevml/hangar/internal/formats/huggingface"
	"github.com/ismoilovdevml/hangar/internal/formats/npm"
	"github.com/ismoilovdevml/hangar/internal/formats/nuget"
	"github.com/ismoilovdevml/hangar/internal/formats/terraform"
	"github.com/ismoilovdevml/hangar/internal/health"
	"github.com/ismoilovdevml/hangar/internal/httpclient"
	"github.com/ismoilovdevml/hangar/internal/mailer"
	"github.com/ismoilovdevml/hangar/internal/observability"
	"github.com/ismoilovdevml/hangar/internal/proxy"
	"github.com/ismoilovdevml/hangar/internal/replication"
	"github.com/ismoilovdevml/hangar/internal/rollup"
	"github.com/ismoilovdevml/hangar/internal/routing"
	"github.com/ismoilovdevml/hangar/internal/scanning"
	"github.com/ismoilovdevml/hangar/internal/scanning/osv"
	"github.com/ismoilovdevml/hangar/internal/scanning/osvdb"
	"github.com/ismoilovdevml/hangar/internal/scanning/pulls"
	"github.com/ismoilovdevml/hangar/internal/search"
	"github.com/ismoilovdevml/hangar/internal/secrets"
	"github.com/ismoilovdevml/hangar/internal/server"
	"github.com/ismoilovdevml/hangar/internal/service/bundle"
	"github.com/ismoilovdevml/hangar/internal/service/cleanup"
	"github.com/ismoilovdevml/hangar/internal/service/component"
	"github.com/ismoilovdevml/hangar/internal/service/licensepolicy"
	"github.com/ismoilovdevml/hangar/internal/service/lineage"
	"github.com/ismoilovdevml/hangar/internal/service/lock"
	"github.com/ismoilovdevml/hangar/internal/service/promote"
	"github.com/ismoilovdevml/hangar/internal/service/repository"
	"github.com/ismoilovdevml/hangar/internal/settings"
	"github.com/ismoilovdevml/hangar/internal/signing"
	"github.com/ismoilovdevml/hangar/internal/storage"
	"github.com/ismoilovdevml/hangar/internal/storage/blobcache"
	"github.com/ismoilovdevml/hangar/internal/storage/fs"
	"github.com/ismoilovdevml/hangar/internal/storage/pending"
	"github.com/ismoilovdevml/hangar/internal/storage/registry"
	"github.com/ismoilovdevml/hangar/internal/storage/s3"
	"github.com/ismoilovdevml/hangar/internal/sysmon"
	"github.com/ismoilovdevml/hangar/internal/tasks"
	"github.com/ismoilovdevml/hangar/internal/tasks/blobgc"
	"github.com/ismoilovdevml/hangar/internal/tasks/blobmove"
	"github.com/ismoilovdevml/hangar/internal/tasks/dbbackup"
	"github.com/ismoilovdevml/hangar/internal/tasks/dockergc"
	"github.com/ismoilovdevml/hangar/internal/tasks/dockeruploads"
	"github.com/ismoilovdevml/hangar/internal/tasks/importer"
	"github.com/ismoilovdevml/hangar/internal/tasks/proxycopy"
	"github.com/ismoilovdevml/hangar/internal/tasks/scheduler"
	"github.com/ismoilovdevml/hangar/internal/version"
	"github.com/ismoilovdevml/hangar/internal/webhooks"
)

// DefaultBlobStore is the name of the blob store built from the storage
// section of the configuration. Repositories reference it by this name.
const DefaultBlobStore = core.DefaultBlobStore

// jobMaxAttempts is how often a failing job runs before it is dead.
const jobMaxAttempts = 5

// app is a fully wired server. close releases everything in reverse order of
// construction.
type app struct {
	router  http.Handler
	health  *health.Checker
	auth    *auth.Service
	closers []func()
	// watchConnectorPorts reports the dedicated ports of docker repository
	// connectors (nil if the docker format is not built in).
	watchConnectorPorts func(context.Context, func(map[int]string))
	// closeStreams ends the open SSE streams and System logs long-polls
	// when shutdown begins: they never finish on their own (or wait up to
	// 30 seconds) and would hold the graceful shutdown.
	closeStreams func()
}

func (a *app) onClose(f func()) { a.closers = append(a.closers, f) }

// jobTimeout bounds one run of a background job. Image scans are the
// longest jobs: each platform of an image may take scanner.timeout plus the
// minute the adapter client adds, and two platforms (amd64, arm64) are the
// common case. Every other job finishes well within the queue's default.
func jobTimeout(sc config.Scanner) time.Duration {
	return max(events.DefaultVisibility, 2*(sc.Timeout+time.Minute))
}

func (a *app) close() {
	for i := len(a.closers) - 1; i >= 0; i-- {
		a.closers[i]()
	}
	a.closers = nil
}

// openAuth builds the audit log and the auth service, the part of the wiring
// the admin CLI shares with the server. Close the auth service before the
// audit log so its final records are written. metrics (may be nil) counts
// authentication failures and lockouts.
func openAuth(cfg config.Config, pool *pgxpool.Pool, bus core.EventBus, metrics *observability.Metrics, log *slog.Logger) (*audit.Log, *auth.Service, error) {
	opts := audit.Options{Logger: log}
	if sl := cfg.Audit.Syslog; sl.Address != "" {
		facility, _ := sl.FacilityNumber() // checked by config.Validate
		sink, err := audit.NewSyslog(audit.SyslogConfig{Address: sl.Address, Facility: facility, AppName: sl.AppName,
			Framing: sl.Framing, CAFile: sl.CAFile, QueueSize: sl.QueueSize, Logger: log})
		if err != nil {
			return nil, nil, err
		}
		opts.Sink = sink
		log.Info("audit events are forwarded to syslog", "address", sl.Address)
	}
	auditLog := audit.New(pool, opts)
	var dir auth.Directory
	if cfg.Auth.LDAP.Enabled {
		d, err := ldap.New(cfg.Auth.WithDefaults().LDAP, ldap.Options{Logger: log})
		if err != nil {
			closeAudit(auditLog, log)
			return nil, nil, err
		}
		dir = d
	}
	// The same keyring openSecrets opens: it seals the two-factor secrets.
	keyring, err := cfg.Security.Keyring()
	if err != nil {
		closeAudit(auditLog, log)
		return nil, nil, err
	}
	authSvc, err := auth.New(pool, auth.Options{
		Config: cfg.Auth, Audit: observability.ObserveAuth(auditLog, metrics), Events: bus, Directory: dir, Logger: log,
		InitialPasswordFile: cfg.Bootstrap.InitialPasswordFile, Keyring: keyring,
	})
	if err != nil {
		closeAudit(auditLog, log)
		return nil, nil, err
	}
	return auditLog, authSvc, nil
}

// oidcOptions are the options of every OIDC provider: the redirect URIs and
// the state cookie key, derived from security.secret_key so every node can
// finish a sign-in another started.
func oidcOptions(cfg config.Config, log *slog.Logger) (oidc.Options, error) {
	opts := oidc.Options{RedirectURL: cfg.Server.BaseURL + oidc.CallbackPath,
		PostLogoutRedirectURL: strings.TrimSuffix(cfg.Server.BaseURL, "/") + "/login", Logger: log}
	if cfg.Security.SecretKey == "" {
		return opts, nil
	}
	secret, err := secrets.ParseKey(cfg.Security.SecretKey)
	if err != nil {
		return opts, fmt.Errorf("security.secret_key: %w", err)
	}
	if opts.StateKey, err = oidc.DeriveStateKey(secret); err != nil {
		return opts, err
	}
	return opts, nil
}

// samlOptions are the options of SAML providers: the state cookie key
// derived from security.secret_key, and a metadata client whose connections
// pass the service address guard (no cloud metadata endpoint).
func samlOptions(cfg config.Config, dialControl func(network, address string, c syscall.RawConn) error, log *slog.Logger) (saml.Options, error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = (&net.Dialer{Timeout: 10 * time.Second, Control: dialControl}).DialContext
	tr.Proxy = nil
	opts := saml.Options{BaseURL: cfg.Server.BaseURL, Logger: log, HTTPClient: &http.Client{Timeout: 15 * time.Second, Transport: tr}}
	if cfg.Security.SecretKey == "" {
		return opts, nil
	}
	secret, err := secrets.ParseKey(cfg.Security.SecretKey)
	if err != nil {
		return opts, fmt.Errorf("security.secret_key: %w", err)
	}
	opts.StateKey, err = saml.DeriveStateKey(secret)
	return opts, err
}

// openReadmeImages builds the README image service. URLs are signed with a
// key derived from security.secret_key, else with a key kept in the
// database, so every node accepts URLs another node issued.
func openReadmeImages(ctx context.Context, cfg config.Config, pool *pgxpool.Pool, clients *httpclient.Factory, guard *proxy.Guard,
	log *slog.Logger) (*readmeimg.Service, error) {
	opts := readmeimg.Options{Mode: readmeimg.Mode(cfg.UI.ReadmeImages), AllowHTTP: cfg.UI.ReadmeImagesAllowHTTP, Pool: pool,
		Clients: clients, Router: clients, Guard: guard, Logger: log}
	if cfg.Security.SecretKey != "" {
		secret, err := secrets.ParseKey(cfg.Security.SecretKey)
		if err != nil {
			return nil, fmt.Errorf("security.secret_key: %w", err)
		}
		if opts.Key, err = readmeimg.DeriveKey(secret); err != nil {
			return nil, err
		}
	}
	return readmeimg.New(ctx, opts)
}

// terraformOptions configures the Terraform format: archive URLs are signed
// with a key derived from security.secret_key, else from docker.token_key,
// so every node accepts a URL another node issued.
func terraformOptions(cfg config.Config, reload func(context.Context, *core.Principal) (*core.Principal, error)) (terraform.Options, error) {
	opts := terraform.Options{Reload: reload}
	var secret []byte
	switch {
	case cfg.Security.SecretKey != "":
		k, err := secrets.ParseKey(cfg.Security.SecretKey)
		if err != nil {
			return opts, fmt.Errorf("security.secret_key: %w", err)
		}
		secret = k
	case cfg.Docker.TokenKey != "":
		secret = []byte(cfg.Docker.TokenKey)
	default:
		return opts, nil // a random key: one node only
	}
	key, err := terraform.DeriveKey(secret)
	if err != nil {
		return opts, err
	}
	opts.Key = key
	return opts, nil
}

// huggingfaceOptions signs the LFS upload URLs of hosted huggingface
// repositories with a key derived like terraformOptions's.
func huggingfaceOptions(cfg config.Config, reload func(context.Context, *core.Principal) (*core.Principal, error)) (huggingface.Options, error) {
	opts := huggingface.Options{Reload: reload}
	var secret []byte
	switch {
	case cfg.Security.SecretKey != "":
		k, err := secrets.ParseKey(cfg.Security.SecretKey)
		if err != nil {
			return opts, fmt.Errorf("security.secret_key: %w", err)
		}
		secret = k
	case cfg.Docker.TokenKey != "":
		secret = []byte(cfg.Docker.TokenKey)
	default:
		return opts, nil // a random key: one node only
	}
	key, err := huggingface.DeriveKey(secret)
	if err != nil {
		return opts, err
	}
	opts.Key = key
	return opts, nil
}

// openOIDC builds the OIDC provider when auth.oidc is enabled in the
// configuration and starts its discovery in the background.
func openOIDC(ctx context.Context, cfg config.Config, opts oidc.Options, log *slog.Logger) (*oidc.Provider, error) {
	if !cfg.Auth.OIDC.Enabled {
		return nil, nil
	}
	if opts.StateKey == nil {
		log.Warn("auth.oidc: security.secret_key is not set; a sign-in must finish on the node that started it")
	}
	p, err := oidc.New(cfg.Auth.WithDefaults().OIDC, opts)
	if err != nil {
		return nil, err
	}
	go p.Warm(context.WithoutCancel(ctx))
	return p, nil
}

func closeAudit(l *audit.Log, log *slog.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := l.Close(ctx); err != nil {
		log.Warn("audit log: flush on shutdown failed", "error", err)
	}
}

// build wires every service in dependency order:
//
//	events -> audit -> blob stores -> auth (+ authorizer) -> repositories ->
//	components -> proxy upstreams -> formats -> API -> jobs and scheduler
//
// On error everything built so far is closed again. metrics receives every
// collector; the pool's statement tracer was installed when it was opened.
func build(ctx context.Context, cfg config.Config, pool *pgxpool.Pool, metrics *observability.Metrics, log *slog.Logger, started time.Time,
	logRing *observability.LogRing,
) (_ *app, err error) {
	a := &app{}
	defer func() {
		if err != nil {
			a.close()
		}
	}()

	// Event bus and job queue, both on PostgreSQL. Every job handler is
	// instrumented by the queue.
	nodeID, hostname := nodeIdentity(cfg)
	rt, err := events.Open(ctx, pool, events.Options{Queue: events.QueueOptions{
		Node: nodeID, MaxAttempts: jobMaxAttempts, Timeout: jobTimeout(cfg.Scanner),
		Instrument: func(typ string, h core.JobHandler) core.JobHandler {
			return observability.InstrumentJob(metrics, typ, jobMaxAttempts, h)
		},
	}}, log)
	if err != nil {
		return nil, err
	}
	a.onClose(rt.Close)
	bus, queue := rt.Bus, rt.Queue
	if err := metrics.RegisterJobQueue(func(ctx context.Context) (map[string]observability.JobCounts, error) {
		counts, err := queue.Counts(ctx)
		out := make(map[string]observability.JobCounts, len(counts))
		for t, c := range counts {
			out[t] = observability.JobCounts(c)
		}
		return out, err
	}, rt.Listener, log); err != nil {
		return nil, err
	}

	// Audit log and authentication. The audit log closes after every service
	// that records into it.
	auditLog, authSvc, err := openAuth(cfg, pool, bus, metrics, log)
	if err != nil {
		return nil, err
	}
	if err := metrics.RegisterAudit(auditLog); err != nil {
		return nil, err
	}
	a.onClose(func() { closeAudit(auditLog, log) })
	a.onClose(authSvc.Close)
	a.auth = authSvc
	authz := authSvc.Authorizer()

	// Secret encryption: stored credentials are sealed with the keyring and
	// opened only by the code that uses them (proxy upstreams, blob store
	// drivers). See secrets.go.
	keyring, err := openSecrets(ctx, cfg, pool, log)
	if err != nil {
		return nil, err
	}

	// The SSRF guard checks remote URLs when repositories are saved, every
	// redirect hop and, at connect time, every dialled address.
	guard, err := proxy.NewGuard(cfg.HTTP.AllowPrivateNetworks)
	if err != nil {
		return nil, fmt.Errorf("http.allow_private_networks: %w", err)
	}

	// Blob storage: the configured store is pinned as "default"; other rows
	// of blob_stores are opened on demand by driver kind. Those rows are
	// set up through the API, so their connections never reach the cloud
	// metadata endpoint (guard.CheckServiceAddr).
	var store core.BlobStore
	opened, err := storage.Open(cfg.Storage)
	if err != nil {
		return nil, err
	}
	store = opened
	// A per-node disk cache in front of S3 stores (storage.cache).
	var blobCache *blobcache.Cache
	if cfg.Storage.Cache.MaxSize > 0 {
		if blobCache, err = blobcache.New(cfg.Storage.Cache.Path, cfg.Storage.Cache.MaxSize, log); err != nil {
			return nil, fmt.Errorf("storage.cache: %w", err)
		}
		if cfg.Storage.Kind == s3.Kind {
			store = blobCache.Wrap(store)
		}
	}
	registry.RegisterDriver(s3.Kind, func(ctx context.Context, sc registry.StoreConfig) (core.BlobStore, error) {
		var m map[string]any
		if err := json.Unmarshal(sc.Config, &m); err != nil {
			return nil, fmt.Errorf("blob store %s config: %w", sc.Name, core.ErrInvalid)
		}
		m, err := keyring.OpenStoreConfig(m, sc.ID)
		if err != nil {
			return nil, fmt.Errorf("blob store %s credentials: %w", sc.Name, err)
		}
		s, err := s3.OpenLimited(ctx, m, s3.Limits{DialGuard: guard.CheckServiceAddr})
		if err != nil || blobCache == nil {
			return s, err
		}
		return blobCache.Wrap(s), nil
	})
	defaultStoreID, err := registry.EnsureStore(ctx, pool, DefaultBlobStore, cfg.Storage.Kind, storage.RegistryConfig(cfg.Storage))
	if err != nil {
		return nil, err
	}
	// The row shows what is in effect: settings changed in the configuration
	// or the environment since the first start replace the stored ones.
	if changed, err := registry.SyncStore(ctx, pool, DefaultBlobStore, cfg.Storage.Kind, storage.RegistryConfig(cfg.Storage)); err != nil {
		return nil, err
	} else if changed {
		log.Info("blob store settings updated from the server configuration", "name", DefaultBlobStore, "kind", cfg.Storage.Kind)
	}
	blobs := registry.New(pool, registry.Options{
		Static: map[string]core.BlobStore{DefaultBlobStore: store}, Fallback: store, Logger: log,
	})
	blobWatch, err := blobs.Watch(ctx, bus)
	if err != nil {
		return nil, err
	}
	a.onClose(func() { _ = blobWatch.Unsubscribe() })
	// Request-path blob access is timed per driver; GC uses the stores directly.
	// Every request-path Put is recorded as an unreferenced blob, so GC also
	// reclaims content that is stored but never published.
	observedBlobs := pending.Wrap(pool, observability.InstrumentBlobStores(blobs, metrics, blobDriver))

	// Repository metadata signing keys (apt, rpm), sealed with the keyring.
	signer := signing.New(signing.Options{Store: signing.NewPGStore(pool), Secrets: signingSealer(keyring), Events: bus,
		Audit: auditLog, BaseURL: cfg.Server.BaseURL, Formats: []string{"apk", "apt", "rpm"}, Logger: log})
	signWatch, err := signer.Watch(ctx, bus)
	if err != nil {
		return nil, err
	}
	a.onClose(func() { _ = signWatch.Unsubscribe() })

	// Outgoing webhooks: the services below hand their events to the outbox,
	// whose deliveries the webhook service sends (built further down).
	outbox := webhooks.NewOutbox(pool, webhooks.OutboxOptions{Instance: cfg.Server.BaseURL, Logger: log})

	// Formats (repositories validate against them).
	tfOpts, err := terraformOptions(cfg, authSvc.ReloadPrincipal)
	if err != nil {
		return nil, err
	}
	hfOpts, err := huggingfaceOptions(cfg, authSvc.ReloadPrincipal)
	if err != nil {
		return nil, err
	}
	reg, err := builtin.RegistryWith(builtin.Options{Docker: docker.Options{TokenKey: []byte(cfg.Docker.TokenKey), Reload: authSvc.ReloadPrincipal,
		BasicChallenge: cfg.Docker.Challenge == "basic"},
		Signing: signer, Terraform: tfOpts, HuggingFace: hfOpts})
	if err != nil {
		return nil, err
	}
	var dockerFormat *docker.Format
	if f, ok := reg.Get(docker.Name); ok {
		if df, ok := f.(*docker.Format); ok {
			a.watchConnectorPorts = df.WatchConnectorPorts
			dockerFormat = df
		}
	}

	// Repositories and components. The authorizer needs the repositories for
	// anonymous read, and the repository service needs the authorizer. The
	// settings service (named proxies) is built further down.
	var settingsSvc *settings.Service
	repos := repository.New(pool, repository.Options{Formats: reg.Get, AuthZ: authz, Audit: auditLog, Events: bus, Notifier: outbox, Logger: log,
		Secrets: repoSealer(keyring),
		RemoteCheck: func(ctx context.Context, remoteURL string) error {
			return guard.ValidateRemote(ctx, remoteURL, false)
		},
		ProxyURLCheck: guard.ValidateProxy,
		ProxyCheck: func(ctx context.Context, name string) error {
			if settingsSvc == nil {
				return nil
			}
			return settingsSvc.CheckProxyName(ctx, name)
		}})
	authz.SetRepositories(repos)
	repoWatch, err := repos.Watch(ctx, bus)
	if err != nil {
		return nil, err
	}
	a.onClose(func() { _ = repoWatch.Unsubscribe() })
	if err := authz.Subscribe(ctx, bus); err != nil {
		return nil, err
	}
	comps := component.New(pool, component.Options{AuthZ: authz, Audit: auditLog, Events: bus, Notifier: outbox, Blobs: observedBlobs, Logger: log})
	a.onClose(func() { _ = comps.Close() })
	// Who pulls which package version (the fix plan of the Vulnerabilities
	// screen): buffered like the download counters, written every few seconds.
	pullRec := pulls.New(pool, pulls.Options{Logger: log})
	pullCtx, stopPulls := context.WithCancel(context.WithoutCancel(ctx))
	pullsDone := make(chan struct{})
	go func() { pullRec.Run(pullCtx); close(pullsDone) }()
	a.onClose(func() { stopPulls(); <-pullsDone })

	// Outbound HTTP and proxy upstreams.
	userAgent := cfg.HTTP.UserAgent
	if userAgent == "" {
		userAgent = version.UserAgent()
	}
	httpOpts := httpclient.Options{
		Proxy: cfg.HTTP.Proxy, ProxyUsername: cfg.HTTP.ProxyUsername, ProxyPassword: cfg.HTTP.ProxyPassword,
		NoProxy: cfg.HTTP.NoProxy, UseEnvironment: cfg.HTTP.UseEnvironment, CAFile: cfg.HTTP.CAFile,
		ConnectTimeout: cfg.HTTP.ConnectTimeout, ReadTimeout: cfg.HTTP.ReadTimeout,
		IdleConnTimeout: cfg.HTTP.IdleConnTimeout, MaxIdleConns: cfg.HTTP.MaxIdleConns,
		MaxIdleConnsPerHost: cfg.HTTP.MaxIdleConnsPerHost, UserAgent: userAgent,
		DialGuard: guard.CheckAddr, DialAllowHost: guard.AllowsHost,
	}
	if d := cfg.HTTP.DNS; d.Cache {
		// One cache for every outbound client and the SSRF guard.
		httpOpts.DNS = httpclient.NewDNSCache(nil, httpclient.DNSOptions{TTL: d.TTL, NegativeTTL: offIfZero(d.NegativeTTL), StaleTTL: offIfZero(d.StaleTTL)})
		guard.UseResolver(httpOpts.DNS)
	}
	clients, err := httpclient.New(httpOpts)
	if err != nil {
		return nil, err
	}
	// A nil keyring still opens: it passes plaintext through and refuses
	// sealed values, so ciphertext is never sent to a remote.
	upstreams, err := proxy.New(proxy.Options{HTTPClients: clients, Guard: guard, Events: bus, Logger: log, Secrets: keyring})
	if err != nil {
		return nil, err
	}
	watch, err := upstreams.Watch(ctx, bus)
	if err != nil {
		return nil, err
	}
	a.onClose(func() { _ = watch.Unsubscribe() })

	// Cluster-wide named locks (npm package state) on their own small pool.
	locks, err := lock.New(ctx, pool, lock.Options{MaxHeld: cfg.Database.LockConns, Logger: log})
	if err != nil {
		return nil, err
	}
	a.onClose(locks.Close)
	signer.SetServices(repos, authz, locks)

	deps := core.Deps{
		Repos:      repos,
		Components: pulls.Wrap(comps, pullRec),
		Blobs:      observedBlobs,
		// Routing rules are checked before a request reaches a remote.
		Upstreams:   routing.GuardUpstreams(observability.InstrumentUpstreams(upstreams, metrics)),
		HTTPClients: clients,
		// Package clients authenticate per request; signed-in web UI users
		// may also download with their session (see DownloadSessions).
		Auth:    httpapi.SessionAuthenticator(authSvc),
		Tokens:  authSvc,
		AuthZ:   authz,
		Events:  bus,
		Jobs:    queue,
		Audit:   auditLog,
		Locks:   locks,
		Logger:  log,
		BaseURL: cfg.Server.BaseURL,
	}

	// Format handlers additionally tag each request with the repository and
	// principal it resolved, for logs, spans and per-format metrics.
	formatDeps := deps
	formatDeps.Repos = observability.TagRepositories(repos)
	// Imports and proxy pre-warming send in-process requests as the task's
	// principal (importer.Authenticator).
	formatDeps.Auth = observability.TagAuthenticator(importer.Authenticator(deps.Auth))

	// Metrics are always collected (the Overview screen reads them);
	// metrics.enabled only controls the /metrics endpoint.
	if err := proxy.RegisterMetrics(metrics.Registry); err != nil {
		return nil, err
	}
	if err := httpclient.RegisterMetrics(metrics.Registry); err != nil {
		return nil, err
	}
	if err := blobcache.RegisterMetrics(metrics.Registry); err != nil {
		return nil, err
	}
	if err := webhooks.RegisterMetrics(metrics.Registry); err != nil {
		return nil, err
	}
	if err := federation.RegisterMetrics(metrics.Registry); err != nil {
		return nil, err
	}
	if err := routing.RegisterMetrics(metrics.Registry); err != nil {
		return nil, err
	}
	if err := metrics.RegisterDBPool(pool); err != nil {
		return nil, err
	}
	healthReporter := proxy.NewHealthReporter(upstreams, repos)
	if err := metrics.RegisterUpstreamHealth(healthReporter, log); err != nil {
		return nil, err
	}
	usage, err := metrics.RegisterStorageUsage(pool, 0, log)
	if err != nil {
		return nil, err
	}
	// Cluster-wide aggregates are computed on the scheduler leader only.
	var leading atomic.Bool
	usage.Leader = leading.Load
	// Traffic numbers of the Overview screen: this node's counters are added
	// to per-minute rows in PostgreSQL, so they survive restarts and cover
	// every node. The recorder writes a last time when the server stops.
	statsCtx, stopStats := context.WithCancel(context.WithoutCancel(ctx))
	recorder := rollup.NewRecorder(pool, metrics.Registry, rollup.Options{Started: started, Logger: log})
	recorderDone := make(chan struct{})
	go func() { recorder.Run(statsCtx); close(recorderDone) }()
	go usage.Run(statsCtx)
	a.onClose(func() { stopStats(); <-recorderDone })

	hc := health.New(2 * time.Second)
	hc.Add("database", func(ctx context.Context) error { return pool.Ping(ctx) })
	hc.Add("blobstore", opened.Ping)
	hc.Add("eventbus", rt.Ping)
	a.health = hc
	if err := metrics.RegisterReadiness(hc); err != nil {
		return nil, err
	}

	// Sign-in providers and outbound proxies: the configuration file's, then
	// those administrators save from the UI, applied live on every node.
	ssoOpts, err := oidcOptions(cfg, log)
	if err != nil {
		return nil, err
	}
	ssoOpts.DialControl = guard.ServiceDialControl()
	sso, err := openOIDC(ctx, cfg, ssoOpts, log)
	if err != nil {
		return nil, err
	}
	samlOpts, err := samlOptions(cfg, guard.ServiceDialControl(), log)
	if err != nil {
		return nil, err
	}
	signIn := settings.NewAuthRuntime(authSvc, sso, ssoOpts, ldap.Options{Logger: log, DialControl: guard.ServiceDialControl()}).WithSAML(samlOpts)
	settingsSvc, err = settings.New(pool, settings.Options{
		File:    settings.FileConfig{OIDC: cfg.Auth.OIDC, LDAP: cfg.Auth.LDAP, HTTP: httpOpts},
		BaseURL: cfg.Server.BaseURL, Keyring: keyring, AuthZ: authz, Audit: auditLog, Roles: authSvc, Events: bus,
		ApplyAuth: signIn.Apply, ApplySAML: signIn.ApplySAML, ApplySCIM: authSvc.SetSCIM, ApplyOutbound: clients.SetOutbound, EnvironmentProxy: clients.EnvironmentProxy,
		UserAgent: userAgent, DialGuard: guard.CheckAddr, DialAllowHost: guard.AllowsHost, ServiceDialGuard: guard.CheckServiceAddr, Logger: log,
	})
	if err != nil {
		return nil, err
	}
	if err := settingsSvc.Start(ctx); err != nil {
		return nil, err
	}
	a.onClose(settingsSvc.Close)

	// Webhook deliveries go through the outbound clients and the SSRF guard
	// of proxy remotes; every node runs a delivery worker.
	hookOpts := webhooks.Options{Outbox: outbox, Keyring: keyring, AuthZ: authz, Audit: auditLog,
		Coverage: authSvc, Guard: guard, Clients: clients, UserAgent: userAgent, Logger: log}
	if m := cfg.SMTP; m.Host != "" {
		// Email webhooks send through it.
		ml, err := mailer.New(mailer.Config{Host: m.Host, Port: m.Port, TLS: m.TLS, CAFile: m.CAFile,
			Username: m.Username, Password: m.Password, From: m.From})
		if err != nil {
			return nil, err
		}
		hookOpts.Mailer = ml
	}
	hooks, err := webhooks.New(pool, hookOpts)
	if err != nil {
		return nil, err
	}
	hooks.Start(ctx)
	a.onClose(hooks.Close)

	// System status and System logs: this node's checks, its heartbeat with
	// its URL, and its log buffer, served to the other nodes over HTTP
	// (requests signed with the cluster node key).
	storeStates := sysmon.NewStoreStates()
	dbCfg := pool.Config().ConnConfig
	selfURL := nodeURL(ctx, cfg, hostname, dbCfg.Host, dbCfg.Port)
	mon := newMonitor(monitorDeps{cfg: cfg, pool: pool, health: hc, bus: rt, url: selfURL, blobStore: blobs.ByName,
		upstreams: healthReporter, stores: storeStates, oidc: signIn.Provider, auth: authSvc, started: started, log: log})
	nodeKey, err := sysmon.LoadNodeKey(ctx, pool)
	if err != nil {
		return nil, err
	}
	nodeRoots, err := httpclient.RootsFor(cfg.HTTP.CAFile)
	if err != nil {
		return nil, err
	}
	sysLogs := sysmon.NewLogs(mon.NodeID(), logRing, &sysmon.Peers{NodeURL: sysmon.NodeURLs(pool), Key: nodeKey,
		Client: sysmon.NodeClient(nodeRoots)}, log)
	a.onClose(sysLogs.Close)
	internal := http.NewServeMux()
	internal.Handle(sysmon.NodeLogsPath, sysLogs.Handler())
	monCtx, stopMon := context.WithCancel(context.WithoutCancel(ctx))
	monDone := make(chan struct{})
	go func() { mon.Run(monCtx); close(monDone) }()
	a.onClose(func() { stopMon(); <-monDone })

	authOpts := httpapi.Options{
		Organization: httpapi.Organization{Slug: cfg.Server.InstanceName, Name: cfg.Server.InstanceName},
		BaseURL:      cfg.Server.BaseURL,
		OIDCSource:   signIn.Provider,
		SAMLSource:   signIn.SAMLProvider,
		Logger:       log,
	}
	readmeImages, err := openReadmeImages(ctx, cfg, pool, clients, guard, log)
	if err != nil {
		return nil, err
	}
	// Repository totals: triggers log every change, this loop folds the log
	// into stored totals (reads fold too) and recounts them periodically.
	cat := catalog.New(pool, catalog.Options{Sealer: storeSealer(keyring), ConfiguredStores: []string{DefaultBlobStore},
		AllowAmbientCredentials: cfg.Storage.AllowAmbientCredentials, Events: bus, Logger: log, Leader: leading.Load})
	catCtx, stopCat := context.WithCancel(context.WithoutCancel(ctx))
	catDone := make(chan struct{})
	go func() { cat.RunStats(catCtx); close(catDone) }()
	a.onClose(func() { stopCat(); <-catDone })
	// CI OIDC token exchange: issuer requests pass the dial policy of
	// administrator-configured services, exchanges count against a bucket
	// sized like auth.login_rate.
	trust, err := federation.New(federation.Options{Pool: pool, Tokens: authSvc, AuthZ: authz, Audit: auditLog,
		DefaultAudience: cfg.Server.BaseURL, AllowHTTPIssuers: cfg.Auth.CIOIDC.AllowHTTPIssuers,
		DialGuard: guard.CheckServiceAddr, RateLimit: authSvc.Config().LoginRate, Logger: log})
	if err != nil {
		return nil, err
	}
	search.WarnIfNoTrigramIndex(ctx, pool, log)
	packageInfo := pkginfo.New(pool, deps.Components, deps.Blobs, log)
	// The offline OSV database: imports are accepted whatever the source, so
	// a server can be filled before scanning.osv.source switches to it.
	offlineOSV := cfg.Scanning.OSV.Source == config.OSVSourceOffline
	osvDB := &osvdb.API{Store: osvdb.New(pool), AuthZ: deps.AuthZ, Audit: auditLog, Log: log, Offline: offlineOSV}
	restAPI := &api.API{
		Deps:           deps,
		InstanceName:   cfg.Server.InstanceName,
		Health:         hc,
		Formats:        reg.Names(),
		Started:        started,
		Catalog:        cat,
		PackageInfo:    packageInfo,
		ReadmeImages:   readmeImages,
		Search:         search.New(pool),
		Audit:          auditLog,
		Upstreams:      healthReporter,
		UpstreamCache:  upstreams,
		BlobStoreProbe: storeStates,
		AuthMiddleware: chainMiddleware(httpapi.Middleware(authSvc, authOpts), observability.TagPrincipal),
		Traffic:        rollup.NewStore(pool),
		Labels:         labels.New(pool),
		Monitor:        mon,
		Logs:           sysLogs,
		AuthRoutes:     api.RouteFunc(func(r chi.Router) { httpapi.Register(r, authSvc, authOpts) }),
		ExtraRoutes:    []api.RouteRegistrar{settingsSvc, signer, trust, hooks, osvDB},
		Integrations:   integrations(cfg, auditLog),
		Posture:        posture(authSvc, osvDB.Store, offlineOSV),
	}
	restAPI.BlobStoreTester = blobStoreTester{keyring: keyring, dialGuard: guard.CheckServiceAddr}
	// Open event streams end when their session or token stops working.
	restAPI.Revalidate = httpapi.Revalidate(authSvc)
	a.onClose(restAPI.Close)
	a.closeStreams = func() { restAPI.Close(); sysLogs.Close() }

	trusted, err := server.ParseTrustedProxies(cfg.Server.TrustedProxies)
	if err != nil {
		return nil, err
	}
	metricsPath := ""
	if cfg.Metrics.Enabled {
		metricsPath = cfg.Metrics.Path
	}
	metricsAuth, err := server.NewMetricsAuth(server.MetricsAuthOptions{
		Mode: cfg.Metrics.Auth, BearerToken: cfg.Metrics.BearerToken,
		Username: cfg.Metrics.Username, Password: cfg.Metrics.Password, AllowedCIDRs: cfg.Metrics.AllowedCIDRs,
	})
	if err != nil {
		return nil, err
	}
	if cfg.Metrics.Enabled && !metricsAuth.RequiresCredentials() && len(cfg.Metrics.AllowedCIDRs) == 0 {
		log.Warn("metrics: "+cfg.Metrics.Path+" is open to anyone and names every repository; "+
			"set metrics.auth (bearer or basic) or metrics.allowed_cidrs (docs/operations/monitoring.md)",
			"path", cfg.Metrics.Path)
	}
	if cfg.Server.DevMode {
		log.Warn("server.dev_mode is set: the public development keys are accepted; never use it in production")
	}
	a.router = server.NewRouter(server.RouterOptions{
		Logger: log, Metrics: metrics, MetricsPath: metricsPath, MetricsAuth: metricsAuth,
		AccessLogSampleRatio: cfg.Observability.AccessLog.SampleRatio,
		Health:               hc, TrustedProxies: trusted,
		API: restAPI, Formats: reg, Deps: formatDeps,
		FormatMiddleware: []func(http.Handler) http.Handler{httpapi.DownloadSessions(authSvc)},
		Security:         sharedSecurityOptions(cfg, pool, log),
		Internal:         internal,
	})

	// First administrator: from the environment, or generated.
	if err := bootstrapFromConfig(ctx, cfg, authSvc, log, os.Stderr); err != nil {
		return nil, err
	}

	// Background jobs: every node executes them, the leader schedules them.
	collector := blobgc.New(pool, blobgc.StoresFunc(func(ctx context.Context, id string) (core.BlobStore, error) {
		if id == defaultStoreID {
			return store, nil
		}
		var name string
		if err := pool.QueryRow(ctx, `SELECT name FROM blob_stores WHERE id = $1`, id).Scan(&name); err != nil {
			return nil, fmt.Errorf("blob store %s: %w", id, core.ErrNotFound)
		}
		return blobs.ByName(ctx, name)
	}), blobgc.Options{
		GracePeriod: cfg.Storage.GC.GracePeriod, BatchSize: cfg.Storage.GC.BatchSize,
		TempMaxAge: cfg.Storage.GC.TempMaxAge, Logger: log,
	})
	// Vulnerability scanning: arrival scans and repository scans run as jobs,
	// the periodic rescan as a task.
	scanner, err := buildScanner(cfg, pool, clients, deps, dockerFormat, outbox)
	if err != nil {
		return nil, err
	}
	if offlineOSV {
		// New advisories change findings: rescan once an import lands.
		osvDB.AfterImport = func() {
			if _, _, err := scanner.RescanAll(context.WithoutCancel(ctx)); err != nil {
				log.Warn("rescan after an OSV database import", "error", err)
			}
		}
	}
	if err := scanner.HandleJobs(queue, nil); err != nil {
		return nil, err
	}
	// Stop executing jobs before the services they use are closed.
	a.onClose(queue.Close)
	stopScanEvents, err := scanner.Subscribe(ctx, bus)
	if err != nil {
		return nil, err
	}
	a.onClose(stopScanEvents)
	sweepCtx, stopSweep := context.WithCancel(context.WithoutCancel(ctx))
	sweepDone := make(chan struct{})
	go func() { scanner.Run(sweepCtx); close(sweepDone) }()
	a.onClose(func() { stopSweep(); <-sweepDone })
	restAPI.Scanning = scanner
	restAPI.ImageSBOMs = scanner
	restAPI.BlastRadius = scanner
	restAPI.Lineage = lineage.New(pool)
	// License policies: versions a repository's policy refuses are
	// quarantined by a job queued when they arrive or the policy changes.
	licenses := licensepolicy.New(licensepolicy.Options{Pool: pool, Repos: repos, Components: deps.Components,
		Licenses: packageLicenses{packageInfo}, Events: bus, Notifier: outbox, Audit: auditLog, Logger: log})
	if err := licenses.HandleJobs(queue); err != nil {
		return nil, err
	}
	// Artifact promotion: copies a version into another hosted repository
	// (zero-copy within a blob store); the severity gate reads findings and
	// the target's license policy is checked before anything is copied.
	promoter := promote.New(promote.Options{
		Repos: deps.Repos, Components: deps.Components, Blobs: deps.Blobs, AuthZ: authz, Audit: auditLog,
		Formats: reg.Get, Deps: deps, Findings: promote.PGFindings{Pool: pool}, Licenses: licenses, Logger: log,
		Pool: pool, Events: bus, Notifier: outbox,
	})
	restAPI.Promoter = promoter
	// Offline bundles: an imported version is checked against the license
	// policy before the import answers, not by a job afterwards.
	bundles := bundle.New(bundle.Options{
		Repos: deps.Repos, Components: deps.Components, Blobs: deps.Blobs, AuthZ: authz, Audit: auditLog,
		Formats: reg.Get, Deps: deps, Instance: cfg.Server.BaseURL, Licenses: licenses, Logger: log,
	})
	restAPI.Bundles = bundles
	// Replication: versions of matching hosted repositories pushed as
	// bundles to other Hangar servers by the replication task.
	replicator := replication.New(replication.Options{Pool: pool, Repos: deps.Repos, Bundles: bundles, Keyring: keyring,
		AuthZ: authz, Audit: auditLog, Guard: guard, Clients: clients, Logger: log})
	restAPI.Replication = replicator
	stopLicenseEvents, err := licenses.Subscribe(ctx, bus, queue)
	if err != nil {
		return nil, err
	}
	a.onClose(stopLicenseEvents)
	mon.AddCheck(sysmon.ScannerCheck(scannerState(scanner)))
	if f, ok := reg.Get(nuget.Name); ok && scanner.Enabled() {
		if nf, ok := f.(*nuget.Format); ok {
			nf.SetAdvisories(nugetAdvisories{scanner: scanner})
		}
	}
	// npm audit answers for hosted packages from the stored findings.
	if f, ok := reg.Get(npm.Name); ok {
		if nf, ok := f.(*npm.Format); ok {
			nf.SetAdvisories(scanner)
		}
	}

	// Tasks: scheduled maintenance, cleanup policies and docker GC, executed
	// as task runs on any node. Close hands running runs back to the queue
	// before the queue stops.
	// Imports from other registries and proxy pre-warming talk to the
	// repositories through the router, as package clients do.
	var importSecrets importer.Sealer
	if keyring != nil {
		importSecrets = keyring
	}
	imports := importer.New(importer.Options{Repos: repos, Components: deps.Components, AuthZ: authz, Handler: a.router,
		BaseURL: cfg.Server.BaseURL, Secrets: importSecrets, Logger: log,
		HTTPClient: func(u string) (*http.Client, error) { return clients.ForUpstream(u, core.UpstreamHTTP{}, nil) },
		CheckURL:   func(ctx context.Context, u string) error { return guard.ValidateRemote(ctx, u, false) },
	})
	mover := blobmove.New(pool, repos, blobs.ByName, authz, log)
	backupSecrets, err := backupKeys(cfg.Security.SecretKey, nil)
	if err != nil {
		return nil, err
	}
	var backupSecret []byte
	if len(backupSecrets) > 0 {
		backupSecret = backupSecrets[0]
	}
	backups := dbbackup.New(pool, repos, deps.Components, deps.Blobs, authz, version.Get().Version, backupSecret, log)
	taskSvc, cleanupSvc, err := buildTasks(ctx, cfg, pool, queue, deps, collector, authSvc, dockerFormat, scanner, imports, mover, backups, replicator, log)
	if err != nil {
		return nil, err
	}
	// Lazy migration: a scheduled copy of a proxy's cache into a hosted
	// repository, by promotion.
	taskSvc.Register(proxycopy.TaskType, proxycopy.New(promoter, repos, authz).Executor(), tasks.TypeOptions{Creatable: true})
	a.onClose(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		taskSvc.Close(cctx)
	})
	restAPI.Tasks, restAPI.Cleanup = taskSvc, cleanupSvc

	sched := scheduler.New(pool, scheduler.Options{Logger: log, Tickers: []scheduler.Ticker{taskSvc}, OnLeader: func(lead bool) {
		leading.Store(lead)
		mon.SetLeader(lead)
	}})
	schedCtx, stopSched := context.WithCancel(context.WithoutCancel(ctx))
	schedDone := make(chan struct{})
	go func() { sched.Run(schedCtx); close(schedDone) }()
	a.onClose(func() { stopSched(); <-schedDone })

	return a, nil
}

// builtinTasks are the maintenance tasks every server has. Docker GC runs
// before blob compaction so the bytes it releases are freed once their
// grace period has passed.
var builtinTasks = []tasks.Builtin{
	{Name: "docker-gc", Type: tasks.TypeDockerGC, Schedule: "0 2 * * *", Config: dockergc.Config{OlderThanDays: dockergc.DefaultOlderThanDays},
		Description: "Delete untagged Docker manifests and unreferenced layers older than the age limit"},
	{Name: "blob-compaction", Type: tasks.TypeBlobCompaction, Schedule: "30 3 * * *",
		Description: "Delete blob bytes no asset references any more, after the grace period"},
	{Name: "auth-purge", Type: tasks.TypeAuthPurge, Schedule: "5 * * * *",
		Description: "Purge expired sessions, tokens and cleanup preview tokens, and task runs past tasks.run_retention"},
	{Name: "audit-partitions", Type: tasks.TypeAuditPartitions, Schedule: "15 0 * * *",
		Description: "Create the audit log partitions for the coming months and drop those past audit.retention"},
}

// replicationTask sends new versions to the replication targets; with none
// it finds nothing to do.
var replicationTask = tasks.Builtin{Name: "replication", Type: replication.TaskType, Schedule: "* * * * *",
	Description: "Send the versions published to replicated hosted repositories to their replication targets"}

// dockerUploadCleanupTask ends abandoned docker upload sessions and hands
// their chunks to blob GC, which frees them after its grace period.
var dockerUploadCleanupTask = tasks.Builtin{Name: "docker-upload-cleanup", Type: tasks.TypeDockerUploadCleanup, Schedule: "40 * * * *",
	Description: "End abandoned Docker upload sessions and release their chunks to blob compaction"}

// buildTasks wires the task service with every executor and the cleanup
// policy service, and makes sure the built-in tasks exist.
func buildTasks(ctx context.Context, cfg config.Config, pool *pgxpool.Pool, queue core.JobQueue, deps core.Deps,
	collector *blobgc.Collector, authSvc *auth.Service, dockerFormat *docker.Format, scanner *scanning.Service,
	imports *importer.Service, mover *blobmove.Mover, backups *dbbackup.Backup, replicator *replication.Service, log *slog.Logger,
) (*tasks.Service, *cleanup.Service, error) {
	if g := cfg.Storage.GC.GracePeriod; g > 0 && g <= docker.DefaultUploadTTL {
		log.Warn("storage.gc.grace_period should exceed the docker upload session lifetime, or blobs of uploads "+
			"still in progress can be collected", "grace_period", g, "docker_upload_ttl", docker.DefaultUploadTTL)
	}
	// Runs record the node id other screens show (server.node_id), not the
	// container host name.
	nodeID, _ := nodeIdentity(cfg)
	taskSvc := tasks.New(pool, tasks.Options{Jobs: queue, Events: deps.Events, Audit: deps.Audit, Logger: log, Node: nodeID})
	cleanupSvc := cleanup.New(pool, cleanup.Options{Repos: deps.Repos, Components: deps.Components, Tasks: taskSvc,
		Audit: deps.Audit, Coverage: authSvc, Logger: log})
	dockerGC := dockergc.New(deps.Repos, deps.Components, deps.Blobs, log)
	taskSvc.Register(tasks.TypeCleanup, cleanupSvc.Executor(), tasks.TypeOptions{})
	taskSvc.Register(tasks.TypeBlobCompaction, collector.Executor(), tasks.TypeOptions{Creatable: true})
	taskSvc.Register(tasks.TypeDockerGC, dockerGC.Executor(), tasks.TypeOptions{Creatable: true})
	taskSvc.Register(tasks.TypeAuthPurge, tasks.Func(func(ctx context.Context, x *tasks.Exec) error {
		if err := authSvc.PurgeExpired(ctx); err != nil {
			return err
		}
		n, err := cleanupSvc.PurgePreviews(ctx)
		if err != nil {
			return err
		}
		runs, err := taskSvc.PruneRuns(ctx, cfg.Tasks.RunRetention)
		x.Progress(1, fmt.Sprintf("Purged expired sessions and tokens, %d cleanup previews, %d task runs", n, runs))
		return err
	}), tasks.TypeOptions{})
	taskSvc.Register(tasks.TypeAuditPartitions, tasks.Func(func(ctx context.Context, x *tasks.Exec) error {
		created, err := audit.EnsurePartitions(ctx, pool, 2)
		if err != nil {
			return err
		}
		dropped, err := audit.DropExpiredPartitions(ctx, pool, cfg.Audit.Retention)
		x.Progress(1, fmt.Sprintf("Audit partitions ensured (%d created, %d dropped)", created, len(dropped)))
		if len(dropped) > 0 {
			x.Logf("Dropped audit partitions past audit.retention (%s): %s", cfg.Audit.Retention, strings.Join(dropped, ", "))
		}
		return err
	}), tasks.TypeOptions{})
	taskSvc.Register(scanning.TaskType, scanner.Executor(), tasks.TypeOptions{})
	taskSvc.Register(importer.TypeImport, imports.ImportExecutor(), tasks.TypeOptions{Creatable: true})
	taskSvc.Register(importer.TypePrewarm, imports.PrewarmExecutor(), tasks.TypeOptions{Creatable: true})
	taskSvc.Register(blobmove.TaskType, mover.Executor(), tasks.TypeOptions{Creatable: true})
	taskSvc.Register(dbbackup.TaskType, backups.Executor(), tasks.TypeOptions{Creatable: true})
	taskSvc.Register(replication.TaskType, replicator.Executor(), tasks.TypeOptions{})
	builtins := append(slices.Clone(builtinTasks), scanning.RescanTask, replicationTask)
	if dockerFormat != nil {
		taskSvc.Register(tasks.TypeDockerUploadCleanup, dockeruploads.Executor(dockerFormat, pool), tasks.TypeOptions{})
		builtins = append(builtins, dockerUploadCleanupTask)
	}
	if err := taskSvc.EnsureBuiltins(ctx, builtins); err != nil {
		return nil, nil, err
	}
	if err := taskSvc.Handle(); err != nil {
		return nil, nil, err
	}
	return taskSvc, cleanupSvc, nil
}

// buildScanner builds the vulnerability scanner. The OSV client goes
// through the shared outbound HTTP client factory, so http.proxy,
// http.ca_file and the address policy apply to it as to proxy remotes.
func buildScanner(cfg config.Config, pool *pgxpool.Pool, clients *httpclient.Factory, deps core.Deps, df *docker.Format,
	notifier scanning.Notifier) (*scanning.Service, error) {
	sc := cfg.Scanning
	if sc.OSV.URL == "" {
		sc.OSV.URL = osv.DefaultURL
	}
	var (
		advisories scanning.Advisories
		sourceURL  string
	)
	if sc.OSV.Source == config.OSVSourceOffline {
		advisories, sourceURL = osvdb.New(pool), osvdb.Source
		deps.Logger.Info("vulnerability scanning reads the offline OSV database (scanning.osv.source = offline)")
	} else {
		client, err := clients.ForUpstream(sc.OSV.URL, core.UpstreamHTTP{}, nil)
		if err != nil {
			return nil, fmt.Errorf("scanning.osv.url: %w", err)
		}
		c, err := osv.New(osv.Options{BaseURL: sc.OSV.URL, HTTPClient: client})
		if err != nil {
			return nil, fmt.Errorf("scanning.osv.url: %w", err)
		}
		advisories, sourceURL = c, c.BaseURL()
	}
	if !sc.Enabled {
		deps.Logger.Info("vulnerability scanning is turned off (scanning.enabled = false)")
	}
	opts, err := imageScanning(cfg, df)
	if err != nil {
		return nil, err
	}
	scanning.SetImageScanning(opts.Images != nil)
	if opts.Images != nil {
		deps.Logger.Info("container image scanning with Trivy", "trivy_url", cfg.Scanner.TrivyURL, "adapter_url", cfg.Scanner.AdapterURL,
			"registry_host", opts.RegistryHost, "platforms", opts.ImagePlatforms)
	}
	opts.Pool, opts.Advisories, opts.SourceURL, opts.Enabled = pool, advisories, sourceURL, sc.Enabled
	opts.RescanInterval, opts.InUseWindow = sc.RescanInterval, sc.InUseWindow
	opts.Events, opts.Jobs, opts.Audit, opts.Logger = deps.Events, deps.Jobs, deps.Audit, deps.Logger
	opts.Notifier = notifier
	return scanning.New(opts)
}

// blobDriver names a blob store's driver for metrics.
func blobDriver(s core.BlobStore) string {
	for range 16 { // under the per-node blob cache
		u, ok := s.(interface{ Unwrap() core.BlobStore })
		if !ok {
			break
		}
		s = u.Unwrap()
	}
	switch s.(type) {
	case *fs.Store:
		return "fs"
	case *s3.Store:
		return s3.Kind
	}
	return ""
}

// chainMiddleware runs first, then second, then the handler.
func chainMiddleware(first, second func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler { return first(second(next)) }
}

// bootstrapFromConfig creates the first administrator. With
// bootstrap.admin_user / bootstrap.admin_password it creates that user when
// no administrator exists. Otherwise, when there are no users at all, it
// creates "admin" with a one-time password (auth.EnsureInitialAdmin) and
// prints a generated password to banner (standard error) only: never
// through log, whose records are also kept for the System logs screen. It
// never changes an existing administrator.
func bootstrapFromConfig(ctx context.Context, cfg config.Config, svc *auth.Service, log *slog.Logger, banner io.Writer) error {
	if cfg.Bootstrap.AdminUser != "" {
		created, err := svc.EnsureBootstrapAdmin(ctx, cfg.Bootstrap.AdminUser, cfg.Bootstrap.AdminPassword, cfg.Bootstrap.RequirePasswordChange)
		if err != nil {
			return fmt.Errorf("bootstrap administrator %q: %w", cfg.Bootstrap.AdminUser, err)
		}
		if created {
			log.Info("bootstrap administrator created", "username", cfg.Bootstrap.AdminUser,
				"must_change_password", cfg.Bootstrap.RequirePasswordChange)
		}
		return nil
	}
	a, err := svc.EnsureInitialAdmin(ctx)
	if err != nil {
		return fmt.Errorf("initial administrator: %w", err)
	}
	if a == nil {
		return nil
	}
	writeInitialAdminBanner(banner, a)
	where := "printed to standard error"
	if a.FromFile {
		where = "read from the initial password file"
	} else if a.File != "" {
		where = "printed to standard error and written to the initial password file"
	}
	log.Warn("initial administrator created; sign in and set a new password. The one-time password was "+where,
		"username", a.Username, "password_file", a.File)
	return nil
}

// writeInitialAdminBanner prints the first administrator's credentials as a
// framed block that stands out in container logs.
func writeInitialAdminBanner(w io.Writer, a *auth.InitialAdmin) {
	const rule = "WARN ========================================================================"
	lines := []string{rule, "WARN  Hangar created the first administrator.", "WARN"}
	lines = append(lines, "WARN    username: "+a.Username)
	if a.FromFile {
		lines = append(lines,
			"WARN    password: the one stored in "+a.File,
			"WARN",
			"WARN  Sign in and set a new password; the file is deleted after the change.")
	} else {
		lines = append(lines,
			"WARN    password: "+a.Password,
			"WARN",
			"WARN  This password is shown once. Sign in and set a new password: until then",
			"WARN  the account can do nothing else.")
		if a.File != "" {
			lines = append(lines, "WARN  It is also stored in "+a.File+" (deleted after the change).")
		}
	}
	lines = append(lines, rule)
	_, _ = fmt.Fprintln(w, strings.Join(lines, "\n"))
}

// offIfZero maps a configured 0 ("off") to the negative value that turns a
// cache feature off (0 there selects the default).
func offIfZero(d time.Duration) time.Duration {
	if d == 0 {
		return -1
	}
	return d
}

// packageLicenses reads the licenses a version declares in its files.
type packageLicenses struct{ info *pkginfo.Service }

func (p packageLicenses) Licenses(ctx context.Context, repo *core.Repository, c *core.Component) ([]string, error) {
	i, err := p.info.Info(ctx, repo, c)
	if err != nil {
		return nil, err
	}
	return i.Licenses, nil
}
