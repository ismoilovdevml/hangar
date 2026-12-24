// Package api serves the JSON REST API under /api/v1, described by
// api/openapi.yaml. Every endpoint in that file is routed here; endpoints whose
// service is not wired answer 501, and paths the API does not have answer
// 404, both with the standard error body.
//
// Every request is authenticated first (session cookie via Sessions, or Basic
// / Bearer credentials via Deps.Auth) and carries its principal in the
// context. Handlers authorize with Deps.AuthZ; mutations are audited, by the
// core service that performs them or, for writes done here, by the handler.
package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/ismoilovdevml/hangar/internal/api/catalog"
	"github.com/ismoilovdevml/hangar/internal/api/pkginfo"
	"github.com/ismoilovdevml/hangar/internal/audit"
	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/health"
	"github.com/ismoilovdevml/hangar/internal/proxy"
	"github.com/ismoilovdevml/hangar/internal/search"
	"github.com/ismoilovdevml/hangar/internal/sysmon"
	"github.com/ismoilovdevml/hangar/internal/version"
	"github.com/ismoilovdevml/hangar/internal/webui"
)

// Prefix is the API base path.
const Prefix = "/api/v1"

// Catalog is the cross-repository read model (implemented by catalog.Catalog).
type Catalog interface {
	RepositoryStats(ctx context.Context) (map[string]catalog.RepoStats, error)
	ListComponents(ctx context.Context, f catalog.ComponentFilter) (core.Page[*catalog.ComponentRow], error)
	Component(ctx context.Context, id string) (*catalog.ComponentDetail, error)
	BlobStores(ctx context.Context) ([]*catalog.BlobStore, catalog.Totals, error)
	BlobStore(ctx context.Context, name string) (*catalog.BlobStore, error)
	CreateBlobStore(ctx context.Context, n catalog.NewBlobStore) (*catalog.BlobStore, error)
	UpdateBlobStore(ctx context.Context, name string, n catalog.NewBlobStore) (*catalog.BlobStore, error)
	BlobStoreTestConfig(ctx context.Context, n catalog.NewBlobStore) (cfg map[string]any, storeID string, err error)
	DeleteBlobStore(ctx context.Context, name string) error
	Overview(ctx context.Context, q catalog.OverviewQuery) (*catalog.Overview, error)
	FormatDownloads(ctx context.Context) (map[string]int64, error)
	Browse(ctx context.Context, q catalog.BrowseQuery) ([]catalog.BrowseNode, error)
	Asset(ctx context.Context, id string) (*catalog.AssetDetail, error)
	ComponentSizes(ctx context.Context, ids []string) (map[string]int64, error)
	PackageNames(ctx context.Context, repoID, after string, limit int) ([]catalog.BrowseComponent, error)
}

// PackageInfo extracts a version's README, licences and keywords from its
// stored files (implemented by pkginfo.Service).
type PackageInfo interface {
	Info(ctx context.Context, repo *core.Repository, c *core.Component) (*pkginfo.Info, error)
	// Member reads a file of the version's package archive (README images,
	// the package icon), at most limit bytes.
	Member(ctx context.Context, repo *core.Repository, c *core.Component, name string, limit int64) ([]byte, error)
	// ContainerImage describes a docker version from its stored manifests (nil when
	// they are not stored).
	ContainerImage(ctx context.Context, repo *core.Repository, namespace, name, digest, mediaType string) (*pkginfo.ContainerImage, error)
}

// Searcher runs global searches (implemented by search.Service).
type Searcher interface {
	Search(ctx context.Context, q search.Query) (*search.Result, error)
}

// AuditReader queries and exports the audit log (implemented by audit.Log).
type AuditReader interface {
	List(ctx context.Context, q audit.Query) (core.Page[core.AuditEvent], error)
	Export(ctx context.Context, q audit.Query, format string, w io.Writer) error
}

