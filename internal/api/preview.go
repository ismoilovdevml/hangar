package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/parquet-go/parquet-go"
	"github.com/parquet-go/parquet-go/format"

	"github.com/ismoilovdevml/hangar/internal/core"
)

const (
	previewRows = 50
	// previewCell bounds a cell's text.
	previewCell = 200
	// previewTextBytes bounds what is read of a text file.
	previewTextBytes = 1 << 20
	// previewColumns bounds the columns shown.
	previewColumns = 100
	// previewRowGroups bounds the row groups looked at: a file of many empty
	// ones would otherwise cost a read each.
	previewRowGroups = 64
	// previewReadBytes bounds what is read of a parquet file in all.
	previewReadBytes = 128 << 20
)

// previewRowGroupBytes refuses to decode a row group, or a column chunk of
// one, that says it is this large uncompressed: fifty rows never need it.
var previewRowGroupBytes int64 = 64 << 20

// PreviewColumn is a column of a preview.
type PreviewColumn struct {
	Name string `json:"name"`
	Type string `json:"type,omitempty"`
}

// Preview is the head of a data file: its columns and first rows.
type Preview struct {
	Path    string          `json:"path"`
	Format  string          `json:"format"`
	Columns []PreviewColumn `json:"columns"`
	Rows    [][]string      `json:"rows"`
	// TotalRows is the file's row count when its format records it
	// (parquet), else -1.
	TotalRows int64 `json:"total_rows"`
	// Truncated: the file has more rows, or columns, than shown.
	Truncated bool `json:"truncated"`
}

// previewFormat is the format of a data file Hangar previews, by extension.
func previewFormat(p string) string {
	switch strings.ToLower(path.Ext(p)) {
	case ".parquet":
		return "parquet"
	case ".csv":
		return "csv"
	case ".tsv":
		return "tsv"
	case ".jsonl", ".ndjson":
		return "jsonl"
	}
	return ""
}

// getAssetPreview serves GET /assets/{id}/preview: the columns and first
// rows of a data file by itself, such as a Parquet or CSV file in a raw
// repository, which belongs to no version.
func (a *API) getAssetPreview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	d, repo, err := a.readableAsset(ctx, chi.URLParam(r, "id"))
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	format := previewFormat(d.Path)
	if format == "" {
		a.writeErr(w, r, fmt.Errorf("%s is not a parquet, CSV, TSV or JSON Lines file: %w", d.Path, core.ErrInvalid))
		return
	}
	if d.Component != nil {
		c, err := a.Deps.Components.GetComponentByID(ctx, d.Component.ID)
		if err != nil {
			a.writeErr(w, r, err)
			return
		}
		if c.Quarantined {
			a.writeErr(w, r, fmt.Errorf("%s is quarantined: %w", c.Name, core.ErrQuarantined))
			return
		}
	}
	bs, err := a.Deps.Blobs.ForRepository(ctx, repo)
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	out, err := preview(ctx, bs, &core.Asset{Path: d.Path, BlobDigest: core.Digest(d.BlobDigest), Size: d.Size}, format)
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	out.Path = d.Path
	WriteJSON(w, http.StatusOK, out)
}

// getComponentPreview serves GET /components/{id}/preview?path=: the
// columns and first rows of a data file of a version (parquet, CSV, TSV,
// JSON Lines), such as the splits of a Hugging Face dataset.
func (a *API) getComponentPreview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	c, repo, err := a.readableComponent(ctx, chi.URLParam(r, "id"))
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	p := r.URL.Query().Get("path")
	format := previewFormat(p)
	if format == "" {
		a.writeErr(w, r, fmt.Errorf("path: a parquet, CSV, TSV or JSON Lines file of the version: %w", core.ErrInvalid))
		return
	}
	if c.Quarantined {
		a.writeErr(w, r, fmt.Errorf("%s is quarantined: %w", c.Name, core.ErrQuarantined))
		return
	}
	asset, err := a.Deps.Components.GetAsset(ctx, repo.ID, p)
	if err != nil || asset.ComponentID != c.ID {
		a.writeErr(w, r, fmt.Errorf("file %q of this version: %w", p, core.ErrNotFound))
		return
	}
	bs, err := a.Deps.Blobs.ForRepository(ctx, repo)
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	out, err := preview(ctx, bs, asset, format)
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	out.Path = p
	WriteJSON(w, http.StatusOK, out)
}

func preview(ctx context.Context, bs core.BlobStore, asset *core.Asset, format string) (*Preview, error) {
	rc, err := bs.Get(ctx, asset.BlobDigest)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	switch format {
	case "parquet":
		return previewParquet(&budgetReaderAt{r: &seekReaderAt{r: rc}, left: previewReadBytes}, asset.Size)
	case "jsonl":
		return previewJSONL(io.LimitReader(rc, previewTextBytes))
	default:
		comma := ','
		if format == "tsv" {
			comma = '\t'
		}
		return previewCSV(io.LimitReader(rc, previewTextBytes), comma, format)
	}
}

// seekReaderAt reads at offsets of a blob opened for reading.
type seekReaderAt struct {
	mu sync.Mutex
	r  io.ReadSeeker
}

func (s *seekReaderAt) ReadAt(p []byte, off int64) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.r.Seek(off, io.SeekStart); err != nil {
		return 0, err
	}
	return io.ReadFull(s.r, p)
}

// budgetReaderAt fails reads once left bytes were read: a file whose
// metadata points far and wide cannot make a preview read it all.
type budgetReaderAt struct {
	mu   sync.Mutex
	r    io.ReaderAt
	left int64
}

func (b *budgetReaderAt) ReadAt(p []byte, off int64) (int, error) {
	b.mu.Lock()
	if int64(len(p)) > b.left {
		b.mu.Unlock()
		return 0, errPreviewBudget
	}
	b.left -= int64(len(p))
	b.mu.Unlock()
	return b.r.ReadAt(p, off)
}

