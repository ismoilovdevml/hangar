package docker_test

import (
	"net/http"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/formats/docker"
)

// docker.challenge: basic answers with an HTTP Basic challenge only, and
// Basic credentials work on every request.
func TestBasicChallenge(t *testing.T) {
	for _, basicOnly := range []bool{false, true} {
		tr := newTestRegOpts(t, nil, func(o *docker.Options) { o.BasicChallenge = basicOnly })
		resp, _ := tr.do(http.MethodGet, "/v2/", nil)
		got := resp.Header.Values("WWW-Authenticate")
		if resp.StatusCode != http.StatusUnauthorized || len(got) == 0 || got[len(got)-1] != `Basic realm="Hangar"` {
			t.Fatalf("basicOnly=%v: %d %v", basicOnly, resp.StatusCode, got)
		}
		if basicOnly != (len(got) == 1) {
			t.Fatalf("basicOnly=%v: challenges %v", basicOnly, got)
		}
		img := newImage("basic")
		tr.pushImage("docker-hosted/app", "1.0", img, alice)
		if resp, body := tr.do(http.MethodGet, "/v2/docker-hosted/app/manifests/1.0", nil, alice); resp.StatusCode != http.StatusOK {
			t.Fatalf("basicOnly=%v: pull with Basic credentials = %d %s", basicOnly, resp.StatusCode, body)
		}
	}
}
