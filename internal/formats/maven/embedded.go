package maven

import (
	"archive/zip"
	"bufio"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// AttrEmbedded is the component attribute listing the Maven artifacts a
// fat jar carries inside it ("group:artifact:version"), read from the
// META-INF/maven/*/*/pom.properties files that Maven, sbt-assembly and the
// shade plugin keep. The scanner checks each of them for vulnerabilities, so
// a vulnerable library shaded into a Spark assembly is found too.
const AttrEmbedded = "embedded"

// Limits of the embedded scan.
const (
	maxEmbedded       = 5000
	maxPomProperties  = 64 << 10
	embeddedScanLimit = 60 * time.Second
)

// archiveExtensions are the files read for embedded artifacts.
var archiveExtensions = []string{"jar", "war", "ear"}

// embeddedArtifacts lists the artifacts packaged inside the archive d (of
// size bytes) other than group:artifact itself, sorted. It reads the zip's
// directory and the small pom.properties files only.
func embeddedArtifacts(ctx context.Context, bs core.BlobStore, d core.Digest, size int64, group, artifact string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, embeddedScanLimit)
	defer cancel()
	rc, err := bs.Get(ctx, d)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	zr, err := zip.NewReader(&seekReaderAt{rs: rc}, size)
	if err != nil {
		return nil, fmt.Errorf("read archive: %w", err)
	}
	seen := map[string]bool{}
	for _, f := range zr.File {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !strings.HasPrefix(f.Name, "META-INF/maven/") || !strings.HasSuffix(f.Name, "/pom.properties") || f.UncompressedSize64 > maxPomProperties {
			continue
		}
		g, a, v, ok := readPomProperties(f)
		if !ok || (g == group && a == artifact) {
			continue
		}
		seen[g+":"+a+":"+v] = true
		if len(seen) >= maxEmbedded {
			break
		}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	slices.Sort(out)
	return out, nil
}

// readPomProperties returns the coordinates a pom.properties file names.
func readPomProperties(f *zip.File) (group, artifact, version string, ok bool) {
	r, err := f.Open()
	if err != nil {
		return "", "", "", false
	}
	defer r.Close()
	sc := bufio.NewScanner(io.LimitReader(r, maxPomProperties))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' || line[0] == '!' {
			continue
		}
		k, v, found := strings.Cut(line, "=")
		if !found {
			continue
		}
		switch strings.TrimSpace(k) {
		case "groupId":
			group = strings.TrimSpace(v)
		case "artifactId":
			artifact = strings.TrimSpace(v)
		case "version":
			version = strings.TrimSpace(v)
		}
	}
	ok = group != "" && artifact != "" && version != "" && !strings.ContainsAny(group+artifact+version, ": \t")
	return group, artifact, version, ok
}

// seekReaderAt reads a seekable blob at offsets, as archive/zip needs.
type seekReaderAt struct {
	mu sync.Mutex
	rs io.ReadSeeker
}

func (s *seekReaderAt) ReadAt(p []byte, off int64) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.rs.Seek(off, io.SeekStart); err != nil {
		return 0, err
	}
	return io.ReadFull(s.rs, p)
}
