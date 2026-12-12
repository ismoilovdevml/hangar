package catalog

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/api/apitest"
	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/secrets"
)

type fakeSealer struct{}

// fakeSealer records the context in the sealed value, so tests see where a
// secret was sealed for.
func (fakeSealer) Seal(at secrets.Context, p []byte) (string, error) {
	return "hgs2.fake." + at.Table + "." + at.Field + "." + strconv.Itoa(len(p)), nil
}

func TestNewBlobStoreValidate(t *testing.T) {
	neg := int64(-1)
	tests := []struct {
		name string
		in   NewBlobStore
		ok   bool
	}{
		{"fs ok", NewBlobStore{Name: "default", Kind: KindFS, FS: &FSConfig{Path: "/data/blobs"}}, true},
		{"fs relative", NewBlobStore{Name: "default", Kind: KindFS, FS: &FSConfig{Path: "data"}}, false},
		{"bad name", NewBlobStore{Name: "Bad_Name", Kind: KindFS, FS: &FSConfig{Path: "/d"}}, false},
		{"s3 ok", NewBlobStore{Name: "s3-main", Kind: KindS3, S3: &S3Config{Bucket: "b", Endpoint: "https://minio:9000"}}, true},
		{"s3 no bucket", NewBlobStore{Name: "s3-main", Kind: KindS3, S3: &S3Config{}}, false},
		{"s3 creds in endpoint", NewBlobStore{Name: "s3-main", Kind: KindS3, S3: &S3Config{Bucket: "b", Endpoint: "https://k:s@minio"}}, false},
		{"s3 half creds", NewBlobStore{Name: "s3-main", Kind: KindS3, S3: &S3Config{Bucket: "b", AccessKeyID: "k"}}, false},
		{"mixed", NewBlobStore{Name: "x1", Kind: KindFS, FS: &FSConfig{Path: "/d"}, S3: &S3Config{Bucket: "b"}}, false},
		{"bad kind", NewBlobStore{Name: "x1", Kind: "gcs"}, false},
		{"bad quota", NewBlobStore{Name: "x1", Kind: KindFS, FS: &FSConfig{Path: "/d"}, SoftQuotaBytes: &neg}, false},
	}
	for _, tt := range tests {
		err := tt.in.Validate()
		if tt.ok != (err == nil) || (err != nil && !errors.Is(err, core.ErrInvalid)) {
			t.Errorf("%s: err = %v", tt.name, err)
		}
	}
}

