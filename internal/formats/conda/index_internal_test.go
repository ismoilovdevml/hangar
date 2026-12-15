package conda

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// A .conda whose info-*.tar.zst decompresses to more than an info
// directory ever holds is refused without reading it all.
func TestIndexDecompressionBound(t *testing.T) {
	build := func(padding int) []byte {
		var tb bytes.Buffer
		tw := tar.NewWriter(&tb)
		if padding > 0 {
			_ = tw.WriteHeader(&tar.Header{Name: "info/padding", Mode: 0o644, Size: int64(padding)})
			_, _ = tw.Write(make([]byte, padding))
		}
		idx := `{"name": "pkg", "version": "1.0", "build": "0"}`
		_ = tw.WriteHeader(&tar.Header{Name: "info/index.json", Mode: 0o644, Size: int64(len(idx))})
		_, _ = tw.Write([]byte(idx))
		_ = tw.Close()
		var zb bytes.Buffer
		zw, _ := zstd.NewWriter(&zb)
		_, _ = zw.Write(tb.Bytes())
		_ = zw.Close()
		var out bytes.Buffer
		w := zip.NewWriter(&out)
		f, _ := w.Create("info-pkg-1.0-0.tar.zst")
		_, _ = f.Write(zb.Bytes())
		_ = w.Close()
		return out.Bytes()
	}
	ok := build(1 << 20)
	if m, err := readIndex(bytes.NewReader(ok), int64(len(ok)), ".conda"); err != nil || m["name"] != "pkg" {
		t.Fatalf("index = %v, %v", m, err)
	}
	bomb := build(maxInfoTarBytes + 1<<20)
	if len(bomb) > 1<<20 {
		t.Fatalf("the padding did not compress: %d bytes", len(bomb))
	}
	_, err := readIndex(bytes.NewReader(bomb), int64(len(bomb)), ".conda")
	if !errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), "info-pkg") {
		t.Fatalf("decompression bomb: %v", err)
	}
}
