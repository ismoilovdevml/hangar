package rubygems

import (
	"bufio"
	"bytes"
	"crypto/md5" //nolint:gosec // the compact index names info files by their MD5
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"time"
)

// The compact index (https://guides.rubygems.org/rubygems-org-compact-index-api/):
//
//	GET versions      created_at: <time>\n---\n<name> <v1>,<v2-platform> <md5 of info/name>\n...
//	GET info/<name>   ---\n<version[-platform]> <dep>:<req>&<req>,...|checksum:<sha256>,ruby:<req>,rubygems:<req>\n...
//	GET names         ---\n<name>\n...
//
// Bundler and RubyGems 4 resolve and install from it alone.

// release is one version of a gem in the compact index.
type release struct {
	Full     string       // version[-platform]
	Deps     []dependency // runtime
	Checksum string       // sha256 hex of the .gem
	Ruby     []string
	RubyGems []string
}

// line writes r as an info line.
func (r release) line() string {
	deps := make([]string, 0, len(r.Deps))
	for _, d := range r.Deps {
		reqs := d.Requirements
		if len(reqs) == 0 {
			reqs = []string{">= 0"}
		}
		deps = append(deps, d.Name+":"+strings.Join(reqs, "&"))
	}
	var b strings.Builder
	b.WriteString(r.Full)
	b.WriteString(" ")
	b.WriteString(strings.Join(deps, ","))
	b.WriteString("|checksum:")
	b.WriteString(r.Checksum)
	if len(r.Ruby) > 0 {
		b.WriteString(",ruby:" + strings.Join(r.Ruby, "&"))
	}
	if len(r.RubyGems) > 0 {
		b.WriteString(",rubygems:" + strings.Join(r.RubyGems, "&"))
	}
	return b.String()
}

// infoFile writes the info file of releases, in the order given.
func infoFile(releases []release) []byte {
	var b bytes.Buffer
	b.WriteString("---\n")
	for _, r := range releases {
		b.WriteString(r.line())
		b.WriteByte('\n')
	}
	return b.Bytes()
}

// infoMD5 is the checksum the versions file gives an info file.
func infoMD5(info []byte) string {
	sum := md5.Sum(info) //nolint:gosec // the compact index's own checksum
	return hex.EncodeToString(sum[:])
}

// infoLine is one parsed line of an info file: its version and the whole
// line as the remote wrote it.
type infoLine struct {
	Full     string
	Checksum string
	Text     string
}

// parseInfo reads the lines of an info file.
func parseInfo(data []byte) []infoLine {
	var out []infoLine
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	started := false
	for sc.Scan() {
		line := sc.Text()
		if !started {
			if line == "---" {
				started = true
			}
			continue
		}
		full, rest, _ := strings.Cut(line, " ")
		if full == "" {
			continue
		}
		l := infoLine{Full: full, Text: line}
		if _, reqs, ok := strings.Cut(rest, "|"); ok {
			for _, kv := range strings.Split(reqs, ",") {
				if v, ok := strings.CutPrefix(kv, "checksum:"); ok {
					l.Checksum = v
				}
			}
		}
		out = append(out, l)
	}
	return out
}

// versionsLine is one gem of a versions file: its releases and the MD5 of
// its info file.
type versionsLine struct {
	Name     string
	Versions []string
	MD5      string
}

// versionsFile writes a versions file.
func versionsFile(created time.Time, lines []versionsLine) []byte {
	sort.Slice(lines, func(i, j int) bool { return lines[i].Name < lines[j].Name })
	var b bytes.Buffer
	fmt.Fprintf(&b, "created_at: %s\n---\n", created.UTC().Format(time.RFC3339))
	for _, l := range lines {
		fmt.Fprintf(&b, "%s %s %s\n", l.Name, strings.Join(l.Versions, ","), l.MD5)
	}
	return b.Bytes()
}

// namesFile writes the names file.
func namesFile(names []string) []byte {
	sort.Strings(names)
	var b bytes.Buffer
	b.WriteString("---\n")
	for _, n := range names {
		b.WriteString(n)
		b.WriteByte('\n')
	}
	return b.Bytes()
}
