package osvdb_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/scanning/osv"
	"github.com/ismoilovdevml/hangar/internal/scanning/osvdb"
	"github.com/ismoilovdevml/hangar/internal/service/repository/pgtest"
)

// export builds an OSV export: one JSON file per advisory.
func export(t *testing.T, vulns ...map[string]any) *bytes.Reader {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, v := range vulns {
		w, err := zw.Create(v["id"].(string) + ".json")
		if err != nil {
			t.Fatal(err)
		}
		_ = json.NewEncoder(w).Encode(v)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(buf.Bytes())
}

func affected(eco, name string, events ...map[string]string) map[string]any {
	return map[string]any{"package": map[string]string{"ecosystem": eco, "name": name},
		"ranges": []any{map[string]any{"type": "ECOSYSTEM", "events": events}}}
}

func TestImportAndQuery(t *testing.T) {
	ctx := context.Background()
	s := osvdb.New(pgtest.Pool(t))

	pypi := export(t,
		map[string]any{"id": "GHSA-dj-1", "modified": "2026-11-01T00:00:00Z", "summary": "SQL injection",
			"affected": []any{affected("PyPI", "Django", map[string]string{"introduced": "4.0"}, map[string]string{"fixed": "4.2.17"})}},
		map[string]any{"id": "PYSEC-old", "modified": "2026-01-01T00:00:00Z", "withdrawn": "2026-02-01T00:00:00Z",
			"affected": []any{affected("PyPI", "django", map[string]string{"introduced": "0"})}},
		map[string]any{"id": "GHSA-req-1", "modified": "2026-10-01T00:00:00Z",
			"affected": []any{map[string]any{"package": map[string]string{"ecosystem": "PyPI", "name": "requests"}, "versions": []string{"2.31.0"}}}},
	)
	res, err := s.Import(ctx, "PyPI", pypi, int64(pypi.Len()), "admin")
	if err != nil {
		t.Fatal(err)
	}
	if res.Vulns != 3 || res.Packages != 2 || res.Replaced || res.Newest == nil || len(res.SHA256) != 64 {
		t.Fatalf("import = %+v", res)
	}
	deb := export(t, map[string]any{"id": "DSA-5555-1", "modified": "2026-12-01T00:00:00Z",
		"affected": []any{affected("Debian:12", "openssl", map[string]string{"introduced": "0"}, map[string]string{"fixed": "3.0.15-1~deb12u1"})}})
	if _, err := s.Import(ctx, "Debian", deb, int64(deb.Len()), "admin"); err != nil {
		t.Fatal(err)
	}

	// Names normalize as the OSV API compares them; withdrawn advisories
	// and unaffected versions do not match.
	refs, err := s.QueryBatch(ctx, []osv.Query{
		{Package: osv.Package{Ecosystem: "PyPI", Name: "django"}, Version: "4.1.3"},
		{Package: osv.Package{Ecosystem: "PyPI", Name: "Django"}, Version: "4.2.17"},
		{Package: osv.Package{Ecosystem: "PyPI", Name: "Requests"}, Version: "2.31.0"},
		{Package: osv.Package{Ecosystem: "Debian:12", Name: "openssl"}, Version: "3.0.14-1~deb12u2"},
		{Package: osv.Package{Ecosystem: "Debian:11", Name: "openssl"}, Version: "1.1.1n-0+deb11u5"},
		{Package: osv.Package{Ecosystem: "npm", Name: "left-pad"}, Version: "1.0.0"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"GHSA-dj-1"}, nil, {"GHSA-req-1"}, {"DSA-5555-1"}, nil, nil}
	for i, w := range want {
		var got []string
		for _, r := range refs[i] {
			got = append(got, r.ID)
		}
		if len(got) != len(w) || (len(w) == 1 && got[0] != w[0]) {
			t.Errorf("query %d = %v, want %v", i, got, w)
		}
	}
	v, err := s.Vuln(ctx, "GHSA-dj-1")
	if err != nil || v.Summary != "SQL injection" || len(v.Affected) != 1 {
		t.Fatalf("vuln = %+v %v", v, err)
	}

	// Re-importing a dataset replaces it: advisories it no longer holds go.
	again := export(t, map[string]any{"id": "GHSA-req-1", "modified": "2026-12-10T00:00:00Z",
		"affected": []any{map[string]any{"package": map[string]string{"ecosystem": "PyPI", "name": "requests"}, "versions": []string{"2.31.0"}}}})
	res, err = s.Import(ctx, "PyPI", again, int64(again.Len()), "admin")
	if err != nil || !res.Replaced || res.Vulns != 1 {
		t.Fatalf("reimport = %+v %v", res, err)
	}
	if _, err := s.Vuln(ctx, "GHSA-dj-1"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("dropped advisory still served: %v", err)
	}
	ds, err := s.Datasets(ctx)
	if err != nil || len(ds) != 2 || ds[0].Name != "Debian" || ds[1].Name != "PyPI" || ds[1].Vulns != 1 {
		t.Fatalf("datasets = %+v %v", ds, err)
	}
	if err := s.Delete(ctx, "Debian"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Vuln(ctx, "DSA-5555-1"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("deleted dataset's advisory still served: %v", err)
	}
	if err := s.Delete(ctx, "Debian"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("second delete = %v", err)
	}

	// Refused: not a zip, an empty export, a bad dataset name, a file that
	// is no advisory.
	bad := export(t)
	for _, c := range []struct {
		name string
		data []byte
	}{
		{"PyPI", []byte("not a zip")},
		{"PyPI", func() []byte { b := make([]byte, bad.Len()); _, _ = bad.Read(b); return b }()},
		{"../etc", nil},
	} {
		r := bytes.NewReader(c.data)
		if _, err := s.Import(ctx, c.name, r, int64(r.Len()), "admin"); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("import %s %d bytes = %v, want invalid", c.name, len(c.data), err)
		}
	}
	var junk bytes.Buffer
	zw := zip.NewWriter(&junk)
	w, _ := zw.Create("x.json")
	_, _ = w.Write([]byte(`{"summary": "no id"}`))
	_ = zw.Close()
	if _, err := s.Import(ctx, "PyPI", bytes.NewReader(junk.Bytes()), int64(junk.Len()), "admin"); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("advisory without id = %v", err)
	}
	// A failed import leaves the dataset as it was.
	if ds, _ := s.Datasets(ctx); len(ds) != 1 || ds[0].Vulns != 1 {
		t.Fatalf("after failed imports = %+v", ds)
	}
}
