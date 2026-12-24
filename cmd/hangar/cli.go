package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"golang.org/x/term"

	"github.com/ismoilovdevml/hangar/internal/cac"
)

// Client commands: login, logout, search, promote, upload and doctor talk
// to a running server over the REST API, like apply, diff and export.

// credentials is what hangar login saves.
type credentials struct {
	Server string `json:"server"`
	Token  string `json:"token"`
}

// credentialsPath is $HANGAR_CREDENTIALS or <user config dir>/hangar/credentials.json.
func credentialsPath() (string, error) {
	if p := os.Getenv("HANGAR_CREDENTIALS"); p != "" {
		return p, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "hangar", "credentials.json"), nil
}

// savedCredentials returns what hangar login saved, or nothing.
func savedCredentials() credentials {
	p, err := credentialsPath()
	if err != nil {
		return credentials{}
	}
	b, err := os.ReadFile(p) // #nosec G304 -- the user's own credentials file
	if err != nil {
		return credentials{}
	}
	var c credentials
	_ = json.Unmarshal(b, &c)
	return c
}

func cliFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		_, _ = fmt.Fprintf(stderr, "usage: hangar %s [flags]; see hangar help and docs/guides/cli.md\n\nflags:\n", name)
		fs.PrintDefaults()
	}
	return fs
}

func clientCommand(ctx context.Context, name string, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	switch name {
	case "login":
		return loginCmd(ctx, args, stdin, stdout, stderr)
	case "logout":
		return logoutCmd(stdout)
	case "search":
		return searchCmd(ctx, args, stdout, stderr)
	case "promote":
		return promoteCmd(ctx, args, stdout, stderr)
	case "upload":
		return uploadCmd(ctx, args, stdout, stderr)
	case "doctor":
		return doctorCmd(ctx, args, stdout, stderr)
	case "bundle":
		return bundleCmd(ctx, args, stdout, stderr)
	case "osv":
		return osvCmd(ctx, args, stdout, stderr)
	}
	return fmt.Errorf("unknown command %q", name)
}

func loginCmd(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := cliFlagSet("login", stderr)
	var r remoteFlags
	r.register(fs)
	tokenStdin := fs.Bool("token-stdin", false, "read the token from standard input")
	username := fs.String("username", "", "sign in with this user's password instead of a token; a personal access token is created and saved")
	passwordStdin := fs.Bool("password-stdin", false, "with --username: read the password (and, if asked, the two-factor code on the next line) from standard input")
	otp := fs.String("otp", "", "with --username: the two-factor code, for scripts (asked for when needed otherwise)")
	realm := fs.String("realm", "local", "with --username: local or ldap")
	expires := fs.String("expires", "30d", "with --username: lifetime of the token created (Go duration or days)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *username != "" {
		if *tokenStdin || r.tokenFile != "" {
			return errors.New("--username signs in with a password; leave out --token-stdin and --token-file")
		}
		ttl, err := parseLifetime(*expires)
		if err != nil {
			return fmt.Errorf("--expires: %w", err)
		}
		if r.server == "" {
			r.server = savedCredentials().Server
		}
		if r.server == "" {
			return errors.New("--server (or HANGAR_URL) is required")
		}
		l := &passwordLogin{server: r.server, username: *username, realm: *realm, otp: *otp,
			expires: ttl, timeout: r.timeout, stderr: stderr}
		if *passwordStdin {
			l.lines = bufio.NewReader(stdin)
		} else if f, ok := stdin.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
			l.terminal = f
		}
		user, token, err := l.run(ctx)
		if err != nil {
			return err
		}
		r.resolved = token
		return saveLogin(r, user, stdout)
	}
	if *tokenStdin {
		b, err := io.ReadAll(io.LimitReader(stdin, 64<<10))
		if err != nil {
			return err
		}
		r.given = strings.TrimSpace(string(b))
	}
	c, err := r.client(stderr)
	if err != nil {
		return err
	}
	var s struct {
		User struct {
			Username string `json:"username"`
		} `json:"user"`
		AuthMethod string `json:"auth_method"`
	}
	if err := c.Do(ctx, http.MethodGet, "/me", nil, &s); err != nil {
		return fmt.Errorf("the token was not accepted: %w", err)
	}
	return saveLogin(r, s.User.Username, stdout)
}

