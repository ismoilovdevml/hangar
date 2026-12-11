package docker

import (
	"strconv"
	"testing"
)

// Range requests start at most maxBackgroundFills downloads on a node.
func TestBackgroundFillsAreBounded(t *testing.T) {
	var f blobFills
	for i := range maxBackgroundFills {
		if !f.startBackground("k" + strconv.Itoa(i)) {
			t.Fatalf("fill %d refused below the bound", i)
		}
	}
	if f.startBackground("one-more") {
		t.Fatal("a fill past the bound started")
	}
	f.doneBackground("k0")
	if !f.startBackground("one-more") || f.startBackground("one-more") {
		t.Fatal("a finished fill did not free its place, or one key started twice")
	}
}
