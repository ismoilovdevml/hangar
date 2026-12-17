package mlflow

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/modelscan"
)

// settingPickle is the repository setting for model files that may run code
// when loaded (pickles, joblib, PyTorch checkpoints, Keras Lambda layers):
// allow (record what they import), scan (refuse those importing beyond
// tensors and arrays) or deny (refuse every pickle).
const settingPickle = "pickle"

// Component attributes the scanner and the SBOM read.
const (
	// attrRequirements are the pinned Python requirements of the run's or
	// model's environment ("name==version"), from requirements.txt and
	// conda.yaml: checked against PyPI advisories.
	attrRequirements = "python_requirements"
	// attrUnsafeFiles are the files whose loading runs code beyond tensors
	// and arrays, or that are otherwise unsafe to load.
	attrUnsafeFiles = "unsafe_files"
	// attrModelScan is a file's scan result (asset attribute).
	attrModelScan = "modelscan"
)

// Config is config.format of an mlflow repository.
type Config struct {
	// Pickle rules model files that can run code when loaded (pickle,
	// Keras, ONNX with outside data): allow (the default), scan or deny.
	Pickle string `json:"pickle,omitempty"`
}

// maxRequirementsBytes bounds an environment file read.
const maxRequirementsBytes = 1 << 20

// picklePolicy is repo's rule for model files that may run code.
func picklePolicy(repo *core.Repository) modelscan.Policy {
	if s, ok := repo.Config.Format[settingPickle].(string); ok {
		return modelscan.Policy(s)
	}
	return modelscan.Allow
}

// environmentFile reports whether a file is an MLflow environment
// specification the requirements are read from.
func environmentFile(p string) bool {
	switch path.Base(p) {
	case "requirements.txt", "conda.yaml":
		return true
	}
	return false
}

// pinRE is a pinned requirement: name==version, with optional extras and
// an environment marker after it.
var pinRE = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]*)(\[[^\]]*\])?\s*==\s*([A-Za-z0-9][A-Za-z0-9.+!_-]*)\s*(;.*)?$`)

// requirements reads the pinned requirements of requirements.txt (one per
// line) or conda.yaml (the pip: list), as "name==version". Unpinned,
// ranged and URL requirements say nothing about the installed version and
// are left out.
func requirements(r io.Reader) []string {
	var out []string
	sc := bufio.NewScanner(io.LimitReader(r, maxRequirementsBytes))
	sc.Buffer(make([]byte, 0, 64<<10), maxRequirementsBytes)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if i := strings.Index(line, " #"); i >= 0 {
			line = strings.TrimSpace(line[:i])
		}
		// conda.yaml lists pip requirements as "- name==version" under pip:;
		// conda's own entries use a single "=" and do not match.
		line = strings.TrimSpace(strings.TrimPrefix(line, "- "))
		line = strings.Trim(line, `"'`)
		m := pinRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		out = append(out, m[1]+"=="+m[3])
	}
	return out
}

// merged unions two requirement lists, sorted.
func merged(have any, add []string) []string {
	set := map[string]bool{}
	switch l := have.(type) {
	case []any:
		for _, x := range l {
			if s, ok := x.(string); ok {
				set[s] = true
			}
		}
	case []string:
		for _, s := range l {
			set[s] = true
		}
	}
	for _, s := range add {
		set[s] = true
	}
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// inspection is what Hangar learned from one uploaded file.
type inspection struct {
	scan         *modelscan.Result // nil when the file holds no model code
	requirements []string
}

// inspect scans a stored file: model files with modelscan, environment
// files for their requirements. It returns an error wrapping
// core.ErrQuarantined when repo's pickle policy refuses the file.
func (h *handler) inspect(ctx context.Context, repo *core.Repository, bs core.BlobStore, p string, d core.Digest, size int64) (inspection, error) {
	var out inspection
	switch {
	case modelscan.MayHold(p):
		rc, err := bs.Get(ctx, d)
		if err != nil {
			return out, err
		}
		res := modelscan.File(p, &readerAt{r: rc}, size)
		_ = rc.Close()
		policy := picklePolicy(repo)
		if reason := res.Refusal(policy); reason != "" {
			h.Log.WarnContext(ctx, "mlflow: model file refused", "repository", repo.Name, "file", p, "policy", policy, "imports", res.Imports)
			return out, fmt.Errorf("%s is %s (pickle policy %s): %w", p, reason, policy, core.ErrQuarantined)
		}
		if res.Pickle || len(res.Hazards) > 0 {
			out.scan = &res
		}
	case environmentFile(p):
		rc, err := bs.Get(ctx, d)
		if err != nil {
			return out, err
		}
		out.requirements = requirements(rc)
		_ = rc.Close()
	}
	return out, nil
}

// unsafe reports whether a scan found code beyond tensors and arrays, or a
// hazard.
func unsafe(res *modelscan.Result) bool {
	return res != nil && (len(res.Unsafe) > 0 || len(res.Hazards) > 0)
}

// scanAttr stores a scan result as an asset attribute.
func scanAttr(res *modelscan.Result) map[string]any {
	return map[string]any{"pickle": res.Pickle, "imports": nonNil(res.Imports), "unsafe": nonNil(res.Unsafe), "hazards": nonNil(res.Hazards)}
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// readerAt reads at offsets of a ReadSeeker (modelscan reads zip
// checkpoints and headers at random offsets).
type readerAt struct {
	mu sync.Mutex
	r  io.ReadSeeker
}

func (ra *readerAt) ReadAt(p []byte, off int64) (int, error) {
	ra.mu.Lock()
	defer ra.mu.Unlock()
	if _, err := ra.r.Seek(off, io.SeekStart); err != nil {
		return 0, err
	}
	return io.ReadFull(ra.r, p)
}
