package terraform

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/routing"
)

// signatureParam carries a signed archive URL's claims and HMAC.
const signatureParam = "sig"

// authorize authenticates the request (Terraform sends the token of the
// host's credentials block as a Bearer token; Basic works too) and checks
// action on repo. On failure it has already answered.
func (h *handler) authorize(w http.ResponseWriter, r *http.Request, repo *core.Repository, action core.Action) (context.Context, bool) {
	ctx := r.Context()
	creds := core.CredentialsFromRequest(r)
	if strings.TrimSpace(r.Header.Get("Authorization")) != "" && creds.Empty() {
		h.writeError(w, r, fmt.Errorf("unreadable Authorization header: %w", core.ErrUnauthenticated))
		return ctx, false
	}
	p, err := h.deps.Auth.Authenticate(ctx, creds)
	if err != nil {
		h.writeError(w, r, err)
		return ctx, false
	}
	return h.authorizePrincipal(w, r, repo, p, action)
}

func (h *handler) authorizePrincipal(w http.ResponseWriter, r *http.Request, repo *core.Repository, p *core.Principal, action core.Action) (context.Context, bool) {
	ctx := core.WithPrincipal(r.Context(), p)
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

// authorizeDownload admits an archive download: a signed URL issued to a
// principal that may still read repo, or the request's own credentials
// (curl, a repository with anonymous read).
func (h *handler) authorizeDownload(w http.ResponseWriter, r *http.Request, repo *core.Repository) (context.Context, bool) {
	sig := r.URL.Query().Get(signatureParam)
	if sig == "" {
		return h.authorize(w, r, repo, core.ActionRead)
	}
	c, err := h.verifyURL(sig, repo.Name, r.URL.Path)
	if err != nil {
		h.writeError(w, r, err)
		return r.Context(), false
	}
	p := &core.Principal{ID: c.ID, Name: c.Name, Kind: c.Kind, Source: c.Source, Roles: c.Roles, TokenID: c.TokenID, Scopes: c.Scopes}
	if h.opts.Reload != nil {
		if p, err = h.opts.Reload(r.Context(), p); err != nil {
			h.writeError(w, r, err)
			return r.Context(), false
		}
	}
	return h.authorizePrincipal(w, r, repo, p, core.ActionRead)
}

// urlClaims are what a signed archive URL asserts.
type urlClaims struct {
	Repo      string             `json:"r"`
	Path      string             `json:"p"`
	ExpiresAt int64              `json:"e"`
	ID        string             `json:"i,omitempty"`
	Name      string             `json:"n"`
	Kind      core.PrincipalKind `json:"k"`
	Source    string             `json:"o,omitempty"`
	Roles     []string           `json:"l,omitempty"`
	TokenID   string             `json:"t,omitempty"`
	Scopes    []core.Privilege   `json:"s,omitempty"`
}

var errBadSignature = fmt.Errorf("download link is invalid or expired; run terraform again for a new one: %w", core.ErrUnauthenticated)

func (h *handler) mac(payload string) string {
	m := hmac.New(sha256.New, h.opts.Key)
	m.Write([]byte("hangar terraform url v1\x00" + payload))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// archiveURL returns the URL Terraform downloads an archive of repo from:
// the plain URL when anonymous users may read repo, else one signed for the
// principal of ctx. path is the repository-relative archive path.
func (h *handler) archiveURL(ctx context.Context, repo *core.Repository, path string) (string, error) {
	u := h.deps.BaseURL + "/repository/" + repo.Name + "/" + escapePath(path)
	if h.deps.AuthZ.Authorize(ctx, core.Anonymous(), core.ActionRead, core.RepoResource(repo.Name)) == nil {
		return u, nil
	}
	p := core.PrincipalFrom(ctx)
	if p.IsAnonymous() {
		return u, nil
	}
	reqPath, err := url.Parse(u)
	if err != nil {
		return "", fmt.Errorf("archive URL: %w", err)
	}
	c := urlClaims{
		Repo: repo.Name, Path: reqPath.Path, ExpiresAt: h.opts.Now().Add(h.opts.URLTTL).Unix(),
		ID: p.ID, Name: p.Name, Kind: p.Kind, Source: p.Source, Roles: p.Roles, TokenID: p.TokenID, Scopes: p.Scopes,
	}
	body, err := json.Marshal(c)
	if err != nil {
		return "", fmt.Errorf("sign archive URL: %w", err)
	}
	payload := base64.RawURLEncoding.EncodeToString(body)
	return u + "?" + signatureParam + "=" + payload + "." + h.mac(payload), nil
}

// verifyURL checks a signature for a request to path of repo.
func (h *handler) verifyURL(sig, repo, path string) (*urlClaims, error) {
	payload, mac, ok := strings.Cut(sig, ".")
	if !ok || !hmac.Equal([]byte(mac), []byte(h.mac(payload))) {
		return nil, errBadSignature
	}
	body, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return nil, errBadSignature
	}
	var c urlClaims
	if err := json.Unmarshal(body, &c); err != nil {
		return nil, errBadSignature
	}
	if c.Repo != repo || c.Path != path || h.opts.Now().Unix() > c.ExpiresAt {
		return nil, errBadSignature
	}
	return &c, nil
}

// escapePath escapes each segment of a repository path.
func escapePath(p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

// errMethod marks requests a repository type does not serve (405).
var errMethod = errors.New("method not allowed")

// writeError answers with the registry error document Terraform prints:
// {"errors": ["..."]}.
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
		if !errors.Is(err, errBadSignature) {
			msg = "authentication required: put a Hangar token in a credentials block for this host in the Terraform CLI configuration"
		}
	case code == http.StatusForbidden && !errors.Is(err, core.ErrQuarantined):
		msg = "access denied"
	case code == http.StatusRequestEntityTooLarge:
		msg = "upload too large"
	case code == http.StatusBadGateway:
		h.log.WarnContext(r.Context(), "terraform upstream failed", "path", r.URL.Path, "err", err)
		msg = "upstream unavailable: " + msg
	case code == http.StatusTooManyRequests:
		msg = "upstream rate limited, retry later"
		core.SetRetryAfter(w.Header(), err)
	case code >= http.StatusInternalServerError && code != http.StatusNotImplemented && code != http.StatusServiceUnavailable:
		h.log.ErrorContext(r.Context(), "terraform request failed", "method", r.Method, "path", r.URL.Path, "err", err)
		msg = "internal error"
	}
	writeJSON(w, code, map[string][]string{"errors": {msg}})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}