// UpstreamHealth lists proxy remote health in repository order (implemented
// by proxy.HealthReporter).
type UpstreamHealth interface {
	List(ctx context.Context, cursor string, limit int) (core.Page[proxy.HealthItem], error)
}

// UpstreamCache forgets the remote answers a proxy repository remembers
// (implemented by *proxy.Manager).
type UpstreamCache interface {
	InvalidateCache(ctx context.Context, repo *core.Repository) (proxy.CacheInvalidation, error)
}

// BlobStoreProbe reports the last health probe of a blob store by name,
// false before the store was first probed (implemented by
// *sysmon.StoreStates, filled by the System status blob storage check).
type BlobStoreProbe interface {
	BlobStoreState(name string) (sysmon.StoreState, bool)
}

// BlobStoreCheck is one step of a blob store connection test.
type BlobStoreCheck struct {
	Name    string
	Latency time.Duration
	Err     error // nil when the step passed
}

// BlobStoreTester tests a blob store configuration (the blob_stores.config
// form; it opens sealed secrets itself, as those of the stored blob store
// with id storeID) without saving it: the bucket is reachable and a test
// object can be written, read and deleted.
type BlobStoreTester interface {
	TestBlobStore(ctx context.Context, kind, storeID string, config map[string]any) ([]BlobStoreCheck, error)
}

// RouteRegistrar adds routes to the /api/v1 router. Routes registered this
// way run after authentication (the principal is in the context) and must be
// documented in api/openapi.yaml like every other route.
type RouteRegistrar interface {
	RegisterRoutes(r chi.Router)
}

// RouteFunc adapts a function to RouteRegistrar, e.g.
// api.RouteFunc(func(r chi.Router) { httpapi.Register(r, svc, opts) }).
type RouteFunc func(r chi.Router)

// RegisterRoutes implements RouteRegistrar.
func (f RouteFunc) RegisterRoutes(r chi.Router) { f(r) }

// API holds what the handlers need. Optional fields left nil make the
// endpoints that need them answer 501 not_implemented.
type API struct {
	Deps         core.Deps
	InstanceName string
	Health       *health.Checker
	Formats      []string
	Started      time.Time

	Catalog        Catalog
	PackageInfo    PackageInfo
	ReadmeImages   ReadmeImages // nil: README images are not shown
	Search         Searcher
	Audit          AuditReader
	Upstreams      UpstreamHealth
	UpstreamCache  UpstreamCache
	BlobStoreProbe BlobStoreProbe
	// BlobStoreTester serves POST /blob-stores:test; nil answers 501.
	BlobStoreTester BlobStoreTester
	// Cleanup manages cleanup policies; Tasks manages scheduled tasks and runs.
	Cleanup CleanupPolicies
	Tasks   TaskManager
	// Labels keeps the labels of configuration resources (ownership marks
	// of `hangar apply`); nil answers 501.
	Labels LabelStore
	// Monitor and Logs serve the System status and System logs screens.
	Monitor SystemMonitor
	Logs    SystemLogs
	// Scanning finds vulnerabilities and manages findings and waivers.
	Scanning Scanner
	// Promoter serves POST /components/{id}:promote; nil answers 501.
	Promoter Promoter
	// ImageSBOMs generates SBOMs of container images; nil answers 501 for them.
	ImageSBOMs ImageSBOMs
	// BlastRadius serves GET /components/{id}/dependents; nil answers 501.
	BlastRadius BlastRadius
	// Lineage serves GET /components/{id}/lineage; nil answers 501.
	Lineage Lineage
	// Bundles serves the offline bundle export and import; nil answers 501.
	Bundles Bundles
	// Replication serves /replication/targets; nil answers 501.
	Replication Replication
	// Integrations reports Kerberos, the audit syslog forwarder and Vault
	// in /system/status for system:settings:admin; nil leaves them out.
	Integrations func() Integrations
	// Posture reports the sign-in settings and the advisory source for
	// GET /security/posture; nil answers 501.
	Posture func(ctx context.Context) (*PostureSettings, error)
	// AuthMiddleware authenticates every /api/v1 request (session cookie,
	// CSRF, Bearer/Basic) and stores the principal with core.WithPrincipal.
	// When nil, only Basic/Bearer credentials are accepted, via Deps.Auth.
	AuthMiddleware func(http.Handler) http.Handler
	// Traffic serves the request, cache and upstream latency numbers of the
	// Overview screen; nil reports them as null.
	Traffic         TrafficStats
	AuthRoutes      RouteRegistrar
	ExtraRoutes     []RouteRegistrar
	EventsHeartbeat time.Duration // SSE keep-alive comment interval (default 15s)
	// Revalidate checks that the credentials of a request (session, token
	// or password) still hold and returns the principal as it stands now
	// (current roles). The event stream calls it every EventsRevalidate
	// (default 30s) and ends when it fails, so signing out, revoking a
	// token, expiry or disabling the account also ends open streams. Nil
	// never re-checks.
	Revalidate       func(ctx context.Context) (*core.Principal, error)
	EventsRevalidate time.Duration

	hubMu     sync.Mutex
	hub       *hub
	hubClosed bool
}

