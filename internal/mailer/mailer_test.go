package mailer

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"io"
	"math/big"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeServer is a small SMTP server: EHLO, STARTTLS, AUTH PLAIN, MAIL,
// RCPT, DATA, QUIT.
type fakeServer struct {
	ln       net.Listener
	tls      *tls.Config
	implicit bool // TLS from the first byte
	startTLS bool // offers STARTTLS
	mu       sync.Mutex
	auth     string // the PLAIN credentials seen
	from     string
	rcpt     []string
	data     string
	secured  bool
}

func newServer(t *testing.T, cert tls.Certificate, implicit, startTLS bool) *fakeServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeServer{ln: ln, tls: &tls.Config{Certificates: []tls.Certificate{cert}}, implicit: implicit, startTLS: startTLS}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(c)
		}
	}()
	return s
}

func (s *fakeServer) port() int { return s.ln.Addr().(*net.TCPAddr).Port }

func (s *fakeServer) serve(c net.Conn) {
	defer c.Close()
	secured := false
	if s.implicit {
		c = tls.Server(c, s.tls)
		secured = true
	}
	r, w := bufio.NewReader(c), bufio.NewWriter(c)
	say := func(line string) { _, _ = w.WriteString(line + "\r\n"); _ = w.Flush() }
	say("220 fake ESMTP")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		cmd := strings.ToUpper(strings.SplitN(line, " ", 2)[0])
		switch cmd {
		case "EHLO":
			if s.startTLS && !secured {
				say("250-fake")
				say("250-STARTTLS")
			} else {
				say("250-fake")
			}
			say("250 AUTH PLAIN")
		case "STARTTLS":
			say("220 go ahead")
			tc := tls.Server(c, s.tls)
			if tc.Handshake() != nil {
				return
			}
			c, secured = tc, true
			r, w = bufio.NewReader(c), bufio.NewWriter(c)
		case "AUTH":
			raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(line, "AUTH PLAIN "))
			s.mu.Lock()
			s.auth = string(raw)
			s.mu.Unlock()
			say("235 ok")
		case "MAIL":
			s.mu.Lock()
			s.from, s.secured = line, secured
			s.mu.Unlock()
			say("250 ok")
		case "RCPT":
			s.mu.Lock()
			s.rcpt = append(s.rcpt, line)
			s.mu.Unlock()
			say("250 ok")
		case "DATA":
			say("354 go")
			var b strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil || l == ".\r\n" {
					break
				}
				b.WriteString(l)
			}
			s.mu.Lock()
			s.data = b.String()
			s.mu.Unlock()
			say("250 queued")
		case "QUIT":
			say("221 bye")
			return
		default:
			say("502 no")
		}
	}
}

// selfSigned is a certificate for 127.0.0.1 and its PEM file.
func selfSigned(t *testing.T) (tls.Certificate, string) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "smtp"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, file
}

func TestSend(t *testing.T) {
	cert, ca := selfSigned(t)
	for _, mode := range []string{StartTLS, TLS, None} {
		t.Run(mode, func(t *testing.T) {
			srv := newServer(t, cert, mode == TLS, mode == StartTLS)
			m, err := New(Config{Host: "127.0.0.1", Port: srv.port(), TLS: mode, CAFile: ca,
				Username: "hangar", Password: "s3cret", From: "Hangar <hangar@example.com>"})
			if err != nil {
				t.Fatal(err)
			}
			// A package name trying to add a header.
			subject := "[Hangar] Quarantined evil\r\nBcc: victim@example.com 1.0 — ü"
			if err := m.Send(context.Background(), []string{"ops@example.com", "sec@example.com"}, subject, "Repository: npm\nReason: malware"); err != nil {
				t.Fatal(err)
			}
			srv.mu.Lock()
			defer srv.mu.Unlock()
			if want := mode != None; srv.secured != want {
				t.Errorf("secured = %v", srv.secured)
			}
			if srv.auth != "\x00hangar\x00s3cret" || srv.from != "MAIL FROM:<hangar@example.com>" || len(srv.rcpt) != 2 {
				t.Errorf("auth %q, from %q, rcpt %q", srv.auth, srv.from, srv.rcpt)
			}
			msg, err := mail.ReadMessage(strings.NewReader(srv.data))
			if err != nil {
				t.Fatal(err)
			}
			dec := new(mime.WordDecoder)
			got, _ := dec.DecodeHeader(msg.Header.Get("Subject"))
			if got != "[Hangar] Quarantined evil  Bcc: victim@example.com 1.0 — ü" || msg.Header.Get("Bcc") != "" {
				t.Errorf("subject %q, bcc %q", got, msg.Header.Get("Bcc"))
			}
			if msg.Header.Get("Auto-Submitted") != "auto-generated" || msg.Header.Get("To") != "ops@example.com, sec@example.com" {
				t.Errorf("headers %v", msg.Header)
			}
			body := new(strings.Builder)
			_, _ = io.Copy(body, quotedprintable.NewReader(msg.Body))
			if strings.TrimRight(body.String(), "\r\n") != "Repository: npm\r\nReason: malware" {
				t.Errorf("body %q", body.String())
			}
		})
	}
}

func TestSendRefusals(t *testing.T) {
	cert, ca := selfSigned(t)
	// STARTTLS required, not offered: nothing is sent in the clear.
	srv := newServer(t, cert, false, false)
	m, _ := New(Config{Host: "127.0.0.1", Port: srv.port(), CAFile: ca, From: "hangar@example.com"})
	if err := m.Send(context.Background(), []string{"ops@example.com"}, "s", "b"); err == nil || !strings.Contains(err.Error(), "does not offer STARTTLS") {
		t.Errorf("no STARTTLS: %v", err)
	}
	// An untrusted certificate.
	srv = newServer(t, cert, false, true)
	m, _ = New(Config{Host: "127.0.0.1", Port: srv.port(), From: "hangar@example.com"})
	if err := m.Send(context.Background(), []string{"ops@example.com"}, "s", "b"); err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Errorf("untrusted: %v", err)
	}
	if _, err := New(Config{Host: "smtp", From: "not an address"}); err == nil {
		t.Error("bad from accepted")
	}
}
