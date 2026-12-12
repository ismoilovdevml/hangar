package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/service/lineage"
)

// Lineage relates model versions through their model cards.
type Lineage interface {
	Lineage(ctx context.Context, c *core.Component, repoIDs []string) (*lineage.Lineage, error)
}

var _ Lineage = (*lineage.Service)(nil)

// getComponentLineage serves GET /components/{id}/lineage: the models a
// Hugging Face model version derives from and the models, in repositories
// the caller may read, that derive from it.
func (a *API) getComponentLineage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if a.Lineage == nil {
		a.writeErr(w, r, notImplemented("model lineage"))
		return
	}
	c, repo, err := a.readableComponent(ctx, chi.URLParam(r, "id"))
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	if repo.Format != "huggingface" {
		a.writeErr(w, r, fmt.Errorf("lineage is recorded for Hugging Face models; %s is a %s repository: %w", repo.Name, repo.Format, core.ErrInvalid))
		return
	}
	repoIDs, err := a.readableRepoIDs(ctx)
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	out, err := a.Lineage.Lineage(ctx, c, repoIDs)
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, out)
}
