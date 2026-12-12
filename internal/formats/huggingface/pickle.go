package huggingface

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"strings"
	"sync"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/modelscan"
)

// Config is config.format of a Hugging Face repository.
type Config struct {
	// Pickle rules pickle files, and ONNX models and chat templates that
	// are unsafe to load: allow (the default), scan or deny.
	Pickle string `json:"pickle,omitempty"`
	// RemoteCode rules Python files (modeling_*.py, ...) that
	// trust_remote_code=True runs: allow (the default) or deny.
	RemoteCode string `json:"remote_code,omitempty"`
	// Gated rules models whose authors gate access behind accepting their
	// terms: allow (the default) or deny.
	Gated string `json:"gated,omitempty"`
}

// The keys of Config.
const (
	settingPickle     = "pickle"
	settingRemoteCode = "remote_code"
	settingGated      = "gated"
)

// denyGated reports whether repo refuses gated models.
func denyGated(repo *core.Repository) bool {
	s, _ := repo.Config.Format[settingGated].(string)
	return s == "deny"
}

// denyRemoteCode reports whether repo refuses Python files.
func denyRemoteCode(repo *core.Repository) bool {
	s, _ := repo.Config.Format[settingRemoteCode].(string)
	return s == "deny"
}

// remoteCode reports a file that trust_remote_code would run or load:
// Python source or bytecode, or a native extension module.
func remoteCode(file string) bool {
	switch strings.ToLower(path.Ext(file)) {
	case ".py", ".pyc", ".pyo", ".pyw", ".so", ".pyd":
		return true
	}
	return false
}

func remoteCodeRefusal(file string) error {
	return fmt.Errorf("%s is code that trust_remote_code would run (remote_code policy deny): %w", file, core.ErrQuarantined)
}

// autoMapFile reports a configuration whose auto_map makes
// trust_remote_code load model classes from code (this repository's, or
// another's named "repo--module.Class").
func autoMapFile(file string) bool {
	return strings.HasSuffix(strings.ToLower(path.Base(file)), "config.json")
}

// maxConfigJSON bounds a configuration read for its auto_map.
const maxConfigJSON = 16 << 20

// picklePolicy is repo's rule for pickle files.
func picklePolicy(repo *core.Repository) modelscan.Policy {
	if s, ok := repo.Config.Format[settingPickle].(string); ok {
		return modelscan.Policy(s)
	}
	return modelscan.Allow
}

// verdicts remembers scans by blob digest and the check a file's name
// selects (modelscan.Kind): bytes scanned as one kind say nothing of the
// same bytes under a name of another kind.
type verdicts struct {
	mu sync.Mutex
	m  map[string]modelscan.Result
}

func verdictKey(d core.Digest, file string) string {
	return string(d) + "\x00" + modelscan.Kind(file)
}

const maxVerdicts = 4096

func (v *verdicts) get(key string) (modelscan.Result, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	r, ok := v.m[key]
	return r, ok
}

func (v *verdicts) put(key string, r modelscan.Result) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.m == nil || len(v.m) >= maxVerdicts {
		v.m = map[string]modelscan.Result{}
	}
	v.m[key] = r
}

// checkPickle refuses file (stored as blob d of size bytes) when repo's
// pickle policy does: a pickle in a repository that accepts none, or one
// that imports more than tensors and arrays need.
func (h *handler) checkPickle(ctx context.Context, repo *core.Repository, file string, d core.Digest, size int64) error {
	if denyRemoteCode(repo) {
		if remoteCode(file) {
			return remoteCodeRefusal(file)
		}
		if autoMapFile(file) {
			if err := h.checkAutoMap(ctx, repo, file, d); err != nil {
				return err
			}
		}
	}
	policy := picklePolicy(repo)
	if policy == "" || policy == modelscan.Allow || !modelscan.MayHold(file) {
		return nil
	}
	key := verdictKey(d, file)
	res, ok := h.pickles.get(key)
	if !ok {
		bs, err := h.deps.Blobs.ForRepository(ctx, repo)
		if err != nil {
			return err
		}
		rc, err := bs.Get(ctx, d)
		if err != nil {
			return err
		}
		res = modelscan.File(file, &readerAt{r: rc}, size)
		_ = rc.Close()
		h.pickles.put(key, res)
	}
	if reason := res.Refusal(policy); reason != "" {
		h.log.WarnContext(ctx, "huggingface: pickle refused", "repository", repo.Name, "file", file, "policy", policy, "imports", res.Imports)
		return fmt.Errorf("%s is %s (pickle policy %s): %w", file, reason, policy, core.ErrQuarantined)
	}
	return nil
}

// checkAutoMap refuses a configuration with an auto_map, or one that
// cannot be read as JSON (transformers would not load it either).
func (h *handler) checkAutoMap(ctx context.Context, repo *core.Repository, file string, d core.Digest) error {
	key := string(d) + "\x00auto_map"
	res, ok := h.pickles.get(key)
	if !ok {
		bs, err := h.deps.Blobs.ForRepository(ctx, repo)
		if err != nil {
			return err
		}
		rc, err := bs.Get(ctx, d)
		if err != nil {
			return err
		}
		b, err := io.ReadAll(io.LimitReader(rc, maxConfigJSON+1))
		_ = rc.Close()
		if err != nil {
			return err
		}
		var top map[string]json.RawMessage
		switch {
		case len(b) > maxConfigJSON || json.Unmarshal(b, &top) != nil:
			res.Hazards = []string{"a configuration that cannot be read"}
		case top["auto_map"] != nil:
			res.Hazards = []string{"a configuration whose auto_map loads model code"}
		}
		h.pickles.put(key, res)
	}
	if len(res.Hazards) > 0 {
		return fmt.Errorf("%s is %s (remote_code policy deny): %w", file, res.Hazards[0], core.ErrQuarantined)
	}
	return nil
}

// readerAt reads a blob at offsets by seeking it.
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
