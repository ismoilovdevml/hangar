package blobmove_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/service/component"
	"github.com/ismoilovdevml/hangar/internal/service/repository"
	"github.com/ismoilovdevml/hangar/internal/service/repository/pgtest"
	"github.com/ismoilovdevml/hangar/internal/tasks"
	"github.com/ismoilovdevml/hangar/internal/tasks/blobmove"
)

// byName resolves a repository to the store its row names, as the blob
// store registry does.
type byName map[string]core.BlobStore

func (s byName) ForRepository(_ context.Context, repo *core.Repository) (core.BlobStore, error) {
	if st := s[repo.BlobStore]; st != nil {
		return st, nil
	}
	return nil, fmt.Errorf("store %q: %w", repo.BlobStore, core.ErrNotFound)
}

// failingPut is a store whose writes fail, as a full disk or a lost bucket.
type failingPut struct{ core.BlobStore }

func (failingPut) Put(context.Context, io.Reader) (core.Digest, int64, error) {
	return "", 0, errors.New("disk full")
}

func (s byName) open(_ context.Context, name string) (core.BlobStore, error) {
	if st := s[name]; st != nil {
		return st, nil
	}
	return nil, fmt.Errorf("store %q: %w", name, core.ErrNotFound)
}

type fixture struct {
	t      *testing.T
	pool   *pgxpool.Pool
	stores byName
	repos  *repository.Service
	comps  *component.Service
	tasks  *tasks.Service
	ctx    context.Context
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	pool := pgtest.Pool(t)
	pgtest.AddBlobStore(t, pool, "old", "fs", nil)
	pgtest.AddBlobStore(t, pool, "new", "fs", nil)
	f := &fixture{t: t, pool: pool, stores: byName{"old": coretest.NewMemBlobStore(), "new": coretest.NewMemBlobStore()},
		ctx: coretest.AsUser(context.Background(), "admin")}
	f.repos = repository.New(pool, repository.Options{})
	f.comps = component.New(pool, component.Options{Blobs: f.stores, FlushInterval: time.Hour})
	t.Cleanup(func() { _ = f.comps.Close() })
	jobs := coretest.NewJobQueue()
	jobs.RunInline = true
	f.tasks = tasks.New(pool, tasks.Options{Jobs: jobs, Heartbeat: 20 * time.Millisecond})
	t.Cleanup(func() { f.tasks.Close(context.Background()) })
	f.tasks.Register(blobmove.TaskType, blobmove.New(pool, f.repos, f.stores.open, nil, nil).Executor(), tasks.TypeOptions{Creatable: true})
	if err := f.tasks.Handle(); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) repo(name string) *core.Repository {
	f.t.Helper()
	in := &core.Repository{Name: name, Format: "raw", Type: core.RepoHosted, BlobStore: "old", Online: true}
	in.Config.Hosted = &core.HostedConfig{WritePolicy: core.WriteAllow}
	r, err := f.repos.Create(f.ctx, in)
	if err != nil {
		f.t.Fatal(err)
	}
	return r
}

// publish stores content in repo's current store and publishes it at path.
func (f *fixture) publish(repoName, path, content string) core.Digest {
	f.t.Helper()
	repo, err := f.repos.Get(f.ctx, repoName)
	if err != nil {
		f.t.Fatal(err)
	}
	d, n, err := f.stores[repo.BlobStore].Put(f.ctx, strings.NewReader(content))
	if err != nil {
		f.t.Fatal(err)
	}
	if _, _, err := f.comps.Publish(f.ctx, repo, core.PublishRequest{Assets: []*core.Asset{{Path: path, Kind: core.AssetContent, BlobDigest: d, Size: n}}}); err != nil {
		f.t.Fatal(err)
	}
	return d
}

