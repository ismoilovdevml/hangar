package backup_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/db"
	"github.com/ismoilovdevml/hangar/internal/db/backup"
	"github.com/ismoilovdevml/hangar/internal/service/component"
	"github.com/ismoilovdevml/hangar/internal/service/repository"
	"github.com/ismoilovdevml/hangar/internal/service/repository/pgtest"
)

func migrateFn(pool *pgxpool.Pool) backup.Migrate {
	return func(ctx context.Context, v int64) error {
		m, err := db.NewMigrator(pool)
		if err != nil {
			return err
		}
		defer func() { _ = m.Close() }()
		return m.UpTo(ctx, v, nil)
	}
}

func count(t *testing.T, pool *pgxpool.Pool, sql string) int64 {
	t.Helper()
	var n int64
	if err := pool.QueryRow(context.Background(), sql).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func text(t *testing.T, pool *pgxpool.Pool, sql string) string {
	t.Helper()
	var s string
	if err := pool.QueryRow(context.Background(), sql).Scan(&s); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return s
}

// A backup restored into an empty database holds every row, counters kept
// by triggers are not counted twice, sequences continue where they were,
// and audit partitions come back.
func TestDumpRestore(t *testing.T) {
	ctx := context.Background()
	src := pgtest.Pool(t)
	pgtest.AddBlobStore(t, src, coretest.DefaultBlobStore, "fs", nil)
	env := coretest.NewEnv(t)
	env.AuthZ.Grant("alice", "repo:*:read", "repo:*:write", "repo:*:delete")
	repos := repository.New(src, repository.Options{})
	comps := component.New(src, component.Options{AuthZ: env.AuthZ, Audit: env.Audit, Events: env.Events,
		Blobs: coretest.SingleStore{Store: env.Blob}, FlushInterval: time.Hour})
	t.Cleanup(func() { _ = comps.Close() })
	repo, err := repos.Create(ctx, &core.Repository{Name: "raw-hosted", Format: "raw", Type: core.RepoHosted, BlobStore: coretest.DefaultBlobStore, Online: true})
	if err != nil {
		t.Fatal(err)
	}
	actx := coretest.AsUser(ctx, "alice")
	for i, body := range []string{"one", "two", "three"} {
		d, n, err := env.Blob.Put(ctx, bytes.NewReader([]byte(body)))
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := comps.Publish(actx, repo, core.PublishRequest{
			Component: &core.Component{Name: "tool", Version: string(rune('1' + i))},
			Assets:    []*core.Asset{{Path: "tool/" + body, Kind: core.AssetContent, BlobDigest: d, Size: n}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := src.Exec(ctx, `CREATE TABLE IF NOT EXISTS audit_events_203001 PARTITION OF audit_events FOR VALUES FROM ('2030-01-01') TO ('2030-02-01')`); err != nil {
		t.Fatal(err)
	}

	// A token derived from another, stored before its parent: the rows are
	// loaded in the order they are read, and the self reference still holds.
	if _, err := src.Exec(ctx, `
		WITH u AS (INSERT INTO users (username, email) VALUES ('tok', 'tok@example.com') RETURNING id),
		     p AS (INSERT INTO tokens (user_id, name, hash, prefix, expires_at)
		           SELECT id, 'parent', decode(repeat('01', 32), 'hex'), 'p', now() + interval '1 day' FROM u RETURNING id, user_id)
		INSERT INTO tokens (user_id, name, hash, prefix, expires_at, parent_id)
		SELECT user_id, 'child', decode(repeat('02', 32), 'hex'), 'c', now() + interval '1 day', id FROM p`); err != nil {
		t.Fatal(err)
	}
	if _, err := src.Exec(ctx, `UPDATE tokens SET name = 'parent2' WHERE name = 'parent'`); err != nil {
		t.Fatal(err)
	}
	if got := text(t, src, `SELECT string_agg(name, ',' ORDER BY ctid) FROM tokens WHERE name IN ('child', 'parent2')`); got != "child,parent2" {
		t.Fatalf("heap order %s, want the child first", got)
	}

	var buf bytes.Buffer
	m, err := backup.Dump(ctx, src, &buf, "test")
	if err != nil {
		t.Fatal(err)
	}
	if m.SchemaVersion == 0 || len(m.Tables) < 20 {
		t.Fatalf("manifest = version %d, %d tables", m.SchemaVersion, len(m.Tables))
	}

	dst := pgtest.EmptyPool(t)
	if _, err := backup.Restore(ctx, dst, bytes.NewReader(buf.Bytes()), migrateFn(dst)); err != nil {
		t.Fatal(err)
	}
	// Every table holds the same rows: had the counter triggers run during
	// the load, the stats tables would differ.
	for _, tb := range m.Tables {
		q := `SELECT count(*) FROM "` + tb.Name + `"`
		if got, want := count(t, dst, q), count(t, src, q); got != want || got != tb.Rows {
			t.Errorf("%s: %d rows restored, %d in the source, %d in the manifest", tb.Name, got, want, tb.Rows)
		}
		h := `SELECT md5(COALESCE(string_agg(x::text, E'\n' ORDER BY x::text), '')) FROM "` + tb.Name + `" x`
		if got, want := text(t, dst, h), text(t, src, h); got != want {
			t.Errorf("%s: restored rows differ from the source", tb.Name)
		}
	}
	if n := count(t, src, `SELECT count(*) FROM components`); n != 3 {
		t.Fatalf("source has %d components", n)
	}
	part := `SELECT count(*) FROM pg_class WHERE relname = 'audit_events_203001' AND relnamespace = current_schema()::regnamespace`
	if count(t, dst, part) != 1 {
		t.Error("audit partition not recreated")
	}
	// Sequences continue: a new row gets a fresh id in both.
	for _, s := range m.Sequences {
		q := `SELECT last_value FROM "` + s.Name + `"`
		if got, want := count(t, dst, q), count(t, src, q); got != want {
			t.Errorf("sequence %s at %d, source at %d", s.Name, got, want)
		}
	}

	// Only into an empty database.
	if _, err := backup.Restore(ctx, dst, bytes.NewReader(buf.Bytes()), migrateFn(dst)); !errors.Is(err, backup.ErrNotEmpty) {
		t.Fatalf("restore into a used database: %v", err)
	}
	// A manifest that slips DDL into a partition bound is refused.
	evil := tamperManifest(t, buf.Bytes(), func(m *backup.Manifest) {
		m.Partitions[0].Bound = "FOR VALUES FROM ('2030-01-01') TO ('2030-02-01'); DROP TABLE users"
	})
	if _, err := backup.Restore(ctx, pgtest.EmptyPool(t), bytes.NewReader(evil), migrateFn(dst)); err == nil || !strings.Contains(err.Error(), "not a range of literals") {
		t.Fatalf("restore with DDL in a bound: %v", err)
	}
	if _, err := backup.Restore(ctx, pgtest.EmptyPool(t), bytes.NewReader([]byte("junk")), migrateFn(dst)); err == nil {
		t.Fatal("junk restored")
	}
}

// An encrypted backup restores with the key (or a previous one) and is
// refused with another key, truncated or altered.
func TestEncryptedRoundTrip(t *testing.T) {
	for _, size := range []int{0, 1, 64<<10 - 1, 64 << 10, 64<<10 + 1, 300_000} {
		plain := make([]byte, size)
		for i := range plain {
			plain[i] = byte(i * 7)
		}
		key, other := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)
		var buf bytes.Buffer
		w, err := backup.Encrypt(&buf, key)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(plain)
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		sealed := buf.Bytes()
		read := func(b []byte, keys ...[]byte) ([]byte, error) {
			r, err := backup.OpenArchive(bytes.NewReader(b), keys, false)
			if err != nil {
				return nil, err
			}
			return io.ReadAll(r)
		}
		if got, err := read(sealed, other, key); err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("size %d: round trip %v", size, err)
		}
		if _, err := read(sealed, other); !errors.Is(err, backup.ErrNoKey) {
			t.Fatalf("size %d: other key: %v", size, err)
		}
		if size > 0 {
			if _, err := read(sealed[:len(sealed)-1], key); err == nil {
				t.Fatalf("size %d: truncated backup opened", size)
			}
			bad := bytes.Clone(sealed)
			bad[len(bad)/2+20] ^= 1
			if _, err := read(bad, key); err == nil {
				t.Fatalf("size %d: altered backup opened", size)
			}
		}
		if size > 64<<10 {
			// Dropping the last chunk is caught too.
			cut := len(sealed) - (len(sealed)-38)%(64<<10+16)
			if _, err := read(sealed[:cut], key); err == nil {
				t.Fatalf("size %d: backup without its last chunk opened", size)
			}
		}
	}
}

// tamperManifest rewrites the manifest of a plain backup.
func tamperManifest(t *testing.T, b []byte, change func(*backup.Manifest)) []byte {
	t.Helper()
	gr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gr)
	var out bytes.Buffer
	gw := gzip.NewWriter(&out)
	tw := tar.NewWriter(gw)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Name == "MANIFEST.json" {
			var m backup.Manifest
			if err := json.Unmarshal(body, &m); err != nil {
				t.Fatal(err)
			}
			change(&m)
			if body, err = json.Marshal(&m); err != nil {
				t.Fatal(err)
			}
			hdr.Size = int64(len(body))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// With a key, a backup that is not encrypted is refused unless allowed.
func TestPlainRefusedWithKey(t *testing.T) {
	key := bytes.Repeat([]byte{1}, 32)
	if _, err := backup.OpenArchive(bytes.NewReader([]byte("plain")), [][]byte{key}, false); !errors.Is(err, backup.ErrPlain) {
		t.Fatalf("plain with a key: %v", err)
	}
	for _, c := range []struct {
		keys  [][]byte
		allow bool
	}{{nil, false}, {[][]byte{key}, true}} {
		r, err := backup.OpenArchive(bytes.NewReader([]byte("plain")), c.keys, c.allow)
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := io.ReadAll(r); string(b) != "plain" {
			t.Fatalf("read %q", b)
		}
	}
}
