package builtin

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/formats"
)

func TestBuiltinFormatsRegisterAndMount(t *testing.T) {
	reg, err := Registry()
	if err != nil {
		t.Fatal(err)
	}
	if got := reg.Names(); !slices.Equal(got, []string{"ansible", "apk", "apt", "cargo", "composer", "conda", "cran", "docker", "go", "helm", "huggingface", "maven", "mcp", "mlflow", "npm", "nuget", "pypi", "raw", "rpm", "rubygems", "terraform"}) {
		t.Fatalf("names = %v", got)
	}
	env := coretest.NewEnv(t)
	for _, f := range reg.All() {
		repo := &core.Repository{Name: f.Name() + "-hosted", Format: f.Name(), Type: core.RepoHosted}
		if f.Name() == "huggingface" { // a Hub proxy only
			repo.Type, repo.Config.Proxy = core.RepoProxy, &core.ProxyConfig{RemoteURL: "https://huggingface.co"}
		}
		repo = env.AddRepo(t, repo)
		if err := reg.Validate(repo); err != nil {
			t.Errorf("%s: Validate = %v", f.Name(), err)
		}
	}
	// Every format is mounted behind the dispatcher; unknown repositories are 404.
	h := formats.NewHandler(env.Deps(), Formats()...)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/repository/missing/x", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("GET unknown repository = %d, want 404", rec.Code)
	}
}
