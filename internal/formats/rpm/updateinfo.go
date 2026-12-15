package rpm

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// Advisories (updateinfo), which dnf update --security and dnf updateinfo
// read. A hosted repository takes an updateinfo.xml per repodata root by
// PUT and lists it in that root's repomd.xml; a proxy passes its remote's
// through; a group merges its members' (first member wins per advisory id).

// updateinfoFile is the name of a hosted root's uploaded advisories.
const updateinfoFile = "updateinfo.xml"

// maxHostedUpdateinfo bounds one uploaded updateinfo.xml.
const maxHostedUpdateinfo = 64 << 20

// isUpdateinfoPath reports a PUT of a root's updateinfo.xml.
func isUpdateinfoPath(p string) bool { return path.Base(p) == updateinfoFile }

// receiveUpdateinfo stores a hosted root's updateinfo.xml and regenerates
// that root's repodata.
func (h *handler) receiveUpdateinfo(w http.ResponseWriter, r *http.Request, target string) {
	repo := core.RepositoryFrom(r.Context())
	r, dest, ok := h.AuthorizeWrite(w, r, repo)
	if !ok {
		return
	}
	ctx := r.Context()
	depth := formatConfig(dest).RepodataDepth
	root := strings.TrimSuffix(target, updateinfoFile)
	if r2, ok := rootOf(root+"x.rpm", depth); !ok || r2 != root {
		h.Fail(w, r, fmt.Errorf("updateinfo.xml goes in a repodata root (%d directories deep), not %q: %w", depth, target, core.ErrInvalid))
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxHostedUpdateinfo))
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	n, err := forEachUpdate(bytes.NewReader(body), func(rawUpdate) error { return nil })
	if err != nil {
		h.Fail(w, r, fmt.Errorf("updateinfo.xml: %s: %w", core.Message(err), core.ErrInvalid))
		return
	}
	bs, err := h.Deps.Blobs.ForRepository(ctx, dest)
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	d, size, err := bs.Put(ctx, bytes.NewReader(body))
	if err != nil {
		h.Fail(w, r, err)
		return
	}
	if _, _, err := h.Deps.Components.Publish(ctx, dest, core.PublishRequest{Replace: true, Assets: []*core.Asset{{
		Path: target, Kind: core.AssetMetadata, BlobDigest: d, Size: size, ContentType: ctXML,
		Checksums: map[string]string{"sha256": d.Hex()},
	}}}); err != nil {
		h.Fail(w, r, err)
		return
	}
	if err := h.reindexAsServer(ctx, dest, root); err != nil {
		h.Fail(w, r, fmt.Errorf("updateinfo stored, but regenerating repodata failed: %w", err))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{"repository": dest.Name, "path": target, "advisories": n, "sha256": d.Hex()})
}

// forEachUpdate streams the <update> elements of an updateinfo document
// (root <updates>, no namespace) to fn and returns how many there were.
// Every advisory needs an id.
func forEachUpdate(r io.Reader, fn func(rawUpdate) error) (int, error) {
	// Tokens and fixed structs only, over input the callers bound
	// (maxHostedUpdateinfo, the remote budget): nothing picks types.
	dec := xml.NewDecoder(r) //nolint:gosec // fixed struct, bounded input
	seenRoot, n := false, 0
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return n, err
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		if !seenRoot {
			if err := checkRoot(se, "updates", "", false); err != nil {
				return n, err
			}
			seenRoot = true
			continue
		}
		if se.Name.Local != "update" {
			if err := dec.Skip(); err != nil {
				return n, err
			}
			continue
		}
		var u rawUpdate
		if err := dec.DecodeElement(&u, &se); err != nil {
			return n, err
		}
		if strings.TrimSpace(u.ID) == "" {
			return n, fmt.Errorf("an <update> has no <id>: %w", core.ErrInvalid)
		}
		n++
		if err := fn(u); err != nil {
			return n, err
		}
	}
	if !seenRoot {
		return 0, fmt.Errorf("no <updates> document: %w", core.ErrInvalid)
	}
	return n, nil
}

// render writes the advisory back as XML.
func (u rawUpdate) render() string {
	var b strings.Builder
	b.WriteString("<update")
	for _, a := range u.Attrs {
		if a.Name.Space == "" {
			b.WriteString(attr(a.Name.Local, a.Value))
		}
	}
	b.WriteString(">" + u.Inner + "</update>\n")
	return b.String()
}

// collectUpdates appends the advisories of u whose id is not in seen yet.
func collectUpdates(seen map[string]bool, out *[]string) func(rawUpdate) error {
	return func(u rawUpdate) error {
		id := strings.TrimSpace(u.ID)
		if !seen[id] {
			seen[id] = true
			*out = append(*out, u.render())
		}
		return nil
	}
}

// hostedUpdates reads a hosted root's uploaded advisories, if any.
func (h *handler) hostedUpdates(ctx context.Context, repo *core.Repository, root string, seen map[string]bool, out *[]string) error {
	a, err := h.Deps.Components.GetAsset(ctx, repo.ID, root+updateinfoFile)
	if errors.Is(err, core.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	b, err := h.ReadAsset(ctx, repo, a, maxHostedUpdateinfo)
	if err != nil {
		return err
	}
	_, err = forEachUpdate(bytes.NewReader(b), collectUpdates(seen, out))
	return err
}

// updateinfoDoc wraps advisories into an updateinfo document; none when empty.
func updateinfoDoc(updates []string) []extraDoc {
	if len(updates) == 0 {
		return nil
	}
	return []extraDoc{{"updateinfo", `<?xml version="1.0" encoding="UTF-8"?>` + "\n<updates>\n" + strings.Join(updates, "") + "</updates>\n"}}
}
