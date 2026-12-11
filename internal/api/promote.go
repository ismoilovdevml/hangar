package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/service/promote"
)

// Promoter copies a component version into another hosted repository of
// its format (internal/service/promote).
type Promoter interface {
	Promote(ctx context.Context, req promote.Request) (*promote.Result, error)
}

// promoteComponent answers POST /components/{id}:promote.
func (a *API) promoteComponent(w http.ResponseWriter, r *http.Request) {
	if a.Promoter == nil {
		a.writeErr(w, r, fmt.Errorf("promotion is not available on this server: %w", core.ErrNotImplemented))
		return
	}
	var req promote.Request
	if err := decodeJSON(w, r, &req); err != nil {
		a.writeErr(w, r, err)
		return
	}
	if req.Repository == "" {
		a.writeErr(w, r, fmt.Errorf("repository: name the target repository: %w", core.ErrInvalid))
		return
	}
	req.ComponentID = chi.URLParam(r, "id")
	if !core.IsUUID(req.ComponentID) {
		a.writeErr(w, r, fmt.Errorf("component %q: %w", req.ComponentID, core.ErrNotFound))
		return
	}
	res, err := a.Promoter.Promote(r.Context(), req)
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, res)
}
