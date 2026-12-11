package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/service/bundle"
)

// Bundles exports and imports offline bundles.
type Bundles interface {
	Plan(ctx context.Context, repository string, sel bundle.Selection) (*bundle.Manifest, *core.Repository, error)
	Export(ctx context.Context, w io.Writer, m *bundle.Manifest, repo *core.Repository) (*bundle.ExportResult, error)
	Import(ctx context.Context, r io.Reader, target string) (*bundle.ImportResult, error)
}

var _ Bundles = (*bundle.Service)(nil)

// exportBundle serves POST /repositories/{name}/bundle:export: the bundle
// of the selected versions (all when none is named), as a download.
func (a *API) exportBundle(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if a.Bundles == nil {
		a.writeErr(w, r, notImplemented("bundles"))
		return
	}
	var sel bundle.Selection
	if r.ContentLength != 0 {
		if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&sel); err != nil && err != io.EOF {
			a.writeErr(w, r, fmt.Errorf("body: %w: %w", err, core.ErrInvalid))
			return
		}
	}
	m, repo, err := a.Bundles.Plan(ctx, chi.URLParam(r, "name"), sel)
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	name := fmt.Sprintf("%s-%s.hangar-bundle.tar.gz", repo.Name, time.Now().UTC().Format("20060102-150405"))
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("X-Hangar-Bundle-Components", fmt.Sprint(len(m.Components)))
	w.Header().Set("X-Hangar-Bundle-Blobs", fmt.Sprint(len(m.Blobs)))
	if _, err := a.Bundles.Export(ctx, w, m, repo); err != nil {
		// The status is sent: the truncated gzip stream makes the import fail.
		a.logger().ErrorContext(ctx, "bundle export failed mid-stream", "repository", repo.Name, "error", err)
		panic(http.ErrAbortHandler)
	}
}

// importBundle serves POST /repositories/{name}/bundle:import with the
// bundle as the body (application/octet-stream).
func (a *API) importBundle(w http.ResponseWriter, r *http.Request) {
	if a.Bundles == nil {
		a.writeErr(w, r, notImplemented("bundles"))
		return
	}
	res, err := a.Bundles.Import(r.Context(), r.Body, chi.URLParam(r, "name"))
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, res)
}
