package core

import (
	"context"
	"time"
)

type ctxKey int

const (
	principalKey ctxKey = iota
	repositoryKey
	requestInfoKey
	accessViaKey
	promotionKey
)

// WithPromotion marks ctx as carrying out a promotion, the one way a
// version enters a repository whose promotions need approval without
// administering it. Only the promotion service sets it.
func WithPromotion(ctx context.Context) context.Context {
	return context.WithValue(ctx, promotionKey, true)
}

// IsPromotion reports whether ctx carries out a promotion.
func IsPromotion(ctx context.Context) bool {
	v, _ := ctx.Value(promotionKey).(bool)
	return v
}

// WithPrincipal returns ctx carrying p. Services read it to authorize and to
// attribute audit events.
func WithPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, principalKey, p)
}

// PrincipalFrom returns the principal in ctx, or Anonymous() if none.
func PrincipalFrom(ctx context.Context) *Principal {
	if p, ok := ctx.Value(principalKey).(*Principal); ok && p != nil {
		return p
	}
	return Anonymous()
}

// WithRepository returns ctx carrying the repository a request addresses. The
// /repository/{repo}/ dispatcher sets it before calling a format's routes.
func WithRepository(ctx context.Context, r *Repository) context.Context {
	return context.WithValue(ctx, repositoryKey, r)
}

// RepositoryFrom returns the repository in ctx, or nil.
func RepositoryFrom(ctx context.Context) *Repository {
	r, _ := ctx.Value(repositoryKey).(*Repository)
	return r
}

// WithAccessVia returns ctx noting that the request reaches its repository
// through the group named group. Format handlers set it before they read (and
// cache-fill) a member of a group, so that ComponentService.Publish of a proxy
// member authorizes the reader against repo:<group>:read — the right the client
// actually holds — instead of the member's own read privilege. It has no
// effect on hosted repositories: writes always need the target's write right.
func WithAccessVia(ctx context.Context, group string) context.Context {
	return context.WithValue(ctx, accessViaKey, group)
}

// AccessViaFrom returns the group set by WithAccessVia, or "".
func AccessViaFrom(ctx context.Context) string {
	g, _ := ctx.Value(accessViaKey).(string)
	return g
}

// RequestInfo is per-request metadata set by the HTTP middleware and used for
// logging and audit events.
// Behind a reverse proxy, RemoteIP, Scheme and Host reflect X-Forwarded-For,
// X-Forwarded-Proto and X-Forwarded-Host only when the direct peer is in
// server.trusted_proxies; otherwise they come from the connection itself.
type RequestInfo struct {
	RequestID string
	RemoteIP  string
	UserAgent string
	Scheme    string // "http" or "https" as the client used it
	Host      string // host[:port] as the client addressed it
}

// WithRequestInfo returns ctx carrying info.
func WithRequestInfo(ctx context.Context, info RequestInfo) context.Context {
	return context.WithValue(ctx, requestInfoKey, info)
}

// RequestInfoFrom returns the request metadata in ctx (zero value if none).
func RequestInfoFrom(ctx context.Context) RequestInfo {
	info, _ := ctx.Value(requestInfoKey).(RequestInfo)
	return info
}

type publishedAtKey struct{}

// WithPublishedAt returns ctx asking ComponentService.Publish to record t as
// the creation time of the components it creates in ctx, instead of now.
// Imports from another registry set it to keep the source's publish date
// (npm time, NuGet published, Helm created). It never changes existing
// components, and a zero t is ignored. Only server code sets it: no client
// request can.
func WithPublishedAt(ctx context.Context, t time.Time) context.Context {
	if t.IsZero() {
		return ctx
	}
	return context.WithValue(ctx, publishedAtKey{}, t.UTC())
}

// PublishedAtFrom returns the time set by WithPublishedAt, if any.
func PublishedAtFrom(ctx context.Context) (time.Time, bool) {
	t, ok := ctx.Value(publishedAtKey{}).(time.Time)
	return t, ok && !t.IsZero()
}
