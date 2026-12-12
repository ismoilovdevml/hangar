package httpapi

import (
	"net/http"

	"github.com/ismoilovdevml/hangar/internal/auth"
	"github.com/ismoilovdevml/hangar/internal/auth/oidc"
	"github.com/ismoilovdevml/hangar/internal/core"
)

// KerberosPath is where the browser signs in with Kerberos (SPNEGO).
const KerberosPath = "/auth/kerberos/login"

type kerberosProvider struct {
	Enabled  bool   `json:"enabled"`
	StartURL string `json:"start_url"`
}

// kerberosLogin serves GET /auth/kerberos/login: without a Negotiate token
// it answers 401 with WWW-Authenticate: Negotiate, which makes a browser on
// a domain-joined machine retry with its ticket; with one (verified by
// Middleware), it starts a session and goes to ?redirect= (same-origin
// paths only).
func (h *handler) kerberosLogin(w http.ResponseWriter, r *http.Request) {
	if !h.svc.Kerberos() {
		writeErrorBody(w, http.StatusNotFound, "not_found", "Kerberos sign-in is not enabled", 0)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	// Middleware verified the token (once: Kerberos refuses a replayed one).
	p := core.PrincipalFrom(r.Context())
	if p.IsAnonymous() || p.Source != auth.SourceKerberos {
		w.Header().Set("WWW-Authenticate", "Negotiate")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		const back = "/login?error=kerberos_unavailable"
		_, _ = w.Write([]byte(`<!doctype html><meta charset="utf-8"><title>Kerberos sign-in</title>` +
			`<meta http-equiv="refresh" content="0; url=` + back + `">` +
			`<p>Your browser did not offer a Kerberos ticket. <a href="` + back + `">Back to sign-in</a></p>`))
		return
	}
	h.svc.RecordKerberosLogin(r.Context(), p)
	if _, err := h.startSession(w, r, p, false); err != nil {
		h.log.ErrorContext(r.Context(), "auth: kerberos session", "error", err)
		h.loginFailed(w, r, "sso_failed")
		return
	}
	http.Redirect(w, r, oidc.SafeRedirect(r.URL.Query().Get("redirect")), http.StatusFound) //nolint:gosec // G710: SafeRedirect admits same-origin paths only
}