// Error is the error body of every API response (schema Error in openapi.yaml).
type Error struct {
	Code       string         `json:"code"`
	Message    string         `json:"message"`
	RetryAfter int            `json:"retry_after,omitempty"`
	Details    map[string]any `json:"details,omitempty"`
}

// Mount registers the API on r at Prefix.
func (a *API) Mount(r chi.Router) {
	r.Route(Prefix, func(r chi.Router) {
		if a.AuthMiddleware != nil {
			r.Use(a.AuthMiddleware)
		} else {
			r.Use(a.authenticate)
		}
		r.Use(requireSignIn, refuseReadOnlyWrites)

		r.Get("/openapi.yaml", a.openAPIYAML)
		r.Get("/openapi.json", a.openAPIJSON)
		r.Get("/automation-guide.md", a.automationGuide)

		r.Get("/system/status", a.systemStatus)
		r.Get("/system/version", func(w http.ResponseWriter, _ *http.Request) {
			WriteJSON(w, http.StatusOK, version.Get())
		})
		r.Get("/system/nodes", a.systemNodes)
		r.Get("/system/health", a.systemHealth)
		r.Get("/system/logs", a.systemLogs)
		r.Get("/formats", a.listFormats)

		r.Get("/metrics/overview", a.overview)
		r.Get("/upstreams/health", a.upstreamHealth)
		r.Get("/me/client-endpoints", a.clientEndpoints)

		r.Get("/repositories", a.listRepositories)
		r.Post("/repositories", a.createRepository)
		r.Get("/repositories/{name}", a.getRepository)
		r.Put("/repositories/{name}", a.updateRepository)
		r.Delete("/repositories/{name}", a.deleteRepository)
		r.Post("/repositories/{name}/cache:invalidate", a.invalidateRepositoryCache)
		r.Post("/repositories/{name}/bundle:export", a.exportBundle)
		r.Post("/repositories/{name}/bundle:import", a.importBundle)
		r.Get("/replication/targets", a.listReplicationTargets)
		r.Post("/replication/targets", a.createReplicationTarget)
		r.Get("/replication/targets/{name}", a.getReplicationTarget)
		r.Put("/replication/targets/{name}", a.updateReplicationTarget)
		r.Delete("/replication/targets/{name}", a.deleteReplicationTarget)
		r.Post("/replication/targets/{name}/sync", a.syncReplicationTarget)
		r.Get("/repositories/{name}/browse", a.browseRepository)
		r.Post("/repositories/{name}:scan", a.scanRepository)
		r.Get("/repositories/{name}/routing", a.getRouting)
		r.Put("/repositories/{name}/routing", a.putRouting)
		r.Delete("/repositories/{name}/routing", a.deleteRouting)
		r.Post("/repositories/{name}/routing:test", a.testRouting)
		r.Get("/repositories/{name}/routing:suggest", a.suggestRouting)

		r.Get("/blob-stores", a.listBlobStores)
		r.Post("/blob-stores", a.createBlobStore)
		r.Post("/blob-stores:test", a.testBlobStore)
		r.Get("/blob-stores/{name}", a.getBlobStore)
		r.Put("/blob-stores/{name}", a.updateBlobStore)
		r.Delete("/blob-stores/{name}", a.deleteBlobStore)
		r.Post("/blob-stores/{name}/move-repositories", a.moveRepositories)

		r.Get("/cleanup-policies", a.listCleanupPolicies)
		r.Post("/cleanup-policies", a.createCleanupPolicy)
		r.Post("/cleanup-policies/preview", a.previewCleanupPolicy)
		r.Get("/cleanup-policies/{name}", a.getCleanupPolicy)
		r.Put("/cleanup-policies/{name}", a.updateCleanupPolicy)
		r.Delete("/cleanup-policies/{name}", a.deleteCleanupPolicy)
		r.Post("/cleanup-policies/{name}/run", a.runCleanupPolicy)
		r.Post("/cleanup-policies/{name}/stop", a.stopCleanupPolicy)
		r.Get("/cleanup-policies/{name}/runs", a.listCleanupPolicyRuns)

		r.Get("/resource-labels", a.listResourceLabels)
		r.Put("/resource-labels/{kind}/{name}", a.putResourceLabels)

		r.Get("/tasks", a.listTasks)
		r.Post("/tasks", a.createTask)
		r.Get("/tasks/{id}", a.getTask)
		r.Put("/tasks/{id}", a.updateTask)
		r.Delete("/tasks/{id}", a.deleteTask)
		r.Post("/tasks/{id}/run", a.runTask)
		r.Post("/tasks/{id}/stop", a.stopTask)
		r.Get("/tasks/{id}/runs", a.listTaskRuns)
		r.Get("/tasks/{id}/runs/{run_id}", a.getTaskRun)
		r.Get("/tasks/{id}/runs/{run_id}/log", a.getTaskRunLog)
		r.Post("/lockfiles", a.parseLockfile)

		r.Get("/components", a.listComponents)
		r.Get("/components/{id}", a.getComponent)
		r.Delete("/components/{id}", a.deleteComponent)
		r.Get("/components/{id}/assets", a.listComponentAssets)
		r.Get("/components/{id}/versions", a.listComponentVersions)
		r.Get("/components/{id}/info", a.getComponentInfo)
		r.Get("/components/{id}/sbom", a.getComponentSBOM)
		r.Get("/components/{id}/dependents", a.listComponentDependents)
		r.Get("/components/{id}/lineage", a.getComponentLineage)
		r.Get("/components/{id}/preview", a.getComponentPreview)
		r.Get("/components/{id}/readme-images/{sig}", a.getReadmeImage)
		r.Get("/assets/{id}", a.getAsset)
		r.Get("/assets/{id}/preview", a.getAssetPreview)
		r.Delete("/assets/{id}", a.deleteAsset)
		r.Get("/components/{id}/findings", a.listComponentFindings)
		r.Post("/components/{id}:scan", a.scanComponent)
		r.Post("/components/{id}:promote", a.promoteComponent)
		r.Get("/promotion-requests", a.listPromotionRequests)
		r.Post("/promotion-requests/{id}/approve", a.decidePromotion(true))
		r.Post("/promotion-requests/{id}/reject", a.decidePromotion(false))

		r.Get("/findings", a.listFindings)
		r.Get("/findings/trend", a.findingTrend)
		r.Get("/findings/{id}", a.getFinding)
		r.Post("/findings/{id}/waiver", a.waiveFinding)
		r.Delete("/findings/{id}/waiver", a.revokeWaiver)
		r.Get("/findings/{id}/pullers", a.getFindingPullers)
		r.Put("/findings/{id}/assignee", a.setFindingAssignee)
		r.Delete("/findings/{id}/assignee", a.clearFindingAssignee)
		r.Get("/scanning/status", a.scanningStatus)
		r.Get("/vulnerabilities/fix-plan", a.getFixPlan)
		r.Post("/vulnerabilities/fix-plan/assign", a.assignPackage)
		r.Post("/vulnerabilities/fix-plan/waive", a.waivePackage)
		r.Get("/vulnerabilities/assignees", a.listAssignees)
		r.Get("/vulnerabilities/rescan", a.getRescan)
		r.Post("/vulnerabilities/rescan", a.startRescan)
		r.Get("/security/posture", a.getSecurityPosture)

		r.Get("/search", a.search)
		r.Get("/audit", a.listAudit)
		r.Get("/audit/export", a.exportAudit)
		r.Get("/events", a.events)
		r.Get("/nodes", a.listNodes)

		if a.AuthRoutes != nil {
			a.AuthRoutes.RegisterRoutes(r)
		}
		for _, x := range a.ExtraRoutes {
			x.RegisterRoutes(r)
		}

		r.NotFound(func(w http.ResponseWriter, r *http.Request) {
			if documented(r.Method, strings.TrimPrefix(r.URL.Path, Prefix)) {
				WriteError(w, http.StatusNotImplemented, "not_implemented", "endpoint "+r.Method+" "+r.URL.Path+" is not implemented yet")
				return
			}
			WriteError(w, http.StatusNotFound, "not_found",
				"no endpoint "+r.Method+" "+r.URL.Path+" on this server; the API is described at "+Prefix+"/openapi.yaml")
		})
		r.MethodNotAllowed(func(w http.ResponseWriter, _ *http.Request) {
			WriteError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		})
	})
}

