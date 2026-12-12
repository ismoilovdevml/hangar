// Package redirect sends a client to read a blob straight from its blob
// store (an S3 bucket with redirect_downloads) instead of through Hangar.
package redirect

import (
	"log/slog"
	"net/http"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// Blob answers a GET for blob d of size bytes with a redirect (307) to the
// store's URL for it and reports true; filename, when set, makes the
// bucket's answer an attachment of that name. It reports false, having
// written nothing, when the download goes through Hangar: a HEAD, a
// conditional request (Hangar answers 304 itself), a store without
// redirects, a blob below its threshold or on this node's disk, or a URL
// that could not be signed (logged to log, or the default logger when nil).
//
// Call it after the request is authorized and every policy (quarantine,
// model and license checks) has passed: whoever holds the URL can read the
// blob until it expires. The caller records the download.
func Blob(w http.ResponseWriter, r *http.Request, log *slog.Logger, bs core.BlobStore, d core.Digest, size int64, filename string) bool {
	if r.Method != http.MethodGet || r.Header.Get("If-None-Match") != "" || r.Header.Get("If-Modified-Since") != "" {
		return false
	}
	u, err := core.RedirectURL(r.Context(), bs, d, size, core.RedirectOptions{Filename: filename})
	if err != nil {
		if log == nil {
			log = slog.Default()
		}
		log.WarnContext(r.Context(), "blob redirect failed; serving through Hangar", "digest", string(d), "error", err)
		return false
	}
	if u == "" {
		return false
	}
	// The URL expires: neither the client nor a cache in between keeps it.
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, u, http.StatusTemporaryRedirect)
	return true
}
