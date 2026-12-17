package cran

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/ismoilovdevml/hangar/internal/archive"
	"github.com/ismoilovdevml/hangar/internal/core"
)

const (
	// maxTarEntries bounds the tar entries read while looking for
	// {name}/DESCRIPTION.
	maxTarEntries = 200000
	// maxTarScan bounds the decompressed bytes read while looking for it: a
	// small file that inflates to gigabytes of padding cannot keep a CPU busy.
	maxTarScan = 2 << 30
)

// indexFields are the DESCRIPTION fields a PACKAGES record carries, in the
// order tools::write_PACKAGES writes them; MD5sum is added from the file.
var indexFields = []string{
	"Package", "Version", "Priority", "Depends", "Imports", "LinkingTo", "Suggests", "Enhances",
	"License", "License_is_FOSS", "License_restricts_use", "OS_type", "Archs", "NeedsCompilation",
}

// readDescription returns the DESCRIPTION fields of package name: a source
// tarball or macOS binary (a gzipped tar) or a Windows binary (a zip), each
// holding {name}/DESCRIPTION.
func readDescription(r io.ReadSeeker, size int64, typ, name string) (map[string]string, error) {
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	want := name + "/DESCRIPTION"
	if typ == typeWin {
		zr, err := zip.NewReader(&readerAt{r: r}, size)
		if err != nil {
			return nil, fmt.Errorf("the package is not a zip: %w: %w", err, core.ErrInvalid)
		}
		for _, zf := range zr.File {
			if zf.Name != want {
				continue
			}
			rc, err := zf.Open()
			if err != nil {
				return nil, fmt.Errorf("%s: %w: %w", want, err, core.ErrInvalid)
			}
			defer rc.Close()
			return parseDescription(rc)
		}
		return nil, fmt.Errorf("the package has no %s: %w", want, core.ErrInvalid)
	}
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("the package is not gzipped: %w: %w", err, core.ErrInvalid)
	}
	defer gz.Close()
	tr := tar.NewReader(archive.Limit(gz, maxTarScan, "the package before "+want))
	for i := 0; i < maxTarEntries; i++ {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read the package: %w: %w", err, core.ErrInvalid)
		}
		if strings.TrimPrefix(hdr.Name, "./") == want && hdr.Typeflag == tar.TypeReg {
			return parseDescription(tr)
		}
	}
	return nil, fmt.Errorf("the package has no %s: %w", want, core.ErrInvalid)
}

// parseDescription reads a DESCRIPTION file (Debian control format): "Field:
// value" lines, continued by lines that start with a space or tab. A value
// keeps its continuation lines joined by single spaces.
func parseDescription(r io.Reader) (map[string]string, error) {
	data, err := io.ReadAll(archive.Limit(r, maxDescriptionBytes, "DESCRIPTION"))
	if err != nil {
		return nil, fmt.Errorf("DESCRIPTION: %w: %w", err, core.ErrInvalid)
	}
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	out := map[string]string{}
	last := ""
	for _, line := range strings.Split(string(data), "\n") {
		switch {
		case strings.TrimSpace(line) == "":
			// R CMD build writes one record; anything after a blank line
			// is not part of it.
			if len(out) > 0 {
				return checkFields(out)
			}
		case line[0] == ' ' || line[0] == '\t':
			if last == "" {
				return nil, fmt.Errorf("DESCRIPTION starts with a continuation line: %w", core.ErrInvalid)
			}
			out[last] = strings.TrimSpace(out[last] + " " + strings.TrimSpace(line))
		default:
			k, v, ok := strings.Cut(line, ":")
			if !ok || k == "" || strings.ContainsAny(k, " \t") {
				return nil, fmt.Errorf("DESCRIPTION line %q is no field: %w", line, core.ErrInvalid)
			}
			out[k], last = strings.TrimSpace(v), k
		}
	}
	return checkFields(out)
}

// checkFields requires Package and Version and makes every value UTF-8:
// a DESCRIPTION declared Encoding: latin1 (or any that is not UTF-8) is
// read as Latin-1, byte for byte.
func checkFields(m map[string]string) (map[string]string, error) {
	if m["Package"] == "" || m["Version"] == "" {
		return nil, fmt.Errorf("DESCRIPTION has no Package or Version: %w", core.ErrInvalid)
	}
	for k, v := range m {
		if !utf8.ValidString(v) {
			m[k] = latin1(v)
		}
	}
	return m, nil
}

func latin1(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		b.WriteRune(rune(s[i]))
	}
	return b.String()
}

// checkDescription compares DESCRIPTION with the file name: R trusts the
// index, so a mismatch would install other code than the record describes.
// A binary must be built (DESCRIPTION has Built).
func checkDescription(d map[string]string, p pkgFile, typ string) error {
	if d["Package"] != p.name || d["Version"] != p.version {
		return fmt.Errorf("DESCRIPTION is %s %s, the file name %s %s: %w", d["Package"], d["Version"], p.name, p.version, core.ErrInvalid)
	}
	if typ != typeSource && d["Built"] == "" {
		return fmt.Errorf("%s is a source package (DESCRIPTION has no Built field), not a %s: %w", p.name, typ, core.ErrInvalid)
	}
	return nil
}

// licenses is DESCRIPTION's License as the list license policies read.
func licenses(d map[string]string) []string {
	if l := strings.TrimSpace(d["License"]); l != "" {
		return []string{l}
	}
	return nil
}

// descriptionAttr stores DESCRIPTION as an asset attribute.
func descriptionAttr(d map[string]string) map[string]any {
	out := make(map[string]any, len(d))
	for k, v := range d {
		out[k] = v
	}
	return out
}

// readerAt reads at offsets of a ReadSeeker (zip needs io.ReaderAt); zip
// reads one entry at a time, so it is not used concurrently.
type readerAt struct{ r io.ReadSeeker }

func (a *readerAt) ReadAt(p []byte, off int64) (int, error) {
	if _, err := a.r.Seek(off, io.SeekStart); err != nil {
		return 0, err
	}
	n, err := io.ReadFull(a.r, p)
	if errors.Is(err, io.ErrUnexpectedEOF) {
		err = io.EOF
	}
	return n, err
}
