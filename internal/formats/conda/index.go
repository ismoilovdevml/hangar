package conda

import (
	"archive/tar"
	"archive/zip"
	"compress/bzip2"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/klauspost/compress/zstd"

	"github.com/ismoilovdevml/hangar/internal/archive"
	"github.com/ismoilovdevml/hangar/internal/core"
)

const (
	// maxInfoEntries bounds the tar entries read while looking for
	// info/index.json: a package's info directory holds a few dozen files.
	maxInfoEntries = 100000
	// maxZstdWindow bounds the decoder memory of an info-*.tar.zst.
	maxZstdWindow = 64 << 20
	// maxTarBz2Scan bounds the decompressed bytes of a .tar.bz2 read while
	// looking for info/index.json (conda-build writes info/ first), and
	// maxInfoTarBytes those of an info-*.tar.zst: a small file that
	// decompresses to gigabytes of padding cannot keep a CPU busy.
	maxTarBz2Scan   = 512 << 20
	maxInfoTarBytes = 64 << 20
)

// readIndex returns info/index.json of a package: a .tar.bz2 (a bzip2 tar
// whose info/ directory conda-build writes first) or a .conda (a zip holding
// info-*.tar.zst next to pkg-*.tar.zst).
func readIndex(r io.ReadSeeker, size int64, ext string) (map[string]any, error) {
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	switch ext {
	case ".tar.bz2":
		return indexFromTar(archive.Limit(bzip2.NewReader(r), maxTarBz2Scan, "the package before info/index.json"))
	case ".conda":
		zr, err := zip.NewReader(&readerAt{r: r}, size)
		if err != nil {
			return nil, fmt.Errorf("the package is not a .conda zip: %w: %w", err, core.ErrInvalid)
		}
		for _, zf := range zr.File {
			if !strings.HasPrefix(zf.Name, "info-") || !strings.HasSuffix(zf.Name, ".tar.zst") || strings.Contains(zf.Name, "/") {
				continue
			}
			rc, err := zf.Open()
			if err != nil {
				return nil, fmt.Errorf("%s: %w: %w", zf.Name, err, core.ErrInvalid)
			}
			defer rc.Close()
			zd, err := zstd.NewReader(rc, zstd.WithDecoderMaxMemory(maxZstdWindow), zstd.WithDecoderConcurrency(1))
			if err != nil {
				return nil, fmt.Errorf("%s: %w: %w", zf.Name, err, core.ErrInvalid)
			}
			defer zd.Close()
			return indexFromTar(archive.Limit(zd, maxInfoTarBytes, zf.Name))
		}
		return nil, fmt.Errorf("the .conda package has no info-*.tar.zst: %w", core.ErrInvalid)
	}
	return nil, fmt.Errorf("%s is no conda package extension: %w", ext, core.ErrInvalid)
}

// indexFromTar reads info/index.json from a tar stream.
func indexFromTar(r io.Reader) (map[string]any, error) {
	tr := tar.NewReader(r)
	for i := 0; i < maxInfoEntries; i++ {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read the package: %w: %w", err, core.ErrInvalid)
		}
		if strings.TrimPrefix(hdr.Name, "./") != "info/index.json" || hdr.Typeflag != tar.TypeReg {
			continue
		}
		var m map[string]any
		dec := json.NewDecoder(archive.Limit(tr, maxIndexBytes, "info/index.json"))
		dec.UseNumber()
		if err := dec.Decode(&m); err != nil {
			return nil, fmt.Errorf("info/index.json: %w: %w", err, core.ErrInvalid)
		}
		return m, nil
	}
	return nil, fmt.Errorf("the package has no info/index.json: %w", core.ErrInvalid)
}

// checkIndex compares index.json with the file name and subdir the package
// is stored under: conda trusts repodata, so a mismatch would install other
// bytes than the record describes.
func checkIndex(idx map[string]any, p pkgFile, subdir string) error {
	for k, want := range map[string]string{"name": p.name, "version": p.version, "build": p.build} {
		if got, _ := idx[k].(string); got != want {
			return fmt.Errorf("info/index.json has %s %q, the file name %q: %w", k, got, want, core.ErrInvalid)
		}
	}
	if sd, _ := idx["subdir"].(string); sd != "" && sd != subdir {
		return fmt.Errorf("info/index.json is built for %s, not %s: %w", sd, subdir, core.ErrInvalid)
	}
	return nil
}

// licenses is index.json's license as the list license policies read.
func licenses(idx map[string]any) []string {
	if l, _ := idx["license"].(string); strings.TrimSpace(l) != "" {
		return []string{strings.TrimSpace(l)}
	}
	return nil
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
