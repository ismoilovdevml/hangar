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
	Requests(ctx context.Context, q promote.RequestQuery) ([]*promote.PendingRequest, error)
	Approve(ctx context.Context, id, note string) (*promote.Result, error)
	Reject(ctx context.Context, id, note string) (*promote.PendingRequest, error)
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
	if res.Pending {
		WriteJSON(w, http.StatusAccepted, res)
		return
	}
	WriteJSON(w, http.StatusOK, res)
}

// listPromotionRequests answers GET /promotion-requests.
func (a *API) listPromotionRequests(w http.ResponseWriter, r *http.Request) {
	if a.Promoter == nil {
		a.writeErr(w, r, fmt.Errorf("promotion is not available on this server: %w", core.ErrNotImplemented))
		return
	}
	if err := requireUser(r.Context()); err != nil {
		a.writeErr(w, r, err)
		return
	}
	limit, err := limitParam(r)
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	items, err := a.Promoter.Requests(r.Context(), promote.RequestQuery{Status: r.URL.Query().Get("status"), Limit: limit})
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

// decidePromotion answers POST /promotion-requests/{id}/approve and /reject.
func (a *API) decidePromotion(approve bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if a.Promoter == nil {
			a.writeErr(w, r, fmt.Errorf("promotion is not available on this server: %w", core.ErrNotImplemented))
			return
		}
		var in struct {
			Note string `json:"note"`
		}
		if r.ContentLength != 0 {
			if err := decodeJSON(w, r, &in); err != nil {
				a.writeErr(w, r, err)
				return
			}
		}
		id := chi.URLParam(r, "id")
		if approve {
			res, err := a.Promoter.Approve(r.Context(), id, in.Note)
			if err != nil {
				a.writeErr(w, r, err)
				return
			}
			WriteJSON(w, http.StatusOK, res)
			return
		}
		pr, err := a.Promoter.Reject(r.Context(), id, in.Note)
		if err != nil {
			a.writeErr(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, pr)
	}
}