func TestCursor(t *testing.T) {
	c := cursor{T: time.Date(2026, 1, 2, 3, 4, 5, 6000, time.UTC), ID: "0b0b0b0b-0000-4000-8000-000000000001"}
	got, err := decodeCursor(encodeCursor(c))
	if err != nil || !got.T.Equal(c.T) || got.ID != c.ID {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := decodeCursor("e30"); !errors.Is(err, core.ErrInvalid) { // {}
		t.Errorf("empty cursor err = %v", err)
	}
}

func TestCatalogIntegration(t *testing.T) {
	pool := apitest.MigratedPool(t)
	s := apitest.Seeder{T: t, Pool: pool}
	ctx := context.Background()
	quota := int64(1 << 30)
	store := s.Store("default", "fs", &quota)
	npm := s.Repo("npm-hosted", "npm", "hosted", store)
	mvn := s.Repo("maven-releases", "maven", "hosted", store)
	group := s.Repo("npm-all", "npm", "group", "")
	apitest.Exec(t, pool, `INSERT INTO users (username, kind) VALUES ('ci-bot', 'service_account'), ('alice', 'user')`)

	now := time.Now().UTC().Truncate(time.Second)
	old := now.Add(-48 * time.Hour)
	ui1 := s.Component(npm, "@acme", "ui", "1.0.0", old, 5, "alice")
	ui2 := s.Component(npm, "@acme", "ui", "1.1.0", now.Add(-time.Hour), 50, "ci-bot")
	lib := s.Component(mvn, "com.acme", "ledger", "7.0.0", now.Add(-2*time.Hour), 7, "")
	shared := s.Blob(store, "shared", 1000, old)
	big := s.Blob(store, "big", 4000, now.Add(-time.Hour))
	s.Asset(npm, ui1, "@acme/ui/-/ui-1.0.0.tgz", shared, 1000)
	s.Asset(npm, ui2, "@acme/ui/-/ui-1.1.0.tgz", big, 4000)
	s.Asset(mvn, lib, "com/acme/ledger/7.0.0/ledger-7.0.0.jar", shared, 1000) // deduplicated
	s.Finding(lib, "CVE-2026-1", "critical")
	s.Finding(lib, "CVE-2026-2", "high")
	apitest.Exec(t, pool, `UPDATE components SET quarantined = true WHERE id = $1`, ui1)
	apitest.Exec(t, pool, `INSERT INTO audit_events (actor, action, outcome) VALUES ('alice', 'component.publish', 'error'),
		('alice', 'component.publish', 'success')`)

	c := New(pool, Options{})

	stats, err := c.RepositoryStats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st := stats[npm]; st.SizeBytes != 5000 || st.ComponentCount != 2 || stats[mvn].ComponentCount != 1 {
		t.Errorf("stats = %+v", stats)
	}

	// Last activity: the newest upload or download, and a group follows its members.
	if !stats[group].LastActivityAt.IsZero() {
		t.Errorf("group without members has activity %v", stats[group].LastActivityAt)
	}
	downloaded := now.Add(-10 * time.Minute)
	apitest.Exec(t, pool, `UPDATE assets SET created_at = $2, updated_at = $2 WHERE repo_id = $1`, npm, old)
	apitest.Exec(t, pool, `INSERT INTO asset_downloads (asset_id, repo_id, download_count, last_downloaded_at)
		SELECT id, repo_id, 1, $2 FROM assets WHERE repo_id = $1 AND path LIKE '%1.1.0.tgz'`, npm, downloaded)
	apitest.Exec(t, pool, `INSERT INTO group_members (group_id, member_id, position) VALUES ($1, $2, 0)`, group, npm)
	if stats, err = c.RepositoryStats(ctx); err != nil {
		t.Fatal(err)
	}
	if got := stats[npm].LastActivityAt; !got.Equal(downloaded) {
		t.Errorf("npm last activity = %v, want the download at %v", got, downloaded)
	}
	if got := stats[group].LastActivityAt; !got.Equal(downloaded) {
		t.Errorf("group last activity = %v, want its member's %v", got, downloaded)
	}
	if stats[mvn].LastActivityAt.IsZero() {
		t.Error("an upload counts as activity")
	}

	// Newest first, paged.
	p, err := c.ListComponents(ctx, ComponentFilter{Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Items) != 2 || p.Items[0].ID != ui2 || p.Items[1].ID != lib || p.NextCursor == "" {
		t.Fatalf("page 1 = %+v", p.Items)
	}
	if p.Items[0].PublisherKind != "service_account" || p.Items[0].Format != "npm" || p.Items[0].Repository != "npm-hosted" {
		t.Errorf("row = %+v", p.Items[0])
	}
	if sc := p.Items[1].Scan; sc.State != "findings" || sc.Critical != 1 || sc.High != 1 {
		t.Errorf("scan = %+v", sc)
	}
	p2, err := c.ListComponents(ctx, ComponentFilter{Limit: 2, Cursor: p.NextCursor})
	if err != nil || len(p2.Items) != 1 || p2.Items[0].ID != ui1 || p2.NextCursor != "" || p2.Items[0].Scan.State != "quarantined" {
		t.Fatalf("page 2 = %+v %v", p2.Items, err)
	}
	for _, sort := range []string{SortPublishedAsc, SortName, SortDownloadsDesc} {
		var ids []string
		f := ComponentFilter{Sort: sort, Limit: 1}
		for {
			pg, err := c.ListComponents(ctx, f)
			if err != nil {
				t.Fatalf("%s: %v", sort, err)
			}
			for _, it := range pg.Items {
				ids = append(ids, it.ID)
			}
			if pg.NextCursor == "" {
				break
			}
			f.Cursor = pg.NextCursor
		}
		want := map[string][]string{
			SortPublishedAsc:  {ui1, lib, ui2},
			SortName:          {lib, ui1, ui2},
			SortDownloadsDesc: {ui2, lib, ui1},
		}[sort]
		if len(ids) != 3 || ids[0] != want[0] || ids[1] != want[1] || ids[2] != want[2] {
			t.Errorf("%s order = %v, want %v", sort, ids, want)
		}
	}
	ns := "@acme"
	p, _ = c.ListComponents(ctx, ComponentFilter{RepoIDs: []string{npm}, Name: "ui", Namespace: &ns, Format: "npm", Repository: "npm-hosted"})
	if len(p.Items) != 2 {
		t.Errorf("filtered = %d", len(p.Items))
	}
	p, _ = c.ListComponents(ctx, ComponentFilter{RepoIDs: []string{}})
	if len(p.Items) != 0 {
		t.Errorf("empty allow-list = %d", len(p.Items))
	}
	if _, err := c.ListComponents(ctx, ComponentFilter{Sort: "size"}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("bad sort err = %v", err)
	}

	d, err := c.Component(ctx, ui2)
	if err != nil {
		t.Fatal(err)
	}
	if d.SizeBytes != 4000 || d.Digest != big || d.Checksums["sha256"] != big[7:] {
		t.Errorf("detail = %+v", d)
	}
	if _, err := c.Component(ctx, "nope"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("bad id err = %v", err)
	}
	if _, err := c.Component(ctx, "0b0b0b0b-0000-4000-8000-000000000001"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("missing err = %v", err)
	}

	stores, totals, err := c.BlobStores(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(stores) != 1 || stores[0].UsedBytes != 5000 || stores[0].BlobCount != 2 || stores[0].RepositoryCount != 2 ||
		stores[0].DedupSavedBytes != 1000 || stores[0].Location() != "/data" {
		t.Errorf("store = %+v", stores[0])
	}
	// The seeded blobs are two days old: the rate averages over those two days, not seven.
	if totals.CapacityBytes == nil || *totals.CapacityBytes != quota || totals.GrowthWindowDays < 1.9 || totals.GrowthWindowDays > 2.1 ||
		totals.GrowthBytesPerDay < 2400 || totals.GrowthBytesPerDay > 2600 || totals.DaysToFull == nil {
		t.Errorf("totals = %+v", totals)
	}

	if _, err := c.CreateBlobStore(ctx, NewBlobStore{Name: "default", Kind: KindFS, FS: &FSConfig{Path: "/x"}}); !errors.Is(err, core.ErrAlreadyExists) {
		t.Errorf("duplicate err = %v", err)
	}
	withSecret := NewBlobStore{Name: "s3-main", Kind: KindS3, S3: &S3Config{Bucket: "hangar", Prefix: "blobs/", AccessKeyID: "AK", SecretAccessKey: "SK"}}
	if _, err := c.CreateBlobStore(ctx, withSecret); !errors.Is(err, core.ErrNotImplemented) {
		t.Errorf("secret without sealer err = %v", err)
	}
	sealed := New(pool, Options{Sealer: fakeSealer{}})
	bs, err := sealed.CreateBlobStore(ctx, withSecret)
	if err != nil {
		t.Fatal(err)
	}
	if bs.S3 == nil || bs.S3.SecretSealed != "" || bs.S3.SecretAccessKey != "" || bs.Location() != "s3://hangar/blobs" {
		t.Errorf("created = %+v", bs.S3)
	}
	if raw := apitest.QueryString(t, pool, `SELECT config->>'secret_access_key_sealed' FROM blob_stores WHERE name = 's3-main'`); raw != "hgs2.fake.blob_stores.secret_access_key_sealed.2" {
		t.Errorf("stored secret = %q", raw)
	}
	// A connection test of an existing store uses the stored secret when the
	// key is unchanged; a new key needs its secret.
	cfg, storeID, err := sealed.BlobStoreTestConfig(ctx, NewBlobStore{Name: "s3-main", Kind: KindS3, S3: &S3Config{Bucket: "hangar", AccessKeyID: "AK", UsePathStyle: true}})
	if err != nil || cfg["secret_access_key_sealed"] != "hgs2.fake.blob_stores.secret_access_key_sealed.2" || cfg["secret_access_key"] != nil ||
		cfg["use_path_style"] != true {
		t.Errorf("test config = %v, %v", cfg, err)
	}
	if want := apitest.QueryString(t, pool, `SELECT id::text FROM blob_stores WHERE name = 's3-main'`); storeID != want {
		t.Errorf("test config store id = %q, want %q (the store the sealed secret belongs to)", storeID, want)
	}
	if _, _, err := sealed.BlobStoreTestConfig(ctx, NewBlobStore{Name: "s3-main", Kind: KindS3, S3: &S3Config{Bucket: "hangar", AccessKeyID: "OTHER"}}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("new key without secret err = %v", err)
	}
	cfg, storeID, err = sealed.BlobStoreTestConfig(ctx, NewBlobStore{Name: "new-one", Kind: KindS3, S3: &S3Config{Bucket: "b", Endpoint: "http://minio:9000", AccessKeyID: "K", SecretAccessKey: "S"}})
	if err != nil || cfg["secret_access_key"] != "S" || cfg["endpoint"] != "http://minio:9000" || storeID != "" {
		t.Errorf("new store test config = %v, %v", cfg, err)
	}
	if _, _, err := sealed.BlobStoreTestConfig(ctx, NewBlobStore{Name: "x", Kind: KindFS, FS: &FSConfig{Path: "/x"}}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("fs test err = %v", err)
	}
	if _, totals, _ = c.BlobStores(ctx); totals.CapacityBytes != nil {
		t.Errorf("capacity with an unbounded store = %v", *totals.CapacityBytes)
	}

	o, err := c.Overview(ctx, OverviewQuery{Now: now, Start: now.Add(-3 * time.Hour).Truncate(time.Hour), Bucket: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if o.UsedBytes != 5000 || o.AddedBytes24h != 4000 || o.PublishedLast24h != 2 || o.FailedPushes24h != 1 ||
		o.OpenFindings != 2 || o.CriticalFindings != 1 || o.PackagesAffected != 1 || o.Quarantined != 1 {
		t.Errorf("overview = %+v", o)
	}
	if len(o.StorageByFormat) != 2 || o.StorageByFormat[0] != (FormatBytes{"npm", 5000}) || o.StorageByFormat[1] != (FormatBytes{"maven", 1000}) {
		t.Errorf("by format = %+v", o.StorageByFormat)
	}
	var published int64
	for _, b := range o.Published {
		published += b.Count
	}
	if len(o.Published) != 4 || published != 2 {
		t.Errorf("published buckets = %+v", o.Published)
	}
	if o.Activity != (Activity{Published: 2, Cached: 0, PushesRejected: 1}) {
		t.Errorf("activity over the buckets = %+v", o.Activity)
	}
	o, err = c.Overview(ctx, OverviewQuery{Now: now, Start: now.Add(-3 * time.Hour).Truncate(time.Hour), Bucket: time.Hour,
		WindowStart: now.Add(-90 * time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if o.Activity != (Activity{Published: 1, Cached: 0, PushesRejected: 1}) {
		t.Errorf("activity over 90 minutes = %+v", o.Activity)
	}

	// Scoped to npm-hosted: its blobs, components and rejected pushes only;
	// no capacity, since quotas belong to blob stores.
	apitest.Exec(t, pool, `INSERT INTO audit_events (actor, action, target, outcome) VALUES
		('alice', 'component.publish', 'component:npm-hosted/@acme/ui@2.0.0', 'denied'),
		('alice', 'component.publish', 'repo:maven-releases', 'error')`)
	o, err = c.Overview(ctx, OverviewQuery{Now: now, Start: now.Add(-3 * time.Hour).Truncate(time.Hour), Bucket: time.Hour,
		Repos: []RepoRef{{ID: npm, Name: "npm-hosted"}}})
	if err != nil {
		t.Fatal(err)
	}
	if o.UsedBytes != 5000 || o.AddedBytes24h != 4000 || o.CapacityBytes != nil || o.PublishedLast24h != 1 || o.FailedPushes24h != 1 ||
		o.OpenFindings != 0 || o.CriticalFindings != 0 || o.PackagesAffected != 0 || o.Quarantined != 1 {
		t.Errorf("npm-hosted overview = %+v", o)
	}
	if len(o.StorageByFormat) != 1 || o.StorageByFormat[0] != (FormatBytes{"npm", 5000}) || o.Activity.PushesRejected != 1 {
		t.Errorf("npm-hosted by format = %+v, activity = %+v", o.StorageByFormat, o.Activity)
	}
	o, err = c.Overview(ctx, OverviewQuery{Now: now, Start: now.Add(-3 * time.Hour).Truncate(time.Hour), Bucket: time.Hour, Repos: []RepoRef{}})
	if err != nil {
		t.Fatal(err)
	}
	if o.UsedBytes != 0 || o.PublishedLast24h != 0 || o.FailedPushes24h != 0 || o.OpenFindings != 0 || o.Quarantined != 0 || len(o.StorageByFormat) != 0 {
		t.Errorf("empty scope overview = %+v", o)
	}

	fd, err := c.FormatDownloads(ctx)
	if err != nil || fd["npm"] != 55 || fd["maven"] != 7 {
		t.Errorf("format downloads = %v %v", fd, err)
	}
}

func TestGrowthRate(t *testing.T) {
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { v := now.Add(-d); return &v }
	cases := []struct {
		name   string
		first  *time.Time
		days   float64
		perDay int64
		growth int64
	}{
		{"no blobs", nil, 0, 0, 0},
		{"a few hours", at(6 * time.Hour), 0.25, 0, 231_000_000},
		{"two days", at(48 * time.Hour), 2, 50, 100},
		{"a month", at(30 * 24 * time.Hour), 7, 100, 700},
	}
	for _, c := range cases {
		days, perDay := growthRate(c.growth, c.first, now)
		if days != c.days || perDay != c.perDay {
			t.Errorf("%s: growthRate = %v days, %d/day; want %v, %d", c.name, days, perDay, c.days, c.perDay)
		}
	}
}
