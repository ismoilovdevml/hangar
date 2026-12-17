package cran

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"math"
	"sort"
	"time"
	"unicode/utf8"
)

// archiveEntry is one source package listed in src/contrib/Meta/archive.rds.
type archiveEntry struct {
	name, version string
	size          int64
	mtime         time.Time
}

// archiveRDS renders CRAN's src/contrib/Meta/archive.rds: a named list, one
// element per package, each a data.frame of file.info() columns whose row
// names are "{name}/{name}_{version}.tar.gz". remotes::install_version reads
// it for versions that are not the newest in PACKAGES, and rbinds the tables
// of every repository, so the columns are CRAN's own. The file is R's XDR
// serialization (format version 2), gzipped as saveRDS writes it.
func archiveRDS(entries []archiveEntry) []byte {
	byName := map[string][]archiveEntry{}
	for _, e := range entries {
		byName[e.name] = append(byName[e.name], e)
	}
	names := make([]string, 0, len(byName))
	for n := range byName {
		names = append(names, n)
	}
	sort.Strings(names)

	w := &rdsWriter{syms: map[string]int{}}
	w.buf.WriteString("X\n")
	w.int(2)                 // serialization format
	w.int(4<<16 | 4<<8 | 2)  // written as by R 4.4.2
	w.int(2<<16 | 3<<8)      // readable by R >= 2.3.0
	w.int(rVECSXP | attrBit) // the named list
	w.int(len(names))
	for _, n := range names {
		w.frame(byName[n])
	}
	w.attrs(func() { w.attr("names", func() { w.strings(names) }) })

	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write(w.buf.Bytes())
	_ = zw.Close()
	return gz.Bytes()
}

// SEXP types and flag bits of R's serialization (src/main/serialize.c).
const (
	rSYMSXP  = 1
	rLISTSXP = 2
	rCHARSXP = 9
	rLGLSXP  = 10
	rINTSXP  = 13
	rREALSXP = 14
	rSTRSXP  = 16
	rVECSXP  = 19
	rREFSXP  = 255
	rNILSXP  = 254 // NILVALUE_SXP

	objectBit = 1 << 8
	attrBit   = 1 << 9
	tagBit    = 1 << 10

	asciiLevel = 64 << 12 // ASCII_MASK in a CHARSXP's levels
	utf8Level  = 8 << 12  // UTF8_MASK
)

type rdsWriter struct {
	buf  bytes.Buffer
	syms map[string]int // symbols written so far, by reference index
}

func (w *rdsWriter) int(v int) {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], uint32(int32(v))) //nolint:gosec // R's integers are 32-bit; lengths and flags fit
	w.buf.Write(b[:])
}

func (w *rdsWriter) charsxp(s string) {
	if !utf8.ValidString(s) {
		s = latin1(s)
	}
	level := asciiLevel
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			level = utf8Level
			break
		}
	}
	w.int(rCHARSXP | level)
	w.int(len(s))
	w.buf.WriteString(s)
}

func (w *rdsWriter) strings(ss []string) {
	w.int(rSTRSXP)
	w.int(len(ss))
	for _, s := range ss {
		w.charsxp(s)
	}
}

// symbol writes a symbol, or a reference to one already written.
func (w *rdsWriter) symbol(name string) {
	if i, ok := w.syms[name]; ok {
		w.int(i<<8 | rREFSXP)
		return
	}
	w.syms[name] = len(w.syms) + 1
	w.int(rSYMSXP)
	w.charsxp(name)
}

// attrs writes an attribute pairlist: body calls attr once per attribute.
func (w *rdsWriter) attrs(body func()) {
	body()
	w.int(rNILSXP)
}

func (w *rdsWriter) attr(name string, value func()) {
	w.int(rLISTSXP | tagBit)
	w.symbol(name)
	value()
}

func (w *rdsWriter) class(classes ...string) {
	w.attrs(func() { w.attr("class", func() { w.strings(classes) }) })
}

func (w *rdsWriter) doubles(vs []float64, classes ...string) {
	flags := rREALSXP
	if len(classes) > 0 {
		flags |= objectBit | attrBit
	}
	w.int(flags)
	w.int(len(vs))
	for _, v := range vs {
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], math.Float64bits(v))
		w.buf.Write(b[:])
	}
	if len(classes) > 0 {
		w.class(classes...)
	}
}

func (w *rdsWriter) ints(typ int, vs []int, classes ...string) {
	flags := typ
	if len(classes) > 0 {
		flags |= objectBit | attrBit
	}
	w.int(flags)
	w.int(len(vs))
	for _, v := range vs {
		w.int(v)
	}
	if len(classes) > 0 {
		w.class(classes...)
	}
}

// frame writes one package's data.frame.
func (w *rdsWriter) frame(es []archiveEntry) {
	sort.Slice(es, func(i, j int) bool { return es[i].mtime.Before(es[j].mtime) })
	n := len(es)
	size, times := make([]float64, n), make([]float64, n)
	isdir, mode, id := make([]int, n), make([]int, n), make([]int, n)
	user, rows := make([]string, n), make([]string, n)
	for i, e := range es {
		size[i] = float64(e.size)
		times[i] = float64(e.mtime.UnixNano()) / 1e9
		mode[i] = 0o664
		user[i] = "hangar"
		rows[i] = e.name + "/" + e.name + "_" + e.version + ".tar.gz"
	}
	cols := []string{"size", "isdir", "mode", "mtime", "ctime", "atime", "uid", "gid", "uname", "grname"}
	w.int(rVECSXP | objectBit | attrBit)
	w.int(len(cols))
	w.doubles(size)
	w.ints(rLGLSXP, isdir)
	w.ints(rINTSXP, mode, "octmode")
	for range 3 {
		w.doubles(times, "POSIXct", "POSIXt")
	}
	w.ints(rINTSXP, id)
	w.ints(rINTSXP, id)
	w.strings(user)
	w.strings(user)
	w.attrs(func() {
		w.attr("names", func() { w.strings(cols) })
		w.attr("class", func() { w.strings([]string{"data.frame"}) })
		w.attr("row.names", func() { w.strings(rows) })
	})
}
