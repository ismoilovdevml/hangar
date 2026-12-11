package terraform

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// rootModulesPath is the module registry base URL that service discovery
// announces.
const rootModulesPath = "/terraform/modules/v1/"

// repoSeparator splits "<repo>__<namespace>", the namespace of a module
// address at the host root.
const repoSeparator = "__"

// discovery answers GET /.well-known/terraform.json (remote service
// discovery): where the module registry is. The path is relative, so
// Terraform resolves it against the host it asked, whatever name or TLS
// terminator it reached Hangar through.
func (h *handler) discovery(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"modules.v1": rootModulesPath})
}

// rootModules serves the module registry at the host root:
// /terraform/modules/v1/<repo>__<namespace>/<name>/<system>/... is
// /repository/<repo>/v1/modules/<namespace>/<name>/<system>/....
func (f *Format) rootModules(w http.ResponseWriter, r *http.Request, h *handler) {
	rest := chi.URLParam(r, "*")
	first, tail, ok := strings.Cut(rest, "/")
	repo, ns, okSep := strings.Cut(first, repoSeparator)
	if !ok || !okSep || repo == "" || ns == "" || tail == "" || f.forward == nil {
		h.writeError(w, r, fmt.Errorf("module address must be <host>/<repository>%s<namespace>/<name>/<system>: %w", repoSeparator, core.ErrNotFound))
		return
	}
	f.forward(w, r, repo, "v1/modules/"+ns+"/"+tail)
}
