package ansible

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/routing"
)

// credentials reads the Authorization header the way ansible-galaxy sends
// it: "Token <token>" (a server's token setting), "Bearer <token>" (an
// auth_url / Keycloak setup) or HTTP Basic (username and password, or a
// token as the password).
func credentials(r *http.Request) core.Credentials {
	if c := core.CredentialsFromRequest(r); !c.Empty() {
		return c
	}
	const token = "token "
	if v := strings.TrimSpace(r.Header.Get("Authorization")); len(v) > len(token) && strings.EqualFold(v[:len(token)], token) {
		if t := strings.TrimSpace(v[len(token):]); t != "" && !strings.ContainsAny(t, " \t") {
			return core.Credentials{Token: t}
		}
	}
	return core.Credentials{}
}

// authorize authenticates the request and checks action on repo. On failure
// it has already answered with a v3 error document (401 or 403).
func (h *handler) authorize(w http.ResponseWriter, r *http.Request, repo *core.Repository, action core.Action) (context.Context, bool) {
	ctx := r.Context()
	creds := credentials(r)
	if strings.TrimSpace(r.Header.Get("Authorization")) != "" && creds.Empty() {
		h.writeError(w, r, fmt.Errorf("unreadable Authorization header: %w", core.ErrUnauthenticated))
		return ctx, false
	}
	p, err := h.deps.Auth.Authenticate(ctx, creds)
	if err != nil {
		h.writeError(w, r, err)
		return ctx, false
	}
	ctx = core.WithPrincipal(ctx, p)
	if err := h.deps.AuthZ.Authorize(ctx, p, action, core.RepoResource(repo.Name)); err != nil {
		h.writeError(w, r, err)
		return ctx, false
	}
	if action == core.ActionRead && repo.Type == core.RepoGroup {
		// Proxy members fill their cache on the group's read privilege.
		ctx = core.WithAccessVia(ctx, repo.Name)
	}
	return ctx, true
}

// errMethod marks requests a repository type does not serve (405).
var errMethod = errors.New("method not allowed")

// errorDoc is the Galaxy v3 error body; ansible-galaxy prints each error's
// title and detail.
type errorDoc struct {
	Errors []errorItem `json:"errors"`
}

type errorItem struct {
	Status string `json:"status"`
	Code   string `json:"code"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
}

// errorCodes are the v3 error codes by status, as galaxy_ng names them.
var errorCodes = map[int]string{
	http.StatusBadRequest:            "invalid",
	http.StatusUnauthorized:          "not_authenticated",
	http.StatusForbidden:             "permission_denied",
	http.StatusNotFound:              "not_found",
	http.StatusMethodNotAllowed:      "method_not_allowed",
	http.StatusConflict:              "conflict",
	http.StatusRequestEntityTooLarge: "too_large",
	http.StatusTooManyRequests:       "throttled",
	http.StatusBadGateway:            "upstream_error",
	http.StatusServiceUnavailable:    "unavailable",
	http.StatusNotImplemented:        "not_implemented",
}

// writeError answers with {"errors":[{"status","code","title","detail"}]}.
func (h *handler) writeError(w http.ResponseWriter, r *http.Request, err error) {
	if core.AnswerClientGone(w, r, h.log, err) {
		return
	}
	err = routing.Annotate(r.Context(), err)
	code := core.HTTPStatus(err)
	var mbe *http.MaxBytesError
	switch {
	case errors.Is(err, errMethod):
		code = http.StatusMethodNotAllowed
	case errors.As(err, &mbe):
		code = http.StatusRequestEntityTooLarge
	}
	msg := core.Message(err)
	switch {
	case code == http.StatusUnauthorized:
		w.Header().Set("WWW-Authenticate", `Basic realm="Hangar"`)
		msg = "authentication required (missing, invalid or expired token): create a token in Hangar and set it as the server's token in ansible.cfg"
	case code == http.StatusForbidden && !errors.Is(err, core.ErrQuarantined):
		msg = "access denied"
	case code == http.StatusRequestEntityTooLarge:
		msg = fmt.Sprintf("collection artifact larger than %d bytes", maxCollectionBytes)
	case code == http.StatusBadGateway:
		h.log.WarnContext(r.Context(), "ansible upstream failed", "path", r.URL.Path, "err", err)
		msg = "upstream unavailable: " + msg
	case code == http.StatusTooManyRequests:
		h.log.WarnContext(r.Context(), "ansible upstream rate limited", "path", r.URL.Path, "err", err)
		msg = "upstream rate limited, retry later"
		core.SetRetryAfter(w.Header(), err)
	case code >= http.StatusInternalServerError && code != http.StatusNotImplemented && code != http.StatusServiceUnavailable:
		h.log.ErrorContext(r.Context(), "ansible request failed", "method", r.Method, "path", r.URL.Path, "err", err)
		msg = "internal error"
	}
	ec := errorCodes[code]
	if ec == "" {
		ec = "error"
	}
	writeJSON(w, code, errorDoc{Errors: []errorItem{{Status: strconv.Itoa(code), Code: ec, Title: http.StatusText(code), Detail: msg}}})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}
