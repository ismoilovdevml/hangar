package api

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/parquet-go/parquet-go"

	"github.com/ismoilovdevml/hangar/internal/core"
)

type previewRow struct {
	ID    int64    `parquet:"id"`
	Text  string   `parquet:"text"`
	Label *string  `parquet:"label,optional"`
	Tags  []string `parquet:"tags,list"`
}

func TestPreviewParquet(t *testing.T) {
	var buf bytes.Buffer
	w := parquet.NewGenericWriter[previewRow](&buf, parquet.MaxRowsPerRowGroup(40))
	pos := "positive"
	rows := make([]previewRow, 120)
	for i := range rows {
		rows[i] = previewRow{ID: int64(i), Text: "review " + strings.Repeat("x", i%3), Tags: []string{"a", "b"}}
		if i%2 == 0 {
			rows[i].Label = &pos
		}
	}
	rows[1].Text = strings.Repeat("é", 300)
	if _, err := w.Write(rows); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	p, err := previewParquet(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if p.TotalRows != 120 || len(p.Rows) != previewRows || !p.Truncated || len(p.Columns) != 4 {
		t.Fatalf("preview = %d rows of %d, truncated %v, columns %+v", len(p.Rows), p.TotalRows, p.Truncated, p.Columns)
	}
	if p.Columns[0].Name != "id" || p.Columns[0].Type == "" || !strings.HasPrefix(p.Columns[3].Name, "tags") {
		t.Errorf("columns = %+v", p.Columns)
	}
	if got := p.Rows[0]; got[0] != "0" || got[1] != "review " || got[2] != "positive" || got[3] != "a, b" {
		t.Errorf("row 0 = %q", got)
	}
	if p.Rows[1][2] != "null" || !strings.HasSuffix(p.Rows[1][1], "…") || len(p.Rows[1][1]) > previewCell+3 {
		t.Errorf("row 1 = %q", p.Rows[1])
	}
	if p.Rows[45][0] != "45" { // the second row group
		t.Errorf("row 45 = %q", p.Rows[45])
	}
	if _, err := previewParquet(bytes.NewReader([]byte("PAR1garbagePAR1")), 15); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("garbage = %v", err)
	}
}

func TestPreviewText(t *testing.T) {
	p, err := previewCSV(strings.NewReader("name,score\nada,1\n\"b, c\",2\nshort\n"), ',', "csv")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Columns) != 2 || len(p.Rows) != 3 || p.Rows[1][0] != "b, c" || p.Rows[2][1] != "" || p.Truncated || p.TotalRows != -1 {
		t.Fatalf("csv = %+v", p)
	}
	var many strings.Builder
	many.WriteString("a\tb\n")
	for range 80 {
		many.WriteString("1\t2\n")
	}
	if p, err := previewCSV(strings.NewReader(many.String()), '\t', "tsv"); err != nil || len(p.Rows) != previewRows || !p.Truncated {
		t.Fatalf("tsv = %+v, %v", p, err)
	}
	p, err = previewJSONL(strings.NewReader(`{"text":"hi","label":1}` + "\n\n" + `{"text":"yo","extra":{"k":true}}` + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	cols := []string{}
	for _, c := range p.Columns {
		cols = append(cols, c.Name)
	}
	if strings.Join(cols, ",") != "label,text,extra" || p.Rows[0][1] != "hi" || p.Rows[1][2] != `{"k":true}` || p.Rows[1][0] != "" {
		t.Fatalf("jsonl = %v %q", cols, p.Rows)
	}
	if _, err := previewJSONL(strings.NewReader("not json\n")); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("not json = %v", err)
	}
	if previewFormat("data/train-00000-of-00002.parquet") != "parquet" || previewFormat("README.md") != "" {
		t.Error("previewFormat")
	}
}