// Close releases background resources (the event stream subscriptions) and
// ends every open event stream; later streams are refused. Call it when
// shutdown begins (server.Config.OnShutdown): an open stream never finishes
// on its own and would hold the graceful shutdown until its deadline.
func (a *API) Close() {
	a.hubMu.Lock()
	defer a.hubMu.Unlock()
	a.hubClosed = true
	if a.hub != nil {
		a.hub.close()
		a.hub = nil
	}
}

func (a *API) logger() *slog.Logger {
	if a.Deps.Logger != nil {
		return a.Deps.Logger
	}
	return slog.Default()
}

type dependency struct {
	Name      string `json:"name"`
	Status    string `json:"status"`
	LatencyMS int64  `json:"latency_ms"`
	Error     string `json:"error,omitempty"`
}

// systemStatus is schema SystemStatus in api/openapi.yaml.
type systemStatus struct {
	State         string       `json:"state"` // ok, degraded, down
	Message       string       `json:"message"`
	Version       string       `json:"version"`
	InstanceName  string       `json:"instance_name"`
	BaseURL       string       `json:"base_url"`
	RegistryHost  string       `json:"registry_host"`
	NodesUp       int          `json:"nodes_up"`
	NodesTotal    int          `json:"nodes_total"`
	Build         version.Info `json:"build"`
	UptimeSeconds int64        `json:"uptime_seconds"`
	WebUI         bool         `json:"web_ui"`
	Dependencies  []dependency `json:"dependencies"`
	// ChecksTotal and ChecksPassing count the System status checks.
	ChecksTotal   *int `json:"checks_total,omitempty"`
	ChecksPassing *int `json:"checks_passing,omitempty"`
	// Problems are the checks that are not healthy, worst first; signed-in
	// callers only, with the detail for system:cluster:read.
	Problems []sysmon.CheckState `json:"problems,omitempty"`
	// Integrations are for system:settings:admin only.
	Integrations *Integrations `json:"integrations,omitempty"`
}

