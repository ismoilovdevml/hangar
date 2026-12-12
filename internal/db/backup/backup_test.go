package backup_test

import (
	"bytes"
	"context"
	"errors"
	"io"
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
			r, err := backup.OpenArchive(bytes.NewReader(b), keys)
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