// saveLogin saves the server and the token r resolved, private to the user.
func saveLogin(r remoteFlags, username string, stdout io.Writer) error {
	p, err := credentialsPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	server := strings.TrimSuffix(strings.TrimRight(r.server, "/"), "/api/v1")
	b, _ := json.MarshalIndent(credentials{Server: server, Token: r.token()}, "", "  ")
	if err := os.WriteFile(p, append(b, '\n'), 0o600); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "Logged in to %s as %s. Saved to %s.\n", server, username, p)
	return err
}

func logoutCmd(stdout io.Writer) error {
	p, err := credentialsPath()
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, err = fmt.Fprintf(stdout, "Removed %s.\n", p)
	return err
}

func searchCmd(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := cliFlagSet("search", stderr)
	var r remoteFlags
	r.register(fs)
	limit := fs.Int("limit", 20, "results to show (at most 100)")
	asJSON := fs.Bool("json", false, "print the API answer as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	q := strings.Join(fs.Args(), " ")
	if q == "" {
		return errors.New("usage: hangar search QUERY (format:npm repo:NAME sha256:HEX qualifiers work)")
	}
	c, err := r.client(stderr)
	if err != nil {
		return err
	}
	var res struct {
		Items []struct {
			Format      string `json:"format"`
			Coordinates string `json:"coordinates"`
			Repository  string `json:"repository"`
			Versions    int    `json:"versions"`
			Security    string `json:"security"`
		} `json:"items"`
		Total int `json:"total"`
	}
	var raw json.RawMessage
	v := url.Values{"q": {q}, "limit": {fmt.Sprint(min(max(*limit, 1), 100))}}
	if err := c.Do(ctx, http.MethodGet, "/search?"+v.Encode(), nil, &raw); err != nil {
		return err
	}
	if *asJSON {
		_, err := fmt.Fprintln(stdout, string(raw))
		return err
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return err
	}
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "FORMAT\tPACKAGE\tREPOSITORY\tVERSIONS\tSECURITY")
	for _, it := range res.Items {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\n", it.Format, it.Coordinates, it.Repository, it.Versions, it.Security)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "%d of %d shown\n", len(res.Items), res.Total)
	return err
}

func promoteCmd(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := cliFlagSet("promote", stderr)
	var r remoteFlags
	r.register(fs)
	from := fs.String("repository", "", "source repository (required)")
	namespace := fs.String("namespace", "", "namespace: npm scope (@acme), Maven groupId, image path")
	name := fs.String("name", "", "package or image name (required)")
	ver := fs.String("version", "", "version or tag (required)")
	to := fs.String("to", "", "target hosted repository (required)")
	move := fs.Bool("move", false, "delete the version from the source after copying")
	maxSev := fs.String("max-severity", "", "refuse versions with open findings this severe or worse: critical, high, medium, low")
	requireScan := fs.Bool("require-scan", false, "with --max-severity, refuse versions not scanned yet")
	asJSON := fs.Bool("json", false, "print the API answer as JSON")
	note := fs.String("note", "", "for a target whose promotions need approval: a note for the approver")
	wait := fs.Duration("wait", 0, "for a target whose promotions need approval: wait this long for the decision; "+
		"exit 0 when approved, non-zero when rejected, failed or not decided in time")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *from == "" || *name == "" || *ver == "" || *to == "" {
		return errors.New("--repository, --name, --version and --to are required")
	}
	c, err := r.client(stderr)
	if err != nil {
		return err
	}
	id, err := findComponent(ctx, c, *from, *namespace, *name, *ver)
	if err != nil {
		return err
	}
	body := map[string]any{"repository": *to, "move": *move}
	if *maxSev != "" {
		body["max_severity"] = *maxSev
	}
	if *requireScan {
		body["require_scan"] = true
	}
	if *note != "" {
		body["note"] = *note
	}
	var raw json.RawMessage
	if err := c.Do(ctx, http.MethodPost, "/components/"+url.PathEscape(id)+":promote", body, &raw); err != nil {
		return err
	}
	var res struct {
		From        string `json:"from"`
		To          string `json:"to"`
		Assets      int    `json:"assets"`
		BytesCopied int64  `json:"bytes_copied"`
		Moved       bool   `json:"moved"`
		Pending     bool   `json:"pending"`
		Request     *struct {
			ID string `json:"id"`
		} `json:"request"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return err
	}
	if *asJSON {
		// The answer is the output; --wait still waits, its outcome in the
		// exit code and its messages on stderr.
		if _, err := fmt.Fprintln(stdout, string(raw)); err != nil {
			return err
		}
		if !res.Pending || *wait <= 0 || res.Request == nil {
			return nil
		}
		return waitForDecision(ctx, c, res.Request.ID, *wait, stderr)
	}
	coords := strings.Trim(*namespace+"/"+*name, "/") + " " + *ver
	if res.Pending {
		// The target's promotions need approval (four eyes): nothing was
		// copied yet, and saying "promoted" would mislead a pipeline.
		id := ""
		if res.Request != nil {
			id = res.Request.ID
		}
		if _, err := fmt.Fprintf(stdout, "Promotion of %s to %s waits for approval (request %s); nothing copied yet.\n", coords, *to, id); err != nil {
			return err
		}
		if *wait <= 0 {
			return nil
		}
		return waitForDecision(ctx, c, id, *wait, stdout)
	}
	verb := "Promoted"
	if res.Moved {
		verb = "Moved"
	}
	_, err = fmt.Fprintf(stdout, "%s %s %s from %s to %s: %d files, %d bytes copied.\n", verb, strings.Trim(*namespace+"/"+*name, "/"), *ver,
		res.From, res.To, res.Assets, res.BytesCopied)
	return err
}

// decisionPoll is how often waitForDecision asks.
var decisionPoll = 5 * time.Second

// waitForDecision polls promotion request id until it is decided or wait
// passes: nil when approved and copied, an error otherwise. The status
// turns approved when the copy starts; promoted_at says it finished (a
// server without the field is taken at its status).
func waitForDecision(ctx context.Context, c *cac.Client, id string, wait time.Duration, stdout io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	for {
		var page struct {
			Items []struct {
				ID        string `json:"id"`
				Status    string `json:"status"`
				DecidedBy string `json:"decided_by"`
				Decision  string `json:"decision_note"`
				Error     string `json:"error"`
				// Absent from servers before 0.13; null until the copy ends.
				PromotedAt json.RawMessage `json:"promoted_at"`
			} `json:"items"`
		}
		if err := c.Do(ctx, http.MethodGet, "/promotion-requests?status=all&limit=500", nil, &page); err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("promotion request %s: not decided within %s", id, wait)
			}
			return err
		}
		for _, r := range page.Items {
			if r.ID != id {
				continue
			}
			switch r.Status {
			case "approved":
				if string(r.PromotedAt) == "null" {
					break // approved, still copying
				}
				_, err := fmt.Fprintf(stdout, "Approved by %s and promoted.\n", r.DecidedBy)
				return err
			case "rejected":
				return fmt.Errorf("promotion request %s was rejected by %s: %s", id, r.DecidedBy, r.Decision)
			case "failed":
				return fmt.Errorf("promotion request %s was approved but failed: %s", id, r.Error)
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("promotion request %s: not decided within %s", id, wait)
		case <-time.After(decisionPoll):
		}
	}
}

// findComponent returns the id of a version in a repository.
func findComponent(ctx context.Context, c *cac.Client, repo, namespace, name, ver string) (string, error) {
	v := url.Values{"repository": {repo}, "name": {name}, "limit": {"200"}}
	if namespace != "" {
		v.Set("namespace", namespace)
	}
	var found []string // "id namespace"
	for path := "/components?" + v.Encode(); ; {
		var page struct {
			Items []struct {
				ID        string `json:"id"`
				Namespace string `json:"namespace"`
				Version   string `json:"version"`
			} `json:"items"`
			NextCursor *string `json:"next_cursor"`
		}
		if err := c.Do(ctx, http.MethodGet, path, nil, &page); err != nil {
			return "", err
		}
		for _, it := range page.Items {
			if it.Version == ver && (namespace == "" || it.Namespace == namespace) {
				found = append(found, it.ID+" "+it.Namespace)
			}
		}
		if page.NextCursor == nil || *page.NextCursor == "" {
			break
		}
		v.Set("cursor", *page.NextCursor)
		path = "/components?" + v.Encode()
	}
	switch len(found) {
	case 0:
		return "", fmt.Errorf("%s has no version %s of %s", repo, ver, strings.Trim(namespace+"/"+name, "/"))
	case 1:
		id, _, _ := strings.Cut(found[0], " ")
		return id, nil
	}
	// Without --namespace a name can match in several namespaces (two npm
	// scopes, two Maven groups): promoting one of them at random is wrong.
	var spaces []string
	for _, f := range found {
		_, ns, _ := strings.Cut(f, " ")
		spaces = append(spaces, ns)
	}
	return "", fmt.Errorf("%s %s of %s is in several namespaces (%s): pass --namespace", repo, ver, name, strings.Join(spaces, ", "))
}

func uploadCmd(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := cliFlagSet("upload", stderr)
	var r remoteFlags
	r.register(fs)
	repo := fs.String("repository", "", "hosted raw repository (required)")
	dir := fs.String("to", "", "directory in the repository the files go to")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *repo == "" || fs.NArg() == 0 {
		return errors.New("usage: hangar upload --repository NAME [--to DIR] FILE")
	}
	c, err := r.client(stderr)
	if err != nil {
		return err
	}
	for _, f := range fs.Args() {
		fh, err := os.Open(f) // #nosec G304 -- the user names the files to upload
		if err != nil {
			return err
		}
		st, err := fh.Stat()
		if err != nil || st.IsDir() {
			_ = fh.Close()
			return fmt.Errorf("%s: not a file", f)
		}
		dest := path.Join(strings.Trim(*dir, "/"), filepath.Base(f))
		if dest == ".." || strings.HasPrefix(dest, "../") {
			_ = fh.Close()
			return fmt.Errorf("--to %q leaves the repository", *dir)
		}
		var segs []string
		for _, s := range strings.Split(dest, "/") {
			segs = append(segs, url.PathEscape(s))
		}
		err = c.PutContent(ctx, "/repository/"+url.PathEscape(*repo)+"/"+strings.Join(segs, "/"), fh, st.Size())
		_ = fh.Close()
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "%s/repository/%s/%s (%d bytes)\n", c.Server(), *repo, dest, st.Size())
	}
	return nil
}

func doctorCmd(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := cliFlagSet("doctor", stderr)
	var r remoteFlags
	r.register(fs)
	asJSON := fs.Bool("json", false, "print the API answer as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	c, err := r.client(stderr)
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := c.Do(ctx, http.MethodGet, "/system/status", nil, &raw); err != nil {
		return err
	}
	var st struct {
		State      string `json:"state"`
		Message    string `json:"message"`
		Version    string `json:"version"`
		Instance   string `json:"instance_name"`
		NodesUp    int    `json:"nodes_up"`
		NodesTotal int    `json:"nodes_total"`
		Deps       []struct {
			Name      string `json:"name"`
			Status    string `json:"status"`
			LatencyMS int    `json:"latency_ms"`
			Error     string `json:"error"`
		} `json:"dependencies"`
		Problems []struct {
			Node   string `json:"node"`
			Label  string `json:"label"`
			Status string `json:"status"`
			Detail string `json:"detail"`
		} `json:"problems"`
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return err
	}
	if *asJSON {
		_, _ = fmt.Fprintln(stdout, string(raw))
	} else {
		_, _ = fmt.Fprintf(stdout, "%s (%s) %s: %s — %s\nnodes: %d of %d up\n", c.Server(), st.Instance, st.Version, strings.ToUpper(st.State), st.Message, st.NodesUp, st.NodesTotal)
		for _, d := range st.Deps {
			line := fmt.Sprintf("  %-10s %-4s %4d ms", d.Name, d.Status, d.LatencyMS)
			if d.Error != "" {
				line += "  " + d.Error
			}
			_, _ = fmt.Fprintln(stdout, line)
		}
		for _, p := range st.Problems {
			where := ""
			if p.Node != "" {
				where = p.Node + ": "
			}
			_, _ = fmt.Fprintf(stdout, "  ! %s%s (%s) %s\n", where, p.Label, p.Status, p.Detail)
		}
	}
	switch st.State {
	case "ok":
		return nil
	case "degraded":
		return exitCode(2)
	default:
		return exitCode(1)
	}
}

// bundleCmd is hangar bundle export | import.
func bundleCmd(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || (args[0] != "export" && args[0] != "import") {
		return errors.New("usage: hangar bundle export --repository NAME [--component ID]... -o FILE, or hangar bundle import --repository NAME FILE")
	}
	sub, args := args[0], args[1:]
	fs := cliFlagSet("bundle "+sub, stderr)
	var r remoteFlags
	r.register(fs)
	repo := fs.String("repository", "", "repository (required): the source of an export, the hosted target of an import")
	var ids stringList
	out := fs.String("o", "", "export: file to write (required)")
	fs.Var(&ids, "component", "export: a version id to include (repeat); all versions when absent")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *repo == "" {
		return errors.New("--repository is required")
	}
	c, err := r.client(stderr)
	if err != nil {
		return err
	}
	path := "/repositories/" + url.PathEscape(*repo) + "/bundle:" + sub
	if sub == "export" {
		if *out == "" {
			return errors.New("-o FILE is required")
		}
		body, _ := json.Marshal(map[string]any{"components": []string(ids)})
		// Written beside the target and renamed over it when complete: a
		// failed export leaves an existing file as it was.
		f, err := os.CreateTemp(filepath.Dir(*out), "."+filepath.Base(*out)+".*.part")
		if err != nil {
			return err
		}
		err = c.Stream(ctx, http.MethodPost, path, "application/json", strings.NewReader(string(body)), int64(len(body)), f)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = os.Rename(f.Name(), *out) //nolint:gosec // the user names the output file; the part file is beside it
		}
		if err != nil {
			_ = os.Remove(f.Name()) //nolint:gosec // the part file this command created
			return err
		}
		st, err := os.Stat(*out) //nolint:gosec // the file this command just wrote
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "Wrote %s (%d bytes).\n", *out, st.Size())
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: hangar bundle import --repository NAME FILE")
	}
	f, err := os.Open(fs.Arg(0)) //nolint:gosec // the user names the bundle
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	var answer strings.Builder
	if err := c.Stream(ctx, http.MethodPost, path, "application/octet-stream", f, st.Size(), &answer); err != nil {
		return err
	}
	var res struct {
		Repository string `json:"repository"`
		Components int    `json:"components"`
		Blobs      int    `json:"blobs"`
		Bytes      int64  `json:"bytes"`
	}
	if err := json.Unmarshal([]byte(answer.String()), &res); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "Imported %d versions into %s (%d blobs, %d bytes).\n", res.Components, res.Repository, res.Blobs, res.Bytes)
	return err
}
