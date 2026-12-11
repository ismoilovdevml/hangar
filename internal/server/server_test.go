package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/api"
	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/core/coretest"
	"github.com/ismoilovdevml/hangar/internal/formats/builtin"
	"github.com/ismoilovdevml/hangar/internal/health"
	"github.com/ismoilovdevml/hangar/internal/observability"
)

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestResolveClient(t *testing.T) {
	trusted, err := ParseTrustedProxies([]string{"10.0.0.0/8", "192.168.1.10"})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name               string
		remote             string
		xff, proto, host   string
		wantIP, wantScheme string
		wantHost           string
	}{
		{"direct client, headers ignored", "203.0.113.7:5000", "1.2.3.4", "https", "evil.example", "203.0.113.7", "http", "hangar.local"},
		{"trusted proxy", "10.1.1.1:5000", "198.51.100.9", "https", "cr.example.com", "198.51.100.9", "https", "cr.example.com"},
		{"chain of trusted proxies", "10.1.1.1:5000", "198.51.100.9, 192.168.1.10, 10.2.2.2", "", "", "198.51.100.9", "http", "hangar.local"},
		{"spoofed left-most entry ignored", "10.1.1.1:5000", "6.6.6.6, 198.51.100.9", "", "", "198.51.100.9", "http", "hangar.local"},
		{"garbage proto ignored", "192.168.1.10:1", "", "gopher", "", "192.168.1.10", "http", "hangar.local"},
		// Regression: the left-most (client-written) X-Forwarded-Proto/Host
		// entry won over the one the proxy appended.
		{"client entries before the proxy's ignored", "10.1.1.1:5000", "198.51.100.9", "http, https", "evil.example, cr.example.com",
			"198.51.100.9", "https", "cr.example.com"},
		{"outermost trusted proxy's entry in a chain", "10.1.1.1:5000", "198.51.100.9, 192.168.1.10", "http, https, http",
			"evil.example, cr.example.com, internal:8080", "198.51.100.9", "https", "cr.example.com"},
		{"proxies that replace the header", "10.1.1.1:5000", "198.51.100.9, 192.168.1.10", "https", "cr.example.com",
			"198.51.100.9", "https", "cr.example.com"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "http://hangar.local/x", nil)
			r.RemoteAddr = tt.remote
			if tt.xff != "" {
				r.Header.Set("X-Forwarded-For", tt.xff)
			}
			if tt.proto != "" {
				r.Header.Set("X-Forwarded-Proto", tt.proto)
			}
			if tt.host != "" {
				r.Header.Set("X-Forwarded-Host", tt.host)
			}
			got := resolveClient(r, trusted)
			if got.RemoteIP != tt.wantIP || got.Scheme != tt.wantScheme || got.Host != tt.wantHost {
				t.Errorf("got %+v, want ip=%s scheme=%s host=%s", got, tt.wantIP, tt.wantScheme, tt.wantHost)
			}
		})
	}
	if _, err := ParseTrustedProxies([]string{"nope"}); err == nil {
		t.Error("bad CIDR accepted")
	}
}

func newTestRouter(t *testing.T) (http.Handler, *health.Checker) {
	t.Helper()
	return newTestRouterLog(t, discard())
}

func newTestRouterLog(t *testing.T, log *slog.Logger) (http.Handler, *health.Checker) {
	t.Helper()
	reg, err := builtin.Registry()
	if err != nil {
		t.Fatal(err)
	}
	env := coretest.NewEnv(t)
	env.AddRepo(t, &core.Repository{Name: "raw-hosted", Format: "raw", Type: core.RepoHosted})
	hc := health.New(time.Second)
	hc.Add("database", func(context.Context) error { return nil })
	deps := env.Deps()
	h := NewRouter(RouterOptions{
		Logger:               log,
		AccessLogSampleRatio: 1,
		Metrics:              observability.NewMetrics(),
		MetricsPath:          "/metrics",
		Health:               hc,
		API:                  &api.API{Deps: deps, Health: hc, Formats: reg.Names(), Started: time.Now()},
		Formats:              reg,
		Deps:                 deps,
		FormatMiddleware: []func(http.Handler) http.Handler{func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Format-Middleware", "yes")
				next.ServeHTTP(w, r)
			})
		}},
	})
	return h, hc
}

