package apk

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"crypto/sha1" //nolint:gosec // apk names packages by the SHA-1 of their control segment
	"encoding/base64"
	"errors"
	"fmt"
	"hash"
	"io"
	"strings"

	"github.com/ismoilovdevml/hangar/internal/archive"
	"github.com/ismoilovdevml/hangar/internal/core"
)

const (
	// maxControlBytes bounds a package's decompressed control segment
	// (.PKGINFO and install scripts).
	maxControlBytes = 16 << 20
	// maxSignatureBytes bounds a signature segment.
	maxSignatureBytes = 1 << 20
	// maxTarEntries bounds the entries read from a control or signature segment.
	maxTarEntries = 1000
)

// pkgInfo is what Hangar reads from an .apk: its .PKGINFO and the checksum
// of its control segment, as APKINDEX lists them.
type pkgInfo struct {
	// fields are the .PKGINFO keys; repeated keys (depend, provides,
	// replaces, install_if) keep every value.
	fields map[string][]string
	// checksum is the index's C: field: "Q1" and the base64 SHA-1 of the
	// gzip member holding the control segment, as stored.
	checksum string
}

func (p pkgInfo) get(k string) string {
	if v := p.fields[k]; len(v) > 0 {
		return v[0]
	}
	return ""
}

// segmentReader counts and hashes the bytes the gzip reader consumes, so the
// boundaries of the gzip members of an .apk are exact: flate reads byte by
// byte from an io.ByteReader and never ahead of its stream.
type segmentReader struct {
	r   *bufio.Reader
	sum hash.Hash
}

func (s *segmentReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	s.sum.Write(p[:n])
	return n, err
}

func (s *segmentReader) ReadByte() (byte, error) {
	b, err := s.r.ReadByte()
	if err == nil {
		s.sum.Write([]byte{b})
	}
	return b, err
}

// readPackage reads an .apk (apk-tools v2: gzip members holding an optional
// signature segment, the control segment and the data): the .PKGINFO and
// the control segment's checksum. The data segment is not read.
func readPackage(r io.Reader) (pkgInfo, error) {
	sr := &segmentReader{r: bufio.NewReader(r), sum: sha1.New()} //nolint:gosec // see the import
	var info pkgInfo
	for member := 0; member < 2; member++ {
		sr.sum.Reset()
		gz, err := gzip.NewReader(sr)
		if err != nil {
			return info, fmt.Errorf("not an apk package (gzip member %d): %w: %w", member, err, core.ErrInvalid)
		}
		gz.Multistream(false)
		limit := int64(maxControlBytes)
		if member == 0 {
			limit = maxSignatureBytes + maxControlBytes
		}
		seg := archive.Limit(gz, limit, "the package's control segment")
		fields, signature, err := readSegment(seg)
		if err == nil {
			// Read to the member's end so the gzip trailer is consumed.
			_, err = io.Copy(io.Discard, seg)
		}
		if err != nil {
			return info, err
		}
		if signature {
			if member == 1 {
				return info, fmt.Errorf("the package has two signature segments: %w", core.ErrInvalid)
			}
			continue
		}
		if fields == nil {
			return info, fmt.Errorf("the package's control segment has no .PKGINFO: %w", core.ErrInvalid)
		}
		info.fields = fields
		info.checksum = "Q1" + base64.StdEncoding.EncodeToString(sr.sum.Sum(nil))
		return info, nil
	}
	return info, fmt.Errorf("the package has no control segment: %w", core.ErrInvalid)
}

// readSegment reads one tar segment: a signature segment (.SIGN.* entries)
// or a control segment (.PKGINFO and scripts). Segments end without the tar
// end-of-archive blocks, so io.ErrUnexpectedEOF after the last entry ends it.
func readSegment(r io.Reader) (map[string][]string, bool, error) {
	tr := tar.NewReader(r)
	var (
		fields    map[string][]string
		signature bool
	)
	for i := 0; i < maxTarEntries; i++ {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			break
		}
		if err != nil {
			return nil, false, fmt.Errorf("read the package: %w: %w", err, core.ErrInvalid)
		}
		name := strings.TrimPrefix(hdr.Name, "./")
		switch {
		case strings.HasPrefix(name, ".SIGN."):
			signature = true
		case name == ".PKGINFO" && hdr.Typeflag == tar.TypeReg:
			data, err := io.ReadAll(archive.Limit(tr, maxControlBytes, ".PKGINFO"))
			if err != nil {
				return nil, false, fmt.Errorf(".PKGINFO: %w: %w", err, core.ErrInvalid)
			}
			fields = parsePkgInfo(string(data))
		}
	}
	return fields, signature, nil
}

// parsePkgInfo reads .PKGINFO: "key = value" lines and # comments.
func parsePkgInfo(s string) map[string][]string {
	out := map[string][]string{}
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		out[k] = append(out[k], v)
	}
	return out
}

// checkPackage compares the .PKGINFO with the file name and the architecture
// directory the package is stored under: apk trusts the index, so a
// mismatch would install other code than the record describes.
func checkPackage(info pkgInfo, p pkgFile, arch string) error {
	name, version := info.get("pkgname"), info.get("pkgver")
	if name == "" || version == "" {
		return fmt.Errorf(".PKGINFO has no pkgname or pkgver: %w", core.ErrInvalid)
	}
	if p.file != name+"-"+version+".apk" {
		return fmt.Errorf(".PKGINFO is %s %s, the file %s: %w", name, version, p.file, core.ErrInvalid)
	}
	if a := info.get("arch"); a != arch && a != "noarch" {
		return fmt.Errorf("the package is built for %s, not %s: %w", a, arch, core.ErrInvalid)
	}
	return nil
}
