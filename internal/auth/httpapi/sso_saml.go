package httpapi

import (
	"errors"
	"net/http"
	"time"

	"github.com/ismoilovdevml/hangar/internal/auth"
	"github.com/ismoilovdevml/hangar/internal/auth/oidc"
	"github.com/ismoilovdevml/hangar/internal/auth/saml"
)

// ---------------------------------------------------------------- /auth/saml

// samlCookiePath scopes the SAML state cookie to its endpoints.
const samlCookiePath = "/api/v1/auth/saml"

// setSAMLCookie sets the state cookie. The provider posts the response
// from its own site, so the cookie must be SameSite=None (which browsers
// accept with Secure only): SAML sign-in needs https, except where the
// provider is on the same site.
func (h *handler) setSAMLCookie(w http.ResponseWriter, value string, maxAge int) {
	c := &http.Cookie{Name: saml.CookieName, Value: value, Path: samlCookiePath, MaxAge: maxAge, HttpOnly: true, //nolint:gosec // G124: Secure is on unless auth.session.insecure is set for plain-HTTP development
		Secure: !h.cfg.Session.Insecure, SameSite: http.SameSiteNoneMode}
	if h.cfg.Session.Insecure {
		c.SameSite = http.SameSiteLaxMode
	}
	http.SetCookie(w, c)
}

// samlStart sends the browser to the identity provider with an AuthnRequest.
func (h *handler) samlStart(w http.ResponseWriter, r *http.Request) {
	provider := h.saml()
	if provider == nil {
		writeErrorBody(w, http.StatusNotFound, "not_found", "SAML sign-in is not enabled", 0)
		return
	}
	u, cookie, err := provider.Begin(r.Context(), r.URL.Query().Get("redirect"))
	if err != nil {
		h.log.WarnContext(r.Context(), "auth: saml sign-in cannot start", "error", err)
		h.loginFailed(w, r, saml.CodeUnavailable)
		return
	}
	h.setSAMLCookie(w, cookie, int(saml.StateTTL/time.Second))
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, u, http.StatusFound) //nolint:gosec // G710: the single sign-on URL of the configured provider's metadata
}

// samlACS is the assertion consumer service: it checks the posted response
// against the state cookie and starts a session.
func (h *handler) samlACS(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	provider := h.saml()
	if provider == nil {
		writeErrorBody(w, http.StatusNotFound, "not_found", "SAML sign-in is not enabled", 0)
		return
	}
	h.setSAMLCookie(w, "", -1) // single use
	if ok, _ := h.svc.AllowLoginAddress(ctx, clientIP(r)); !ok {
		h.loginFailed(w, r, "rate_limited")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	var cookie string
	if c, err := r.Cookie(saml.CookieName); err == nil {
		cookie = c.Value
	}
	res, err := provider.Complete(ctx, r, cookie)
	if err != nil {
		code, reason := saml.CodeFailed, "internal"
		var se *saml.Error
		if errors.As(err, &se) {
			code, reason = se.Code, se.Reason
		}
		h.log.WarnContext(ctx, "auth: saml sign-in failed", "reason", reason, "error", err)
		h.svc.RecordLoginFailure(ctx, "", auth.MethodSAML, reason)
		h.loginFailed(w, r, code)
		return
	}
	// The state cookie is cleared on the way out, but a copy of it and the
	// response would work again until it expires: each request ID is
	// accepted once, on every node.
	if err := h.svc.ClaimOnce(ctx, auth.ReplaySAML, res.RequestID, saml.StateTTL); err != nil {
		h.log.WarnContext(ctx, "auth: saml sign-in failed", "reason", "replayed_response", "error", err)
		h.svc.RecordLoginFailure(ctx, res.Identity.Username, auth.MethodSAML, "replayed_response")
		h.loginFailed(w, r, saml.CodeState)
		return
	}
	p, err := h.svc.SignInExternal(ctx, *res.Identity, auth.MethodSAML)
	if err != nil {
		code := saml.CodeFailed
		var xe *auth.ExternalError
		if errors.As(err, &xe) {
			code = xe.Code
		} else {
			h.log.ErrorContext(ctx, "auth: saml sign-in failed", "username", res.Identity.Username, "error", err)
		}
		h.loginFailed(w, r, code)
		return
	}
	if _, err := h.startSession(w, r, p, false); err != nil {
		h.log.ErrorContext(ctx, "auth: saml session", "error", err)
		h.loginFailed(w, r, saml.CodeFailed)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, oidc.SafeRedirect(res.Redirect), http.StatusFound) //nolint:gosec // G710: SafeRedirect admits same-origin paths only
}

// samlMetadata serves Hangar's service provider metadata, for the
// identity provider's configuration.
func (h *handler) samlMetadata(w http.ResponseWriter, r *http.Request) {
	provider := h.saml()
	if provider == nil {
		writeErrorBody(w, http.StatusNotFound, "not_found", "SAML sign-in is not enabled", 0)
		return
	}
	b, err := provider.Metadata(r.Context())
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/samlmetadata+xml")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(b)
}
