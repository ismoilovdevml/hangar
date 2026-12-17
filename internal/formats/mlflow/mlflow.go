// Package mlflow implements an MLflow artifact store: the artifact service
// API MLflow clients (mlflow, mlflow-skinny) speak to an http(s) artifact
// root, served under /repository/{repo}/. Runs, logged models and the model
// versions registered from them keep their files in Hangar, with checksums,
// access control, quarantine, offline bundles and the rest of a hosted
// repository; experiments, runs and the model registry stay in the MLflow
// tracking server.
//
// Routes, relative to the repository root:
//
//	GET    api/2.0/mlflow-artifacts/artifacts?path={dir}   list a directory
//	GET    api/2.0/mlflow-artifacts/artifacts/{path}       download a file
//	PUT    api/2.0/mlflow-artifacts/artifacts/{path}       upload a file
//	DELETE api/2.0/mlflow-artifacts/artifacts[/{path}]     delete a file or a directory
//
// An experiment's artifact location is
// https://{host}/repository/{repo}/api/2.0/mlflow-artifacts/artifacts/{dir}
// (mlflow server --default-artifact-root, or create_experiment's
// artifact_location); clients then read and write it directly with the
// credentials they send to the tracking server (MLFLOW_TRACKING_USERNAME and
// MLFLOW_TRACKING_PASSWORD, or MLFLOW_TRACKING_TOKEN). Multipart and
// presigned transfers are not offered: clients ask the server-info route,
// get 404, and use plain PUT and GET.
//
// Model files that may run code when loaded (pickles, joblib, PyTorch and
// Keras checkpoints) are scanned on upload: the imports and hazards are kept
// on the file, and the repository setting pickle (allow, scan, deny) refuses
// them as Hugging Face repositories do. The pinned requirements of a
// model's requirements.txt and conda.yaml are kept on the component
// (python_requirements) and checked against PyPI advisories by the
// vulnerability scanner, and listed in its CycloneDX SBOM.
//
// Component model: the files of one run ({experiment}/{run}/artifacts/...)
// or one logged model ({experiment}/models/{model}/artifacts/...) are one
// component, namespace the experiment, name the run or model id; other
// paths are stored without a component.
package mlflow

import (
	"fmt"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats/internal/repokit"
	"github.com/ismoilovdevml/hangar/internal/modelscan"
)

// Name is the format identifier stored in repositories.format.
const Name = "mlflow"

// artifactsRoot is the artifact service's route, relative to the repository.
const artifactsRoot = "api/2.0/mlflow-artifacts/artifacts"

// maxArtifactBytes bounds one uploaded file: model weights reach tens of GB.
const maxArtifactBytes = 64 << 30

// Component attributes.
const (
	attrKind       = "kind"          // run or model
	attrExperiment = "experiment_id" // the experiment the files belong to
)

// owner is the component a path belongs to.
type owner struct {
	experiment, id, kind string
}

// ownerOf returns the run or logged model of an artifact path.
func ownerOf(p string) (owner, bool) {
	segs := strings.Split(p, "/")
	switch {
	case len(segs) >= 5 && segs[1] == "models" && segs[3] == "artifacts":
		return owner{experiment: segs[0], id: segs[2], kind: "model"}, true
	case len(segs) >= 4 && segs[2] == "artifacts" && segs[1] != "models":
		return owner{experiment: segs[0], id: segs[1], kind: "run"}, true
	}
	return owner{}, false
}

// Format implements core.Format for MLflow artifact stores.
type Format struct{}

var _ core.Format = (*Format)(nil)

// New returns the MLflow format.
func New() *Format { return &Format{} }

// Name implements core.Format.
func (f *Format) Name() string { return Name }

// Validate implements core.Format: hosted repositories, no format settings.
func (f *Format) Validate(repo *core.Repository) error {
	if repo.Format != Name {
		return fmt.Errorf("repository %q has format %q, not %s: %w", repo.Name, repo.Format, Name, core.ErrInvalid)
	}
	if repo.Type != core.RepoHosted {
		return fmt.Errorf("repository %q: MLflow artifact stores are hosted repositories (an artifact root has no upstream to proxy): %w", repo.Name, core.ErrInvalid)
	}
	for k, v := range repo.Config.Format {
		if k != settingPickle {
			return fmt.Errorf("repository %q: unknown mlflow setting %q (%s): %w", repo.Name, k, settingPickle, core.ErrInvalid)
		}
		if s, _ := v.(string); !modelscan.Policy(s).Valid() {
			return fmt.Errorf("repository %q: %s must be allow, scan or deny: %w", repo.Name, settingPickle, core.ErrInvalid)
		}
	}
	return nil
}

// Coordinates implements core.Format: the run or model and the file in it.
func (f *Format) Coordinates(a *core.Asset) core.Coordinates {
	p := core.CleanPath(a.Path)
	c := core.Coordinates{Format: Name, Name: p}
	if o, ok := ownerOf(p); ok {
		c.Namespace, c.Name = o.experiment, o.id
		c.Extra = map[string]string{"kind": o.kind, "experiment_id": o.experiment, "file": p}
	}
	return c
}

// Mount implements core.Format. Routes are relative to /repository/{repo}/.
func (f *Format) Mount(r chi.Router, deps core.Deps) {
	h := &handler{Base: repokit.NewBase(Name, deps, nil)}
	r.Get("/"+artifactsRoot, h.list)
	r.Delete("/"+artifactsRoot, h.remove)
	r.Get("/"+artifactsRoot+"/*", h.get)
	r.Head("/"+artifactsRoot+"/*", h.get)
	r.Put("/"+artifactsRoot+"/*", h.put)
	r.Delete("/"+artifactsRoot+"/*", h.remove)
}

type handler struct {
	*repokit.Base
}
