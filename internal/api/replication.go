package api

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/ismoilovdevml/hangar/internal/replication"
)

// Replication manages replication targets (replication.Service).
type Replication interface {
	List(ctx context.Context) ([]*replication.Target, error)
	Get(ctx context.Context, name string) (*replication.Target, error)
	Create(ctx context.Context, in replication.TargetInput) (*replication.Target, error)
	Update(ctx context.Context, name string, in replication.TargetInput) (*replication.Target, error)
	Delete(ctx context.Context, name string) error
	Replicate(ctx context.Context, name string) (int, error)
}

var _ Replication = (*replication.Service)(nil)

func (a *API) replication(w http.ResponseWriter, r *http.Request) bool {
	if a.Replication == nil {
		a.writeErr(w, r, notImplemented("replication"))
		return false
	}
	return true
}

func (a *API) listReplicationTargets(w http.ResponseWriter, r *http.Request) {
	if !a.replication(w, r) {
		return
	}
	out, err := a.Replication.List(r.Context())
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (a *API) createReplicationTarget(w http.ResponseWriter, r *http.Request) {
	if !a.replication(w, r) {
		return
	}
	var in replication.TargetInput
	if err := decodeJSON(w, r, &in); err != nil {
		a.writeErr(w, r, err)
		return
	}
	t, err := a.Replication.Create(r.Context(), in)
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	WriteJSON(w, http.StatusCreated, t)
}

func (a *API) getReplicationTarget(w http.ResponseWriter, r *http.Request) {
	if !a.replication(w, r) {
		return
	}
	t, err := a.Replication.Get(r.Context(), chi.URLParam(r, "name"))
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, t)
}

func (a *API) updateReplicationTarget(w http.ResponseWriter, r *http.Request) {
	if !a.replication(w, r) {
		return
	}
	var in replication.TargetInput
	if err := decodeJSON(w, r, &in); err != nil {
		a.writeErr(w, r, err)
		return
	}
	t, err := a.Replication.Update(r.Context(), chi.URLParam(r, "name"), in)
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, t)
}

func (a *API) deleteReplicationTarget(w http.ResponseWriter, r *http.Request) {
	if !a.replication(w, r) {
		return
	}
	if err := a.Replication.Delete(r.Context(), chi.URLParam(r, "name")); err != nil {
		a.writeErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) syncReplicationTarget(w http.ResponseWriter, r *http.Request) {
	if !a.replication(w, r) {
		return
	}
	n, err := a.Replication.Replicate(r.Context(), chi.URLParam(r, "name"))
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"sent": n})
}