func TestRouter(t *testing.T) {
	h, _ := newTestRouter(t)
	do := func(method, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set(HeaderRequestID, "abc-123")
		h.ServeHTTP(rec, req)
		return rec
	}
	tests := []struct {
		path     string
		code     int
		contains string
	}{
		{"/healthz", 200, `"ok"`},
		{"/readyz", 200, `"database"`},
		{"/api/v1/system/status", 200, `"dependencies"`},
		{"/api/v1/system/version", 200, `"go_version"`},
		{"/api/v1/openapi.yaml", 200, "openapi: 3.1.0"},
		{"/llms.txt", 200, "/api/v1/automation-guide.md"},
		{"/api-docs", 200, "<html"},
		{"/api/v1/formats", 401, `"unauthenticated"`},
		{"/api/v1/repositories", 401, `"unauthenticated"`},
		{"/repository/raw-hosted/file.txt", 401, "authentication required"},
		{"/repository/absent/file.txt", 404, "not found"},
		{"/v2/", 401, "UNAUTHORIZED"},
		{"/repositories", 200, "<html"},
	}
	for _, tt := range tests {
		rec := do(http.MethodGet, tt.path)
		if rec.Code != tt.code || !strings.Contains(rec.Body.String(), tt.contains) {
			t.Errorf("GET %s = %d %q, want %d containing %q", tt.path, rec.Code, rec.Body.String(), tt.code, tt.contains)
		}
		if rec.Header().Get(HeaderRequestID) != "abc-123" {
			t.Errorf("GET %s: request id not echoed", tt.path)
		}
	}
	// Load balancers and probes that send HEAD get the same answer as GET.
	for _, path := range []string{"/healthz", "/readyz"} {
		if rec := do(http.MethodHead, path); rec.Code != http.StatusOK {
			t.Errorf("HEAD %s = %d, want 200", path, rec.Code)
		}
	}
	for path, want := range map[string]string{"/repository/raw-hosted/file.txt": "yes", "/v2/": "yes", "/api/v1/formats": "", "/healthz": ""} {
		if got := do(http.MethodGet, path).Header().Get("X-Format-Middleware"); got != want {
			t.Errorf("GET %s: format middleware header = %q, want %q", path, got, want)
		}
	}
	rec := do(http.MethodGet, "/metrics")
	for _, want := range []string{"hangar_build_info", `hangar_http_requests_total{code="200",method="GET",route="/healthz"}`, `route="/repository/{repo}/*"`, "go_goroutines"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("/metrics missing %s", want)
		}
	}
	var st struct {
		State      string `json:"state"`
		NodesTotal int    `json:"nodes_total"`
	}
	_ = json.Unmarshal(do(http.MethodGet, "/api/v1/system/status").Body.Bytes(), &st)
	if st.State != "ok" || st.NodesTotal != 1 {
		t.Errorf("status = %+v", st)
	}
}

func TestRecover(t *testing.T) {
	h := Recover(discard())(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != 500 {
		t.Fatalf("code = %d", rec.Code)
	}
}

func TestRunGracefulShutdown(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{})
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			close(started)
			<-release
		}
		_, _ = io.WriteString(w, "done")
	})
	hc := health.New(0)
	ctx, cancel := context.WithCancel(context.Background())
	addrc := make(chan net.Addr, 1)
	errc := make(chan error, 1)
	go func() {
		errc <- Run(ctx, Config{Addr: "127.0.0.1:0", ShutdownTimeout: 5 * time.Second}, h, hc, discard(), func(a net.Addr) { addrc <- a })
	}()
	addr := (<-addrc).String()

	respc := make(chan string, 1)
	go func() {
		resp, err := http.Get("http://" + addr + "/slow")
		if err != nil {
			respc <- "error: " + err.Error()
			return
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		respc <- string(b)
	}()
	<-started
	cancel()
	time.Sleep(100 * time.Millisecond)
	if rep := hc.Run(context.Background()); rep.Status != health.StatusDraining {
		t.Errorf("readiness during shutdown = %s", rep.Status)
	}
	close(release)
	if got := <-respc; got != "done" {
		t.Fatalf("in-flight request = %q", got)
	}
	if err := <-errc; err != nil {
		t.Fatalf("Run = %v", err)
	}
	if resp, err := http.Get("http://" + addr + "/"); err == nil {
		_ = resp.Body.Close()
		t.Fatal("server still accepting after shutdown")
	}
}

// With a drain delay the node keeps answering new requests (closing their
// connections) while /readyz fails, and stops listening only afterwards.
func TestRunDrainDelay(t *testing.T) {
	const delay = 600 * time.Millisecond
	hc := health.New(0)
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	ctx, cancel := context.WithCancel(context.Background())
	addrc := make(chan net.Addr, 1)
	errc := make(chan error, 1)
	go func() {
		errc <- Run(ctx, Config{Addr: "127.0.0.1:0", ShutdownTimeout: time.Second, DrainDelay: delay}, h, hc, discard(), func(a net.Addr) { addrc <- a })
	}()
	addr := (<-addrc).String()
	stopped := time.Now()
	cancel()
	time.Sleep(100 * time.Millisecond)
	if rep := hc.Run(context.Background()); rep.Status != health.StatusDraining {
		t.Errorf("readiness while draining = %s", rep.Status)
	}
	resp, err := http.Get("http://" + addr + "/")
	if err != nil {
		t.Fatalf("new request while draining: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !resp.Close {
		t.Errorf("request while draining: status %d, connection close %v", resp.StatusCode, resp.Close)
	}
	if err := <-errc; err != nil {
		t.Fatalf("Run = %v", err)
	}
	if took := time.Since(stopped); took < delay {
		t.Errorf("stopped after %s, before the %s drain delay", took, delay)
	}
	if resp, err := http.Get("http://" + addr + "/"); err == nil {
		_ = resp.Body.Close()
		t.Fatal("still accepting after the drain delay")
	}
}
