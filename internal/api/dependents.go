package api

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/scanning"
)

// BlastRadius finds the images that contain a version and who pulled it.
type BlastRadius interface {
	Dependents(ctx context.Context, c *core.Component, format string, repoIDs []string, windowDays int) (*scanning.Dependents, error)
}

var _ BlastRadius = (*scanning.Service)(nil)

// listComponentDependents serves GET /components/{id}/dependents: the
// container images, in repositories the caller may read, whose SBOM or
// findings show the version, and (with system:security:read) who pulled
// it within ?window=7d.
func (a *API) listComponentDependents(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if a.BlastRadius == nil {
		a.writeErr(w, r, notImplemented("dependents"))
		return
	}
	c, repo, err := a.readableComponent(ctx, chi.URLParam(r, "id"))
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	days, err := windowParam(r, 7)
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	repoIDs, err := a.readableRepoIDs(ctx)
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	out, err := a.BlastRadius.Dependents(ctx, c, repo.Format, repoIDs, days)
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	if a.authorizeSecurityRead(ctx) != nil {
		out.Pulls = nil // who pulled what is security data
	}
	WriteJSON(w, http.StatusOK, out)
}