var errPreviewBudget = errors.New("the preview read its share of the file")

func cell(s string) string {
	if len(s) <= previewCell {
		return s
	}
	cut := previewCell
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func previewParquet(r io.ReaderAt, size int64) (out *Preview, err error) {
	defer func() {
		// A malformed file must not take the server down.
		if v := recover(); v != nil {
			out, err = nil, fmt.Errorf("not a readable parquet file: %w", core.ErrInvalid)
		}
	}()
	f, err := parquet.OpenFile(r, size, parquet.SkipPageIndex(true), parquet.SkipBloomFilters(true))
	if err != nil {
		return nil, fmt.Errorf("not a readable parquet file: %w", core.ErrInvalid)
	}
	out = &Preview{Format: "parquet", Rows: [][]string{}, TotalRows: f.NumRows()}
	leaves := f.Schema().Columns()
	for i, col := range leaves {
		if i == previewColumns {
			out.Truncated = true
			break
		}
		typ := ""
		if leaf, ok := f.Schema().Lookup(col...); ok {
			typ = leaf.Node.Type().String()
		}
		out.Columns = append(out.Columns, PreviewColumn{Name: strings.Join(col, "."), Type: typ})
	}
	md := f.Metadata()
	shown := len(out.Columns)
	for i, rg := range f.RowGroups() {
		if len(out.Rows) >= previewRows {
			break
		}
		// Every row group read is checked, not only the first: an empty
		// first one must not let a huge second one through.
		if i == previewRowGroups || i >= len(md.RowGroups) || oversized(md.RowGroups[i]) {
			out.Truncated = true
			return out, nil
		}
		rows := rg.Rows()
		buf := make([]parquet.Row, previewRows-len(out.Rows))
		n, rerr := rows.ReadRows(buf)
		_ = rows.Close()
		for _, row := range buf[:n] {
			cells := make([][]string, shown)
			for _, v := range row {
				c := v.Column()
				if c < 0 || c >= shown {
					continue
				}
				s := "null"
				if !v.IsNull() {
					s = v.String()
				}
				cells[c] = append(cells[c], s)
			}
			line := make([]string, shown)
			for i, vs := range cells {
				line[i] = cell(strings.Join(vs, ", "))
			}
			out.Rows = append(out.Rows, line)
		}
		if errors.Is(rerr, errPreviewBudget) {
			out.Truncated = true
			return out, nil
		}
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return nil, fmt.Errorf("reading the rows: %w", core.ErrInvalid)
		}
	}
	out.Truncated = out.Truncated || int64(len(out.Rows)) < out.TotalRows
	return out, nil
}

// oversized reports a row group, or one of its column chunks, larger
// uncompressed than a preview decodes.
func oversized(rg format.RowGroup) bool {
	if rg.TotalByteSize > previewRowGroupBytes {
		return true
	}
	for _, c := range rg.Columns {
		if c.MetaData.TotalUncompressedSize > previewRowGroupBytes {
			return true
		}
	}
	return false
}

func previewCSV(r io.Reader, comma rune, format string) (*Preview, error) {
	cr := csv.NewReader(r)
	cr.Comma = comma
	cr.FieldsPerRecord = -1
	cr.LazyQuotes = true
	out := &Preview{Format: format, Rows: [][]string{}, TotalRows: -1}
	head, err := cr.Read()
	if err != nil {
		return nil, fmt.Errorf("not a readable %s file: %w", strings.ToUpper(format), core.ErrInvalid)
	}
	for i, h := range head {
		if i == previewColumns {
			out.Truncated = true
			break
		}
		out.Columns = append(out.Columns, PreviewColumn{Name: cell(h)})
	}
	for {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			// The read stopped mid-record (the size bound) or a line is malformed.
			out.Truncated = true
			return out, nil //nolint:nilerr // the rows read so far are the preview
		}
		if len(out.Rows) == previewRows {
			out.Truncated = true
			return out, nil
		}
		line := make([]string, len(out.Columns))
		for i := range line {
			if i < len(rec) {
				line[i] = cell(rec[i])
			}
		}
		out.Rows = append(out.Rows, line)
	}
}

func previewJSONL(r io.Reader) (*Preview, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), previewTextBytes)
	out := &Preview{Format: "jsonl", Rows: [][]string{}, TotalRows: -1}
	index := map[string]int{}
	var objects []map[string]json.RawMessage
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		if len(objects) == previewRows {
			out.Truncated = true
			break
		}
		var obj map[string]json.RawMessage
		if json.Unmarshal(line, &obj) != nil {
			if len(objects) == 0 {
				return nil, fmt.Errorf("not a JSON Lines file of objects: %w", core.ErrInvalid)
			}
			out.Truncated = true
			break
		}
		keys := make([]string, 0, len(obj))
		for k := range obj {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if _, ok := index[k]; !ok {
				if len(index) == previewColumns {
					out.Truncated = true
					continue
				}
				index[k] = len(out.Columns)
				out.Columns = append(out.Columns, PreviewColumn{Name: cell(k)})
			}
		}
		objects = append(objects, obj)
	}
	if len(objects) == 0 {
		return nil, fmt.Errorf("not a JSON Lines file of objects: %w", core.ErrInvalid)
	}
	for _, obj := range objects {
		line := make([]string, len(out.Columns))
		for k, v := range obj {
			i, ok := index[k]
			if !ok {
				continue
			}
			var s string
			if json.Unmarshal(v, &s) != nil {
				s = string(v)
			}
			line[i] = cell(s)
		}
		out.Rows = append(out.Rows, line)
	}
	return out, nil
}
