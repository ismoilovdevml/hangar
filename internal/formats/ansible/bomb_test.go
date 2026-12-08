package ansible_test

import (
	"bytes"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/archive"
	"github.com/ismoilovdevml/hangar/internal/archive/archivetest"
	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats/ansible"
)

const bombManifest = `{"collection_info":{"namespace":"acme","name":"bomb","version":"1.0.0"},"format":1}`

// TestReadCollectionBoundsDecompression: every entry of a collection is
// checked, so one whose MANIFEST.json sits behind more uncompressed data
// than the bound (a gzip bomb of about a megabyte here) is refused once the
// bound is reached instead of being decompressed in full.
func TestReadCollectionBoundsDecompression(t *testing.T) {
	bomb := archivetest.TarGzBomb("big.bin", (1<<30)+(1<<20),
		[2]string{"MANIFEST.json", bombManifest}, [2]string{"FILES.json", "{}"})
	_, err := ansible.ReadCollection(bytes.NewReader(bomb))
	if !errors.Is(err, archive.ErrTooLarge) || !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("ReadCollection = %v, want a too-large invalid archive", err)
	}
	// The same layout within the bound still reads.
	small := archivetest.TarGzBomb("big.bin", 1<<20,
		[2]string{"MANIFEST.json", bombManifest}, [2]string{"FILES.json", "{}"})
	if m, err := ansible.ReadCollection(bytes.NewReader(small)); err != nil || m.Name != "bomb" || m.RequiresAnsible != nil {
		t.Fatalf("ReadCollection of a small archive = %+v, %v", m, err)
	}
	// An oversized MANIFEST.json is refused by its declared size.
	huge := archivetest.TarGzBomb("MANIFEST.json", 8<<20, [2]string{"FILES.json", "{}"})
	if _, err := ansible.ReadCollection(bytes.NewReader(huge)); !errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("ReadCollection with a huge MANIFEST.json = %v", err)
	}
}

// TestPublishBoundsDecompression: the bomb is refused over HTTP and nothing
// is published.
func TestPublishBoundsDecompression(t *testing.T) {
	f := newFixture(t)
	bomb := archivetest.TarGzBomb("big.bin", (1<<30)+(1<<20),
		[2]string{"MANIFEST.json", bombManifest}, [2]string{"FILES.json", "{}"})
	rec := f.publish(t, "ansible-hosted", "acme-bomb-1.0.0.tar.gz", bomb)
	if rec.Code != http.StatusBadRequest || !strings.Contains(v3Error(t, rec)["detail"], "larger than") {
		t.Fatalf("publish of a bomb = %d %s, want 400 naming the size limit", rec.Code, rec.Body)
	}
	if rec := f.get(t, "/repository/ansible-hosted/v3/collections/acme/bomb/versions/"); rec.Code != http.StatusNotFound {
		t.Errorf("versions of the refused collection = %d %s", rec.Code, rec.Body)
	}
}
