package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/ismoilovdevml/hangar/internal/version"
)

// Password sign-in of hangar login: the CLI signs in like the web UI
// (POST /auth/login, with the two-factor code when the account asks for
// one), creates a personal access token with the session, signs the
// session out and saves the token. The password is never saved.

// passwordLogin holds the inputs of a password sign-in.
type passwordLogin struct {
	server, username, realm, otp string
	expires                      time.Duration
	timeout                      time.Duration
	// lines reads the password (with --password-stdin) and, when the
	// server asks for it, the code; nil when standard input is a terminal.
	lines *bufio.Reader
	// terminal is standard input when it is a terminal.
	terminal *os.File
	stderr   io.Writer
}

// loginAPIError is the Error body of an answer.
type loginAPIError struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *loginAPIError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("the server answered %d", e.Status)
	}
	return e.Message
}

// readLine reads one line from the reader, without the line end.
func readLine(r *bufio.Reader) (string, error) {
	line, err := r.ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || line == "") {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// password reads the password: a line of standard input, or typed at the
// terminal without echo.
func (l *passwordLogin) password() (string, error) {
	if l.lines != nil {
		pw, err := readLine(l.lines)
		if err != nil || pw == "" {
			return "", errors.New("no password on standard input")
		}
		return pw, nil
	}
	if l.terminal == nil {
		return "", errors.New("standard input is not a terminal: pass the password with --password-stdin")
	}
	_, _ = fmt.Fprintf(l.stderr, "Password for %s: ", l.username)
	b, err := term.ReadPassword(int(l.terminal.Fd()))
	_, _ = fmt.Fprintln(l.stderr)
	if err != nil {
		return "", fmt.Errorf("read the password: %w", err)
	}
	return string(b), nil
}

// code reads the two-factor code after the server asked for it.
func (l *passwordLogin) code() (string, error) {
	r := l.lines
	if r == nil {
		if l.terminal == nil {
			return "", errors.New("two-factor sign-in is on for this account: pass the code with --otp")
		}
		r = bufio.NewReader(l.terminal)
	}
	_, _ = fmt.Fprint(l.stderr, "Two-factor code (or a recovery code): ")
	c, err := readLine(r)
	if l.lines == nil {
		_, _ = fmt.Fprintln(l.stderr)
	}
	if err != nil || strings.TrimSpace(c) == "" {
		return "", errors.New("two-factor sign-in is on for this account: pass the code with --otp or type it when asked")
	}
	return strings.TrimSpace(c), nil
}

// session is a browser-like client of one sign-in.
type session struct {
	base string
	hc   *http.Client
	csrf string
}

func (s *session) call(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "hangar-cli/"+version.Get().Version)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if s.csrf != "" {
		req.Header.Set("X-CSRF-Token", s.csrf)
	}
	resp, err := s.hc.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("%s %s: read answer: %w", method, path, err)
	}
	if t := resp.Header.Get("X-CSRF-Token"); t != "" {
		s.csrf = t
	}
	if resp.StatusCode >= http.StatusBadRequest {
		e := &loginAPIError{Status: resp.StatusCode}
		_ = json.Unmarshal(raw, e)
		return e
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("%s %s: decode answer: %w", method, path, err)
		}
	}
	return nil
}

// signedIn is the part of schema Session the CLI reads.
type signedIn struct {
	User struct {
		Username string `json:"username"`
	} `json:"user"`
	Privileges             []string `json:"privileges"`
	PasswordChangeRequired bool     `json:"password_change_required"`
	MFASetupRequired       bool     `json:"mfa_setup_required"`
}

// run signs in, creates the token and signs the session out. It returns
// the username and the token.
func (l *passwordLogin) run(ctx context.Context) (string, string, error) {
	u, err := url.Parse(strings.TrimRight(l.server, "/"))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", "", fmt.Errorf("server %q: want an http:// or https:// URL", l.server)
	}
	if u.Scheme == "http" && !loopback(u.Hostname()) {
		_, _ = fmt.Fprintf(l.stderr, "warning: %s is plain HTTP; the password travels unencrypted\n", u.Host)
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return "", "", err
	}
	s := &session{
		base: strings.TrimSuffix(u.String(), "/api/v1") + "/api/v1",
		hc: &http.Client{Jar: jar, Timeout: l.timeout, CheckRedirect: func(req *http.Request, _ []*http.Request) error {
			return fmt.Errorf("the server redirected to %s; pass the address it redirects to as --server", req.URL.Redacted())
		}},
	}
	password, err := l.password()
	if err != nil {
		return "", "", err
	}
	body := map[string]any{"username": l.username, "password": password, "realm": l.realm}
	if l.otp != "" {
		body["otp"] = l.otp
	}
	var who signedIn
	err = s.call(ctx, http.MethodPost, "/auth/login", body, &who)
	if e, ok := errors.AsType[*loginAPIError](err); ok && e.Code == "mfa_required" && l.otp == "" {
		code, cerr := l.code()
		if cerr != nil {
			return "", "", cerr
		}
		body["otp"] = code
		err = s.call(ctx, http.MethodPost, "/auth/login", body, &who)
	}
	if err != nil {
		if e, ok := errors.AsType[*loginAPIError](err); ok {
			switch e.Code {
			case "mfa_invalid":
				return "", "", errors.New("the two-factor code was not accepted")
			case "unauthenticated":
				return "", "", errors.New("wrong username or password")
			}
		}
		return "", "", fmt.Errorf("sign-in failed: %w", err)
	}
	// From here on the session ends whatever happens.
	defer func() { _ = s.call(context.WithoutCancel(ctx), http.MethodPost, "/auth/logout", nil, nil) }()
	switch {
	case who.PasswordChangeRequired:
		return "", "", errors.New("you must set a new password first: sign in to the web UI once")
	case who.MFASetupRequired:
		return "", "", errors.New("this server requires two-factor sign-in for your account: set it up in the web UI first (My account)")
	case len(who.Privileges) == 0:
		return "", "", errors.New("your account has no privileges to give a token")
	}
	host, _ := os.Hostname()
	name := "hangar login"
	if host != "" {
		name += " on " + host
	}
	var tok struct {
		Secret string `json:"secret"`
	}
	in := map[string]any{"name": name, "scopes": who.Privileges, "expires_at": time.Now().Add(l.expires).UTC().Format(time.RFC3339)}
	if err := s.call(ctx, http.MethodPost, "/tokens", in, &tok); err != nil {
		return "", "", fmt.Errorf("create an access token: %w", err)
	}
	if tok.Secret == "" {
		return "", "", errors.New("create an access token: the server sent no secret")
	}
	return who.User.Username, tok.Secret, nil
}
