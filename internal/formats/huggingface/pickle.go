package huggingface

import (
	"context"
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

// remoteCode reports a file that trust_remote_code would run: Python
// source or bytecode.
func remoteCode(file string) bool {
	ext := strings.ToLower(path.Ext(file))
	return ext == ".py" || ext == ".pyc"
}

// picklePolicy is repo's rule for pickle files.
func picklePolicy(repo *core.Repository) modelscan.Policy {
	if s, ok := repo.Config.Format[settingPickle].(string); ok {
		return modelscan.Policy(s)
	}
	return modelscan.Allow
}

// verdicts remembers scans by blob digest: a file's bytes do not change.
type verdicts struct {
	mu sync.Mutex
	m  map[core.Digest]modelscan.Result
}

const maxVerdicts = 4096

func (v *verdicts) get(d core.Digest) (modelscan.Result, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	r, ok := v.m[d]
	return r, ok
}

func (v *verdicts) put(d core.Digest, r modelscan.Result) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.m == nil || len(v.m) >= maxVerdicts {
		v.m = map[core.Digest]modelscan.Result{}
	}
	v.m[d] = r
}

// checkPickle refuses file (stored as blob d of size bytes) when repo's
// pickle policy does: a pickle in a repository that accepts none, or one
// that imports more than tensors and arrays need.
func (h *handler) checkPickle(ctx context.Context, repo *core.Repository, file string, d core.Digest, size int64) error {
	if denyRemoteCode(repo) && remoteCode(file) {
		return fmt.Errorf("%s is Python code that trust_remote_code would run (remote_code policy deny): %w", file, core.ErrQuarantined)
	}
	policy := picklePolicy(repo)
	if policy == "" || policy == modelscan.Allow || !modelscan.MayHold(file) {
		return nil
	}
	res, ok := h.pickles.get(d)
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
		h.pickles.put(d, res)
	}
	if reason := res.Refusal(policy); reason != "" {
		h.log.WarnContext(ctx, "huggingface: pickle refused", "repository", repo.Name, "file", file, "policy", policy, "imports", res.Imports)
		return fmt.Errorf("%s is %s (pickle policy %s): %w", file, reason, policy, core.ErrQuarantined)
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
