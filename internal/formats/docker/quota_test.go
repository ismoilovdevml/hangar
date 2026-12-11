package docker_test

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// A repository's quota is checked while a blob is uploaded, not only when
// it is published: a chunk past the quota is refused before it is stored.
func TestUploadQuota(t *testing.T) {
	tr := newTestReg(t)
	tr.env.AddRepo(t, &core.Repository{Name: "docker-small", Format: "docker", Type: core.RepoHosted,
		Config: core.RepoConfig{Hosted: &core.HostedConfig{QuotaBytes: 1000}}})
	tr.pushBlob("docker-small/app", bytes.Repeat([]byte("a"), 600), alice)

	// Monolithic: Content-Length says it does not fit.
	big := bytes.Repeat([]byte("b"), 500)
	resp, body := tr.do(http.MethodPost, "/v2/docker-small/app/blobs/uploads/?digest="+string(core.SHA256Of(big)), big, alice)
	if resp.StatusCode == http.StatusCreated || errCode(body) != "DENIED" || !strings.Contains(string(body), "quota") {
		t.Fatalf("monolithic over the quota = %d %s", resp.StatusCode, body)
	}

	// Chunked: the first chunk fits, the second does not.
	resp, body = tr.do(http.MethodPost, "/v2/docker-small/app/blobs/uploads/", nil, alice)
	tr.expect(resp, body, http.StatusAccepted)
	loc := resp.Header.Get("Location")
	resp, body = tr.do(http.MethodPatch, loc, bytes.Repeat([]byte("c"), 300), alice, header("Content-Type", "application/octet-stream"))
	tr.expect(resp, body, http.StatusAccepted)
	resp, body = tr.do(http.MethodPatch, resp.Header.Get("Location"), bytes.Repeat([]byte("d"), 300), alice, header("Content-Type", "application/octet-stream"))
	if resp.StatusCode == http.StatusAccepted || errCode(body) != "DENIED" {
		t.Fatalf("chunk over the quota = %d %s", resp.StatusCode, body)
	}
}
