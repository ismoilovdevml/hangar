// Package mcp implements an MCP registry: the catalog of Model Context
// Protocol servers that MCP clients and the official registry's
// mcp-publisher speak (registry API v0.1, github.com/modelcontextprotocol/registry).
// A hosted repository is a company's own catalog, a proxy one caches the
// official registry (registry.modelcontextprotocol.io) and, with routing
// rules, lists only the servers a company approved; a group serves both.
//
// Routes, relative to /repository/{repo}/ ("v0" is an alias of "v0.1"):
//
//	GET  v0.1/servers                                    list (cursor, limit, search, version, updated_since)
//	GET  v0.1/servers/{serverName}/versions              versions of a server
//	GET  v0.1/servers/{serverName}/versions/{version}    one version ("latest" allowed)
//	POST v0.1/publish                                    publish a server.json (hosted; mcp-publisher posts to v0/publish)
//	POST v0.1/validate                                   check a server.json (mcp-publisher validate; no token sent)
//
// Reads carry CORS headers (any origin), as VS Code and GitHub Copilot need
// of a private registry; OPTIONS answers their preflight.
//
// {serverName} is "namespace/name" in reverse-DNS form, URL-encoded
// ("io.github.acme%2Fweather"); the plain form is accepted too.
//
// Storage: a server version is one component (namespace the server
// name's namespace, name its name, version the version) with one asset:
// the server.json a hosted repository was given at
// servers/<namespace>/<name>/<version>/server.json, or the registry's
// answer a proxy cached at servers/<namespace>/<name>/<version>/response.json.
package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats/internal/repokit"
	"github.com/ismoilovdevml/hangar/internal/routing"
)

// Name is the format identifier stored in repositories.format.
const Name = "mcp"

// DefaultRemoteURL is the registry a proxy repository caches.
const DefaultRemoteURL = "https://registry.modelcontextprotocol.io"

// Format implements core.Format.
type Format struct{}

var _ core.Format = (*Format)(nil)

// New returns the format.
func New() *Format { return &Format{} }

// Name implements core.Format.
func (f *Format) Name() string { return Name }

type handler struct {
	*repokit.Base
	log *slog.Logger
}

// Mount implements core.Format.
func (f *Format) Mount(r chi.Router, deps core.Deps) {
	log := deps.Logger
	if log == nil {
		log = slog.Default()
	}
	h := &handler{Base: repokit.NewBase(Name, deps, nil), log: log}
	for _, v := range []string{"/v0.1", "/v0"} {
		r.Get(v+"/servers", cors(h.list))
		r.Get(v+"/servers/*", cors(h.server))
		r.Options(v+"/servers", preflight)
		r.Options(v+"/servers/*", preflight)
		r.Post(v+"/publish", h.publish)
		r.Post(v+"/validate", h.validate)
	}
}

// cors lets web-based MCP clients (VS Code and GitHub Copilot read a
// registry from a browser context) read the catalog: any origin, with
// the caller's own credentials in the Authorization header, never cookies.
func cors(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Vary", "Origin")
		next(w, r)
	}
}

// preflight answers a browser's CORS preflight for the read routes.
func preflight(w http.ResponseWriter, _ *http.Request) {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Methods", "GET, OPTIONS")
	h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
	h.Set("Access-Control-Max-Age", "600")
	w.WriteHeader(http.StatusNoContent)
}

// Validate implements core.Format.
func (f *Format) Validate(repo *core.Repository) error {
	if repo.Format != Name {
		return fmt.Errorf("repository %q has format %q, not %s: %w", repo.Name, repo.Format, Name, core.ErrInvalid)
	}
	if len(repo.Config.Format) > 0 {
		return fmt.Errorf("repository %q: an MCP registry has no format settings: %w", repo.Name, core.ErrInvalid)
	}
	return nil
}

// Coordinates implements core.Format.
func (f *Format) Coordinates(a *core.Asset) core.Coordinates {
	c := core.Coordinates{Format: Name, Name: a.Path}
	parts := strings.Split(core.CleanPath(a.Path), "/")
	if len(parts) == 5 && parts[0] == "servers" {
		c.Namespace, c.Name, c.Version = parts[1], parts[2], parts[3]
	}
	return c
}

// authorize authenticates r and checks action on repo, answering on
// failure.
func (h *handler) authorize(w http.ResponseWriter, r *http.Request, repo *core.Repository, action core.Action) (*http.Request, bool) {
	ctx := r.Context()
	p, err := h.Deps.Auth.Authenticate(ctx, core.CredentialsFromRequest(r))
	if err == nil {
		err = h.Deps.AuthZ.Authorize(ctx, p, action, core.RepoResource(repo.Name))
	}
	if err != nil {
		h.fail(w, r, err)
		return r, false
	}
	ctx = core.WithPrincipal(ctx, p)
	if action == core.ActionRead && repo.Type == core.RepoGroup {
		ctx = core.WithAccessVia(ctx, repo.Name)
	}
	return r.WithContext(ctx), true
}

// fail answers err as the registry API does: {"error": "..."}.
func (h *handler) fail(w http.ResponseWriter, r *http.Request, err error) {
	if core.AnswerClientGone(w, r, h.log, err) {
		return
	}
	err = routing.Annotate(r.Context(), err)
	code := core.HTTPStatus(err)
	msg := core.Message(err)
	switch {
	case code == http.StatusUnauthorized:
		w.Header().Set("WWW-Authenticate", `Bearer realm="Hangar"`)
		msg = "authentication required: use a Hangar token as the registry token"
	case code == http.StatusTooManyRequests:
		core.SetRetryAfter(w.Header(), err)
	case code >= http.StatusInternalServerError && code != http.StatusBadGateway && code != http.StatusServiceUnavailable && code != http.StatusNotImplemented:
		h.log.ErrorContext(r.Context(), "mcp request failed", "path", r.URL.Path, "error", err)
		msg = "internal error"
	}
	writeJSON(w, code, map[string]string{"error": msg})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// begin resolves the repository of r and authorizes action on it.
func (h *handler) begin(w http.ResponseWriter, r *http.Request, action core.Action) (*core.Repository, *http.Request, bool) {
	repo := core.RepositoryFrom(r.Context())
	if repo == nil {
		h.fail(w, r, fmt.Errorf("no repository: %w", core.ErrNotFound))
		return nil, r, false
	}
	r, ok := h.authorize(w, r, repo, action)
	return repo, r, ok
}

// sources returns the hosted and proxy repositories repo reads from, in
// resolution order: repo itself, or a group's members.
func (h *handler) sources(ctx context.Context, repo *core.Repository) ([]repokit.Leaf, error) {
	if repo.Type != core.RepoGroup {
		return []repokit.Leaf{{Repo: repo}}, nil
	}
	return h.Leaves(ctx, repo)
}
