package osvdb

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"

	"github.com/go-chi/chi/v5"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// maxImportBytes bounds an uploaded export: Debian's all.zip, the largest,
// is a few hundred MB.
const maxImportBytes = 4 << 30

// API serves the offline database's admin routes under /api/v1:
//
//	GET    /scanning/osv-database            the imported datasets
//	PUT    /scanning/osv-database/{dataset}  import an export (all.zip), replacing the dataset
//	DELETE /scanning/osv-database/{dataset}  remove a dataset
//
// Reading needs security read access, changing it security admin.
type API struct {
	Store   *Store
	AuthZ   core.AuthZ
	Audit   core.AuditLog
	Log     *slog.Logger
	Offline bool // scanning.osv.source is offline: the scanner reads this database
	// AfterImport runs after a successful import or delete (a rescan).
	AfterImport func()
}

// RegisterRoutes implements api.RouteRegistrar.
func (a *API) RegisterRoutes(r chi.Router) {
	r.Get("/scanning/osv-database", a.list)
	r.Put("/scanning/osv-database/{dataset}", a.importDataset)
	r.Delete("/scanning/osv-database/{dataset}", a.deleteDataset)
}

func (a *API) authorize(r *http.Request, action core.Action) error {
	if a.Store == nil || a.AuthZ == nil {
		return fmt.Errorf("the offline OSV database is not configured: %w", core.ErrNotImplemented)
	}
	return a.AuthZ.Authorize(r.Context(), core.PrincipalFrom(r.Context()), action, core.SystemResource(core.SystemSecurity))
}

type listing struct {
	Source   string    `json:"source"` // offline or api: what the scanner reads
	Datasets []Dataset `json:"datasets"`
}

func (a *API) list(w http.ResponseWriter, r *http.Request) {
	if err := a.authorize(r, core.ActionRead); err != nil {
		a.fail(w, r, err)
		return
	}
	ds, err := a.Store.Datasets(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	src := "api"
	if a.Offline {
		src = "offline"
	}
	writeJSON(w, http.StatusOK, listing{Source: src, Datasets: ds})
}

func (a *API) importDataset(w http.ResponseWriter, r *http.Request) {
	if err := a.authorize(r, core.ActionAdmin); err != nil {
		a.fail(w, r, err)
		return
	}
	ctx := r.Context()
	dataset := chi.URLParam(r, "dataset")
	if !ValidDataset(dataset) {
		a.fail(w, r, fmt.Errorf("dataset %q: name an OSV ecosystem such as PyPI, npm or Debian: %w", dataset, core.ErrInvalid))
		return
	}
	// zip needs random access: spool the upload.
	tmp, err := os.CreateTemp("", "hangar-osv-*.zip")
	if err != nil {
		a.fail(w, r, err)
		return
	}
	defer func() { _ = tmp.Close(); _ = os.Remove(tmp.Name()) }()
	n, err := io.Copy(tmp, http.MaxBytesReader(w, r.Body, maxImportBytes))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			err = fmt.Errorf("the export is larger than %d bytes: %w", int64(maxImportBytes), core.ErrInvalid)
		}
		a.fail(w, r, err)
		return
	}
	by := ""
	if p := core.PrincipalFrom(ctx); p != nil {
		by = p.Name
	}
	res, err := a.Store.Import(ctx, dataset, tmp, n, by)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.record(r, "scanning.osv_import", dataset, map[string]any{"vulns": res.Vulns, "packages": res.Packages, "sha256": res.SHA256, "bytes": n})
	if a.AfterImport != nil {
		a.AfterImport()
	}
	writeJSON(w, http.StatusOK, res)
}

func (a *API) deleteDataset(w http.ResponseWriter, r *http.Request) {
	if err := a.authorize(r, core.ActionAdmin); err != nil {
		a.fail(w, r, err)
		return
	}
	dataset := chi.URLParam(r, "dataset")
	if err := a.Store.Delete(r.Context(), dataset); err != nil {
		a.fail(w, r, err)
		return
	}
	a.record(r, "scanning.osv_delete", dataset, nil)
	if a.AfterImport != nil {
		a.AfterImport()
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) record(r *http.Request, action, dataset string, details map[string]any) {
	if a.Audit == nil {
		return
	}
	_ = a.Audit.Record(r.Context(), core.AuditEvent{Action: action, Target: "osv-database/" + dataset, Details: details})
}

type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (a *API) fail(w http.ResponseWriter, r *http.Request, err error) {
	log := a.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if core.AnswerClientGone(w, r, log, err) {
		return
	}
	code := core.HTTPStatus(err)
	msg := core.Message(err)
	if code == http.StatusInternalServerError {
		log.ErrorContext(r.Context(), "osv database request failed", "method", r.Method, "path", r.URL.Path, "error", err)
		msg = "internal error"
	}
	writeJSON(w, code, errorBody{Code: errorCode(err), Message: msg})
}

func errorCode(err error) string {
	switch {
	case errors.Is(err, core.ErrNotFound):
		return "not_found"
	case errors.Is(err, core.ErrInvalid):
		return "invalid_argument"
	case errors.Is(err, core.ErrUnauthenticated):
		return "unauthenticated"
	case errors.Is(err, core.ErrForbidden):
		return "forbidden"
	case errors.Is(err, core.ErrNotImplemented):
		return "not_implemented"
	}
	return "internal"
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