func (f *fixture) refs(store string, d core.Digest) (int64, bool) {
	f.t.Helper()
	var n int64
	var deleted bool
	err := f.pool.QueryRow(context.Background(), `SELECT ref_count, soft_deleted_at IS NOT NULL FROM blobs b JOIN blob_stores s ON s.id = b.store_id
WHERE s.name = $1 AND b.digest = $2`, store, string(d)).Scan(&n, &deleted)
	if err != nil {
		f.t.Fatalf("blob %s in %s: %v", d, store, err)
	}
	return n, deleted
}

func (f *fixture) move(store string, repos ...string) *tasks.Run {
	f.t.Helper()
	cfg, _ := json.Marshal(blobmove.Config{Store: store, Repositories: repos})
	name := blobmove.TaskName(store)
	if _, err := f.tasks.Get(f.ctx, name); errors.Is(err, core.ErrNotFound) {
		if _, err := f.tasks.Create(f.ctx, tasks.Input{Name: name, Type: blobmove.TaskType, Config: cfg}); err != nil {
			f.t.Fatal(err)
		}
	} else if _, err := f.tasks.Update(f.ctx, name, tasks.Input{Name: name, Type: blobmove.TaskType, Config: cfg}); err != nil {
		f.t.Fatal(err)
	}
	run, err := f.tasks.Trigger(f.ctx, name, "admin")
	if err != nil {
		f.t.Fatal(err)
	}
	deadline := time.Now().Add(60 * time.Second)
	for {
		r, err := f.tasks.GetRun(context.Background(), name, run.ID)
		if err != nil {
			f.t.Fatal(err)
		}
		if !r.Active() {
			return r
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("run stuck: %+v", r)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A move copies the blobs, moves their references and switches the
// repository; content shared with a repository that stays keeps its
// reference in the old store, and the moved repository serves from the new.
func TestMoveRepository(t *testing.T) {
	f := newFixture(t)
	f.repo("raw-move")
	f.repo("raw-stay")
	a := f.publish("raw-move", "a.bin", "alpha")
	b := f.publish("raw-move", "b.bin", "beta")
	f.publish("raw-move", "b-again.bin", "beta") // two assets, one blob
	shared := f.publish("raw-move", "shared.bin", "shared")
	f.publish("raw-stay", "shared.bin", "shared")

	run := f.move("new", "raw-move", "raw-stay-not-listed-is-fine-too")
	if run.Status != tasks.StatusFailed || !strings.Contains(run.Message, "raw-stay-not-listed-is-fine-too") {
		t.Fatalf("a missing repository: run %s %q", run.Status, run.Message)
	}
	repo, _ := f.repos.Get(f.ctx, "raw-move")
	if repo.BlobStore != "new" {
		t.Fatalf("raw-move is in %q after the run, want new (it comes before the missing one)", repo.BlobStore)
	}

	for _, c := range []struct {
		d          core.Digest
		store      string
		refs       int64
		softDelete bool
	}{
		{a, "new", 1, false}, {b, "new", 2, false}, {shared, "new", 1, false},
		{a, "old", 0, true}, {b, "old", 0, true}, {shared, "old", 1, false},
	} {
		if n, del := f.refs(c.store, c.d); n != c.refs || del != c.softDelete {
			t.Errorf("%s in %s: %d references (deleted %v), want %d (%v)", c.d, c.store, n, del, c.refs, c.softDelete)
		}
	}
	rc, err := f.stores["new"].Get(f.ctx, b)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(got) != "beta" {
		t.Fatalf("new store holds %q", got)
	}

	// Publishing after the move goes to the new store.
	c := f.publish("raw-move", "c.bin", "gamma")
	if n, _ := f.refs("new", c); n != 1 {
		t.Fatalf("a publish after the move: %d references in the new store", n)
	}

	// Moving again is a no-op.
	run = f.move("new", "raw-move")
	if run.Status != tasks.StatusSucceeded {
		t.Fatalf("second move: %s %q", run.Status, run.Message)
	}
	var res blobmove.Result
	_ = json.Unmarshal(run.Result, &res)
	if len(res.Already) != 1 || res.BlobsCopied != 0 {
		t.Fatalf("second move result: %+v", res)
	}
}

// The switch refuses while the target lacks a blob the repository
// references, naming it, and changes nothing.
func TestSwitchNeedsEveryBlob(t *testing.T) {
	f := newFixture(t)
	f.repo("raw-move")
	d := f.publish("raw-move", "a.bin", "alpha")
	err := f.repos.MoveBlobStore(f.ctx, "raw-move", "new")
	missing, ok := repository.IsMissingBlobs(err)
	if !ok || len(missing.Digests) != 1 || missing.Digests[0] != d || !errors.Is(err, core.ErrAlreadyExists) {
		t.Fatalf("switch without copies: %v", err)
	}
	repo, _ := f.repos.Get(f.ctx, "raw-move")
	if repo.BlobStore != "old" {
		t.Fatalf("repository moved to %q without its blobs", repo.BlobStore)
	}
	if n, _ := f.refs("old", d); n != 1 {
		t.Fatalf("old store references: %d", n)
	}
	if err := f.repos.MoveBlobStore(f.ctx, "raw-move", "nowhere"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("unknown store: %v", err)
	}
}

// A copy recorded hours ago (a long move) still counts at the switch, within
// MovePinWindow; one recorded longer ago is checked again.
func TestSwitchAfterLongCopy(t *testing.T) {
	f := newFixture(t)
	f.repo("raw-move")
	d := f.publish("raw-move", "a.bin", "alpha")
	record := func(age string) {
		t.Helper()
		if _, err := f.pool.Exec(f.ctx, `
INSERT INTO blobs AS b (store_id, digest, size, ref_count, soft_deleted_at)
SELECT s.id, $1, 5, 0, now() - $2::interval FROM blob_stores s WHERE s.name = 'new'
ON CONFLICT (store_id, digest) DO UPDATE SET soft_deleted_at = now() - $2::interval`, string(d), age); err != nil {
			t.Fatal(err)
		}
	}
	record("13 hours")
	if _, ok := repository.IsMissingBlobs(f.repos.MoveBlobStore(f.ctx, "raw-move", "new")); !ok {
		t.Fatal("a copy recorded beyond the window was taken as safe")
	}
	record("3 hours")
	if err := f.repos.MoveBlobStore(f.ctx, "raw-move", "new"); err != nil {
		t.Fatalf("switch after a three-hour copy: %v", err)
	}
}

// A copy that fails leaves no row in the target: MoveBlobStore trusts rows,
// so one would let another repository's move switch to bytes never written.
func TestFailedCopyRecordsNothing(t *testing.T) {
	f := newFixture(t)
	f.repo("raw-move")
	d := f.publish("raw-move", "a.bin", "alpha")
	f.stores["new"] = failingPut{f.stores["new"]}
	if run := f.move("new", "raw-move"); run.Status != tasks.StatusFailed || !strings.Contains(run.Message, "disk full") {
		t.Fatalf("run: %s %q", run.Status, run.Message)
	}
	var rows int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM blobs b JOIN blob_stores s ON s.id = b.store_id
WHERE s.name = 'new' AND b.digest = $1`, string(d)).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("a failed copy left %d rows in the target", rows)
	}
}

func TestParse(t *testing.T) {
	for _, bad := range []string{`{}`, `{"store":"s"}`, `{"store":"s","repositories":["Bad Name"]}`, `[]`} {
		if _, err := blobmove.Parse(json.RawMessage(bad)); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("Parse(%s) = %v", bad, err)
		}
	}
	c, err := blobmove.Parse(json.RawMessage(`{"store":"s","repositories":["b-repo","a-repo","b-repo"]}`))
	if err != nil || len(c.Repositories) != 2 || c.Repositories[0] != "a-repo" {
		t.Fatalf("Parse sorted and deduplicated: %+v %v", c, err)
	}
	if n := blobmove.TaskName(strings.Repeat("x", 63)); len(n) > 63 {
		t.Fatalf("TaskName too long: %d", len(n))
	}
}
