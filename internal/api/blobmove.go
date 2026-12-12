package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/tasks"
	"github.com/ismoilovdevml/hangar/internal/tasks/blobmove"
)

// moveRepositories serves POST /blob-stores/{name}/move-repositories: it
// writes the store's move task (blobmove.TaskName) with the repositories
// asked for and starts a run, which the Tasks screen and /tasks follow.
func (a *API) moveRepositories(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	store := chi.URLParam(r, "name")
	if err := a.authorizeMutation(ctx, core.ActionAdmin, core.SystemResource(core.SystemBlobStores),
		"blobstore.move_repositories", "blobstore:"+store); err != nil {
		a.writeErr(w, r, err)
		return
	}
	if a.Tasks == nil || a.Catalog == nil {
		a.writeErr(w, r, notImplemented("moving repositories between blob stores"))
		return
	}
	var in struct {
		Repositories []string `json:"repositories"`
	}
	if err := decodeJSON(w, r, &in); err != nil {
		a.writeErr(w, r, err)
		return
	}
	if _, err := a.Catalog.BlobStore(ctx, store); err != nil {
		a.writeErr(w, r, err)
		return
	}
	cfg, err := json.Marshal(blobmove.Config{Store: store, Repositories: in.Repositories})
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	name := blobmove.TaskName(store)
	input := tasks.Input{Name: name, Type: blobmove.TaskType, Config: cfg,
		Description: "Move repositories to the blob store " + store}
	t, err := a.Tasks.Get(ctx, name)
	switch {
	case errors.Is(err, core.ErrNotFound):
		_, err = a.Tasks.Create(ctx, input)
	case err != nil:
	case t.LastRun != nil && t.LastRun.Active():
		err = tasks.ErrActiveRun
	default:
		_, err = a.Tasks.Update(ctx, name, input)
	}
	if err != nil {
		a.writeTaskErr(w, r, err)
		return
	}
	run, err := a.Tasks.Trigger(ctx, name, core.PrincipalFrom(ctx).Name)
	if err != nil {
		a.writeTaskErr(w, r, err)
		return
	}
	WriteJSON(w, http.StatusAccepted, run)
}