// summaryState maps a System status level to SystemStatus.state.
func summaryState(level string) string {
	switch level {
	case sysmon.StatusDown:
		return "down"
	case sysmon.StatusDegraded:
		return "degraded"
	}
	return "ok"
}

// systemStatus serves GET /system/status, the state every health indicator
// of the web UI shows. It is built from the same checks as /system/nodes and
// /system/health (sysmon.Summarize), so they always agree. Without a monitor
// (tests, tools) it falls back to the readiness checks.
func (a *API) systemStatus(w http.ResponseWriter, r *http.Request) {
	build := version.Get()
	up, total := a.nodeCounts()
	st := systemStatus{
		State:         "ok",
		Message:       "All systems normal",
		Version:       build.Version,
		InstanceName:  a.InstanceName,
		BaseURL:       a.baseURL(),
		RegistryHost:  a.defaultRegistryHost(),
		NodesUp:       up,
		NodesTotal:    total,
		Build:         build,
		UptimeSeconds: int64(time.Since(a.Started).Seconds()),
		WebUI:         webui.Embedded(),
		Dependencies:  []dependency{},
	}
	// Errors name hosts, buckets and paths: only for those who may read the
	// System status screen.
	detail := a.authorize(r.Context(), core.ActionRead, core.SystemResource(core.SystemCluster)) == nil
	switch {
	case a.Monitor != nil:
		sum := a.Monitor.Rollup(r.Context())
		st.State, st.Message = summaryState(sum.Status), sum.Headline
		if sum.Total > 0 {
			st.NodesUp, st.NodesTotal = sum.Up, sum.Total
		}
		st.ChecksTotal, st.ChecksPassing = &sum.Checks, &sum.Passing
		self := a.Monitor.NodeID()
		for _, c := range sum.All {
			if c.Node != "" && c.Node != self {
				continue
			}
			d := dependency{Name: c.Name, Status: health.StatusOK}
			if c.LatencyMS != nil {
				d.LatencyMS = *c.LatencyMS
			}
			if c.Status != sysmon.StatusHealthy {
				d.Status = health.StatusFail
				if detail {
					d.Error = c.Detail
				}
			}
			st.Dependencies = append(st.Dependencies, d)
		}
		if !core.PrincipalFrom(r.Context()).IsAnonymous() {
			st.Problems = make([]sysmon.CheckState, 0, len(sum.Problems))
			for _, p := range sum.Problems {
				if !detail {
					p.Detail = ""
				}
				st.Problems = append(st.Problems, p)
			}
		}
	case a.Health != nil:
		rep := a.Health.Run(r.Context())
		var failing []string
		for _, name := range slices.Sorted(maps.Keys(rep.Checks)) {
			c := rep.Checks[name]
			d := dependency{Name: name, Status: c.Status, LatencyMS: c.LatencyMS}
			if detail {
				d.Error = c.Error
			}
			st.Dependencies = append(st.Dependencies, d)
			if c.Status != health.StatusOK {
				failing = append(failing, name)
			}
		}
		switch {
		case len(failing) == 0:
		case slices.Contains(failing, "database"):
			st.State, st.Message = "down", "Database unavailable"
		default:
			st.State, st.Message = "degraded", "Degraded: "+strings.Join(failing, ", ")
		}
	}
	if a.Integrations != nil && a.authorize(r.Context(), core.ActionAdmin, core.SystemResource(core.SystemSettings)) == nil {
		in := a.Integrations()
		if in.Kerberos.Realms == nil {
			in.Kerberos.Realms = []string{}
		}
		st.Integrations = &in
	}
	w.Header().Set("Cache-Control", "no-store")
	WriteJSON(w, http.StatusOK, st)
}

func (a *API) listFormats(w http.ResponseWriter, _ *http.Request) {
	items := make([]map[string]string, 0, len(a.Formats))
	for _, f := range a.Formats {
		items = append(items, map[string]string{"name": f})
	}
	WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

// WriteJSON writes v as JSON with status code.
func WriteJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// WriteError writes the standard error body.
func WriteError(w http.ResponseWriter, code int, errCode, msg string) {
	WriteJSON(w, code, Error{Code: errCode, Message: msg})
}

var _ UpstreamHealth = (*proxy.HealthReporter)(nil)
