package apk

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1" //nolint:gosec // apk-tools v2 index signatures are RSA over SHA-1 (.SIGN.RSA.)
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/ismoilovdevml/hangar/internal/archive"
	"github.com/ismoilovdevml/hangar/internal/core"
)

// maxIndexText bounds a decompressed APKINDEX: Alpine's community index is
// a few MB.
const maxIndexText = 256 << 20

// indexChecksums reads an APKINDEX.tar.gz (a signature member, then a tar
// with DESCRIPTION and APKINDEX) and returns the C: checksum of every
// "name-version" it lists.
func indexChecksums(data []byte) (map[string]string, error) {
	br := bufio.NewReader(bytes.NewReader(data))
	for member := 0; member < 2; member++ {
		gz, err := gzip.NewReader(br)
		if err != nil {
			return nil, fmt.Errorf("APKINDEX member %d: %w", member, err)
		}
		gz.Multistream(false)
		member := archive.Limit(gz, maxIndexText, "APKINDEX")
		tr := tar.NewReader(member)
		for {
			hdr, err := tr.Next()
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				break
			}
			if err != nil {
				return nil, fmt.Errorf("APKINDEX: %w", err)
			}
			if hdr.Name != "APKINDEX" {
				continue
			}
			text, err := io.ReadAll(tr)
			if err != nil {
				return nil, fmt.Errorf("APKINDEX: %w", err)
			}
			return parseIndex(string(text)), nil
		}
		if _, err := io.Copy(io.Discard, member); err != nil {
			return nil, fmt.Errorf("APKINDEX member %d: %w", member, err)
		}
	}
	return nil, errors.New("APKINDEX.tar.gz holds no APKINDEX")
}

// parseIndex maps "name-version" to the C: field of each APKINDEX record.
func parseIndex(text string) map[string]string {
	out := map[string]string{}
	for _, rec := range strings.Split(text, "\n\n") {
		var c, p, v string
		for _, line := range strings.Split(rec, "\n") {
			switch {
			case strings.HasPrefix(line, "C:"):
				c = line[2:]
			case strings.HasPrefix(line, "P:"):
				p = line[2:]
			case strings.HasPrefix(line, "V:"):
				v = line[2:]
			}
		}
		if p != "" && v != "" {
			out[p+"-"+v] = c
		}
	}
	return out
}

// indexEntry is one stored package as APKINDEX lists it.
type indexEntry struct {
	info pkgInfo
	size int64  // the .apk file
	arch string // the directory: apk fetches {arch}/{file}, noarch packages included
}

// indexText renders APKINDEX records in the field order apk index writes.
func indexText(entries []indexEntry) string {
	var b strings.Builder
	line := func(k, v string) {
		if v = strings.TrimSpace(v); v != "" {
			b.WriteString(k + ":" + v + "\n")
		}
	}
	join := func(info pkgInfo, k string) string { return strings.Join(info.fields[k], " ") }
	for _, e := range entries {
		i := e.info
		line("C", i.checksum)
		line("P", i.get("pkgname"))
		line("V", i.get("pkgver"))
		line("A", e.arch)
		line("S", fmt.Sprint(e.size))
		line("I", i.get("size"))
		line("T", i.get("pkgdesc"))
		line("U", i.get("url"))
		line("L", i.get("license"))
		line("o", i.get("origin"))
		line("m", i.get("maintainer"))
		line("t", i.get("builddate"))
		line("c", i.get("commit"))
		line("k", i.get("provider_priority"))
		line("D", join(i, "depend"))
		line("p", join(i, "provides"))
		line("i", join(i, "install_if"))
		line("r", join(i, "replaces"))
		line("q", i.get("replaces_priority"))
		b.WriteString("\n")
	}
	return b.String()
}

// signedIndex builds an APKINDEX.tar.gz the way apk index and abuild-sign
// do: a gzip member with the tar entry .SIGN.RSA.{keyName} (RSA PKCS#1 v1.5
// over the SHA-1 of the next member, without the tar end blocks), then a
// gzip member with the tar of DESCRIPTION and APKINDEX.
func signedIndex(text, description, keyName string, key *rsa.PrivateKey, at time.Time) ([]byte, error) {
	var idx bytes.Buffer
	if err := writeTarGz(&idx, at, true, [][2]string{{"DESCRIPTION", description}, {"APKINDEX", text}}); err != nil {
		return nil, err
	}
	digest := sha1.Sum(idx.Bytes()) //nolint:gosec // see the import
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA1, digest[:])
	if err != nil {
		return nil, fmt.Errorf("sign APKINDEX: %w", err)
	}
	var out bytes.Buffer
	if err := writeTarGz(&out, at, false, [][2]string{{".SIGN.RSA." + keyName, string(sig)}}); err != nil {
		return nil, err
	}
	out.Write(idx.Bytes())
	return out.Bytes(), nil
}

// writeTarGz writes files as one gzip member holding a tar; closed adds the
// end-of-archive blocks, which a signature segment leaves out.
func writeTarGz(w io.Writer, at time.Time, closed bool, files [][2]string) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	for _, f := range files {
		if err := tw.WriteHeader(&tar.Header{Name: f[0], Mode: 0o644, Size: int64(len(f[1])), ModTime: at,
			Typeflag: tar.TypeReg, Format: tar.FormatUSTAR}); err != nil {
			return err
		}
		if _, err := tw.Write([]byte(f[1])); err != nil {
			return err
		}
	}
	var err error
	if closed {
		err = tw.Close()
	} else {
		err = tw.Flush()
	}
	if err != nil {
		return err
	}
	return gz.Close()
}

// publicKeyPEM is the key file apk reads from /etc/apk/keys.
func publicKeyPEM(key *rsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), nil
}

// checkProxied compares a downloaded package with the checksum its cached
// index lists for it. A package the index does not list passes: apk refuses
// it anyway, as it installs only what a signed index names.
func checkProxied(info pkgInfo, p pkgFile, arch string, listed map[string]string) error {
	if err := checkPackage(info, p, arch); err != nil {
		return err
	}
	if want, ok := listed[strings.TrimSuffix(p.file, ".apk")]; ok && want != "" && want != info.checksum {
		return fmt.Errorf("%s: control checksum %s, the index lists %s: %w", p.file, info.checksum, want, core.ErrDigestMismatch)
	}
	return nil
}
