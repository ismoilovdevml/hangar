package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeAPI answers the calls of the client commands.
func fakeAPI(t *testing.T, state string) (*httptest.Server, *[]string) {
	t.Helper()
	var calls []string
	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer hgr_cli_test" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"code":"unauthenticated","message":"authentication required"}`)
			return
		}
		calls = append(calls, r.Method+" "+r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/me":
			_, _ = io.WriteString(w, `{"user":{"username":"ci-bot"},"auth_method":"token"}`)
		case r.URL.Path == "/api/v1/search":
			_, _ = io.WriteString(w, `{"items":[{"format":"npm","coordinates":"@acme/ui@1.2.0","repository":"npm-hosted","versions":3,"security":"clean"}],"total":1,"facets":{}}`)
		case r.URL.Path == "/api/v1/components":
			_, _ = io.WriteString(w, `{"items":[{"id":"c1","namespace":"@acme","version":"1.1.0"},{"id":"c2","namespace":"@acme","version":"1.2.0"}],"next_cursor":null}`)
		case r.URL.Path == "/api/v1/components/c2:promote":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["repository"] != "npm-prod" || body["max_severity"] != "high" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = io.WriteString(w, `{"from":"npm-dev","to":"npm-prod","assets":2,"bytes_copied":0,"moved":false}`)
		case r.URL.Path == "/api/v1/components/c1:promote":
			// A target whose promotions need approval: 202 and a request.
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"from":"npm-dev","to":"npm-prod","assets":0,"bytes_copied":0,"moved":false,"pending":true,"request":{"id":"r1","status":"pending"}}`)
		case r.URL.Path == "/api/v1/promotion-requests":
			// Approved, copying on the first look; copied on the next.
			done := `null`
			if polls.Add(1)%2 == 0 {
				done = `"2026-12-15T10:00:00Z"`
			}
			_, _ = io.WriteString(w, `{"items":[{"id":"r0","status":"pending"},{"id":"r1","status":"approved","decided_by":"lead","promoted_at":`+done+`}]}`)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/repository/raw-hosted/"):
			b, _ := io.ReadAll(r.Body)
			calls[len(calls)-1] += " " + string(b)
			w.WriteHeader(http.StatusCreated)
		case r.URL.Path == "/api/v1/repositories/raw-mirror/bundle:export":
			w.Header().Set("Content-Type", "application/gzip")
			_, _ = io.WriteString(w, "BUNDLE-BYTES")
		case r.URL.Path == "/api/v1/repositories/raw-offline/bundle:import":
			b, _ := io.ReadAll(r.Body)
			if string(b) != "BUNDLE-BYTES" || r.Header.Get("Content-Type") != "application/octet-stream" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = io.WriteString(w, `{"repository":"raw-offline","components":2,"blobs":3,"bytes":12}`)
		case r.URL.Path == "/api/v1/system/status":
			_, _ = io.WriteString(w, `{"state":"`+state+`","message":"Search index missing","version":"0.4.0","instance_name":"lab","nodes_up":1,"nodes_total":2,
				"dependencies":[{"name":"database","status":"ok","latency_ms":2}],"problems":[{"node":"n2","label":"Node","status":"down","detail":"silent for 2m"}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestClientCommands(t *testing.T) {
	srv, calls := fakeAPI(t, "degraded")
	creds := filepath.Join(t.TempDir(), "hangar", "credentials.json")
	t.Setenv("HANGAR_CREDENTIALS", creds)
	t.Setenv("HANGAR_URL", "")
	t.Setenv("HANGAR_TOKEN", "")
	exec := func(stdin string, args ...string) (int, string, string) {
		var out, errOut bytes.Buffer
		code := run(args, strings.NewReader(stdin), &out, &errOut)
		return code, out.String(), errOut.String()
	}

	// login checks the token and saves it with the server, private to the user.
	if code, out, stderr := exec("hgr_cli_test\n", "login", "--server", srv.URL, "--token-stdin"); code != 0 || !strings.Contains(out, "as ci-bot") {
		t.Fatalf("login: %d %s %s", code, out, stderr)
	}
	st, err := os.Stat(creds)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("credentials file: %v %v", st, err)
	}
	if code, _, stderr := exec("wrong\n", "login", "--server", srv.URL, "--token-stdin"); code != 1 || !strings.Contains(stderr, "not accepted") {
		t.Fatalf("login with a bad token: %d %s", code, stderr)
	}

	// The saved server and token serve the other commands.
	if code, out, stderr := exec("", "search", "format:npm", "ui"); code != 0 || !strings.Contains(out, "@acme/ui@1.2.0") || !strings.Contains(out, "1 of 1 shown") {
		t.Fatalf("search: %d %s %s", code, out, stderr)
	}
	if code, out, stderr := exec("", "promote", "--repository", "npm-dev", "--namespace", "@acme", "--name", "ui", "--version", "1.2.0",
		"--to", "npm-prod", "--max-severity", "high"); code != 0 || !strings.Contains(out, "Promoted @acme/ui 1.2.0 from npm-dev to npm-prod: 2 files, 0 bytes copied") {
		t.Fatalf("promote: %d %s %s", code, out, stderr)
	}
	// Into a repository whose promotions need approval: nothing is copied
	// and the output says so; --wait waits for the decision.
	if code, out, stderr := exec("", "promote", "--repository", "npm-dev", "--namespace", "@acme", "--name", "ui", "--version", "1.1.0",
		"--to", "npm-prod"); code != 0 || !strings.Contains(out, "waits for approval (request r1); nothing copied yet") || strings.Contains(out, "Promoted") {
		t.Fatalf("promote awaiting approval: %d %s %s", code, out, stderr)
	}
	decisionPoll = time.Millisecond
	if code, out, stderr := exec("", "promote", "--repository", "npm-dev", "--namespace", "@acme", "--name", "ui", "--version", "1.1.0",
		"--to", "npm-prod", "--wait", "1m"); code != 0 || !strings.Contains(out, "Approved by lead and promoted") {
		t.Fatalf("promote --wait: %d %s %s", code, out, stderr)
	}
	// With --json the answer is the output and --wait still waits.
	if code, out, stderr := exec("", "promote", "--repository", "npm-dev", "--namespace", "@acme", "--name", "ui", "--version", "1.1.0",
		"--to", "npm-prod", "--json", "--wait", "1m"); code != 0 || !json.Valid([]byte(out)) || !strings.Contains(stderr, "Approved by lead and promoted") {
		t.Fatalf("promote --json --wait: %d %s %s", code, out, stderr)
	}
	if code, _, stderr := exec("", "promote", "--repository", "npm-dev", "--name", "ui", "--version", "9.9.9", "--to", "npm-prod"); code != 1 || !strings.Contains(stderr, "no version 9.9.9") {
		t.Fatalf("promote of a missing version: %d %s", code, stderr)
	}
	file := filepath.Join(t.TempDir(), "notes v1.txt")
	_ = os.WriteFile(file, []byte("hello"), 0o600)
	if code, out, stderr := exec("", "upload", "--repository", "raw-hosted", "--to", "docs/", file); code != 0 || !strings.Contains(out, "/repository/raw-hosted/docs/notes v1.txt (5 bytes)") {
		t.Fatalf("upload: %d %s %s", code, out, stderr)
	}
	code, out, _ := exec("", "doctor")
	if code != 2 || !strings.Contains(out, "DEGRADED") || !strings.Contains(out, "n2: Node (down)") {
		t.Fatalf("doctor: %d %s", code, out)
	}
	joined := strings.Join(*calls, "\n")
	for _, want := range []string{"PUT /repository/raw-hosted/docs/notes%20v1.txt hello", "POST /api/v1/components/c2:promote"} {
		if !strings.Contains(joined, want) {
			t.Errorf("calls lack %q:\n%s", want, joined)
		}
	}

	bundleFile := filepath.Join(t.TempDir(), "b.tar.gz")
	if code, out, stderr := exec("", "bundle", "export", "--repository", "raw-mirror", "-o", bundleFile); code != 0 || !strings.Contains(out, "(12 bytes)") {
		t.Fatalf("bundle export: %d %s %s", code, out, stderr)
	}
	if code, out, stderr := exec("", "bundle", "import", "--repository", "raw-offline", bundleFile); code != 0 || !strings.Contains(out, "Imported 2 versions into raw-offline") {
		t.Fatalf("bundle import: %d %s %s", code, out, stderr)
	}
	if code, _, _ := exec("", "bundle", "export", "--repository", "nope", "-o", bundleFile); code != 1 {
		t.Fatal("export of an unknown repository succeeded")
	}
	// A failed export leaves the file that was there, and no part file.
	if b, err := os.ReadFile(bundleFile); err != nil || string(b) != "BUNDLE-BYTES" {
		t.Fatalf("existing bundle after a failed export: %q %v", b, err)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(bundleFile), ".*.part")); len(left) != 0 {
		t.Fatalf("part files left: %v", left)
	}

	if code, _, _ := exec("", "logout"); code != 0 {
		t.Fatal("logout failed")
	}
	if _, err := os.Stat(creds); !os.IsNotExist(err) {
		t.Fatalf("credentials still there: %v", err)
	}
	if code, _, stderr := exec("", "search", "x"); code != 1 || !strings.Contains(stderr, "hangar login") {
		t.Fatalf("search after logout: %d %s", code, stderr)
	}
}
