package audit

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// rfc5424 matches the header the forwarder writes.
var rfc5424 = regexp.MustCompile(`^<(\d+)>1 (\S+) (\S+) (\S+) (\d+) (\S+) - (\{.*\})$`)

func event(action, outcome string) core.AuditEvent {
	return core.AuditEvent{At: time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC), Actor: "alice", Action: action,
		Target: "repository:npm-hosted", Outcome: outcome, IP: "10.0.0.7", Details: map[string]any{"format": "npm"}}
}

func checkMessage(t *testing.T, msg string, wantPri int, wantAction string) {
	t.Helper()
	m := rfc5424.FindStringSubmatch(msg)
	if m == nil {
		t.Fatalf("not RFC 5424: %q", msg)
	}
	if pri, _ := strconv.Atoi(m[1]); pri != wantPri || m[4] != "hangar" || m[6] != wantAction || m[2] != "2026-12-17T09:00:00.000000Z" {
		head, _, _ := strings.Cut(m[0], "{")
		t.Errorf("header %q", head)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(m[7]), &body); err != nil {
		t.Fatal(err)
	}
	if body["actor"] != "alice" || body["action"] != wantAction || body["ip"] != "10.0.0.7" || body["details"].(map[string]any)["format"] != "npm" {
		t.Errorf("body %v", body)
	}
}

func TestSyslogUDP(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	s, err := NewSyslog(SyslogConfig{Address: "udp://" + pc.LocalAddr().String(), Facility: 10})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	s.Send(event("repository.delete", core.OutcomeDenied))
	buf := make([]byte, 4096)
	_ = pc.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, _, err := pc.ReadFrom(buf)
	if err != nil {
		t.Fatal(err)
	}
	checkMessage(t, string(buf[:n]), 10*8+sevWarning, "repository.delete") // authpriv.warning
}

// readFrames reads octet-counted frames.
func readFrames(t *testing.T, r *bufio.Reader, n int) []string {
	t.Helper()
	var out []string
	for range n {
		lenText, err := r.ReadString(' ')
		if err != nil {
			t.Fatal(err)
		}
		size, err := strconv.Atoi(strings.TrimSpace(lenText))
		if err != nil {
			t.Fatalf("frame length %q", lenText)
		}
		b := make([]byte, size)
		if _, err := io.ReadFull(r, b); err != nil {
			t.Fatal(err)
		}
		out = append(out, string(b))
	}
	return out
}

// TCP: octet counting, and nothing lost when the receiver restarts.
func TestSyslogTCPReconnects(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	s, err := NewSyslog(SyslogConfig{Address: "tcp://" + addr, Facility: 16})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	s.Send(event("token.create", core.OutcomeSuccess))
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	checkMessage(t, readFrames(t, bufio.NewReader(c), 1)[0], 16*8+sevInfo, "token.create")
	// The receiver goes away; events wait for it.
	_ = c.Close()
	_ = ln.Close()
	time.Sleep(100 * time.Millisecond)
	for i := range 3 {
		s.Send(event(fmt.Sprintf("user.login.%d", i), core.OutcomeError))
	}
	time.Sleep(300 * time.Millisecond)
	ln, err = net.Listen("tcp", addr)
	if err != nil {
		t.Skipf("port taken meanwhile: %v", err)
	}
	defer ln.Close()
	var got []string
	deadline := time.Now().Add(15 * time.Second)
	for len(got) < 3 && time.Now().Before(deadline) {
		_ = ln.(*net.TCPListener).SetDeadline(deadline)
		c, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		r := bufio.NewReader(c)
		for len(got) < 3 {
			f := readFrames(t, r, 1)
			got = append(got, f[0])
		}
		_ = c.Close()
	}
	for i, m := range got {
		checkMessage(t, m, 16*8+sevError, fmt.Sprintf("user.login.%d", i))
	}
	// The sender counts an event after its write returns, which can be just
	// after the receiver has read the frame.
	statsDeadline := time.Now().Add(5 * time.Second)
	for s.Stats().Sent < 4 && time.Now().Before(statsDeadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if st := s.Stats(); st.Sent < 4 {
		t.Errorf("stats %+v", st)
	}
}

func TestSyslogTLSNewline(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "siem"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	_ = os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	s, err := NewSyslog(SyslogConfig{Address: "tls://" + ln.Addr().String(), Facility: 13, Framing: "newline", CAFile: ca})
	if err != nil {
		t.Fatal(err)
	}
	s.Send(event("repository.create", core.OutcomeSuccess))
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	checkMessage(t, strings.TrimSuffix(line, "\n"), 13*8+sevInfo, "repository.create")
	if err := s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// A full queue drops instead of blocking the request.
func TestSyslogDropsWhenFull(t *testing.T) {
	s, err := NewSyslog(SyslogConfig{Address: "tcp://127.0.0.1:1", QueueSize: 2}) // nothing listens
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for range 100 {
		s.Send(event("x", core.OutcomeSuccess))
	}
	if time.Since(start) > time.Second {
		t.Errorf("Send blocked")
	}
	if st := s.Stats(); st.Dropped < 97 {
		t.Errorf("stats %+v", st)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = s.Close(ctx)
}

// The log hands every recorded event to its sink.
type memSink struct{ got chan core.AuditEvent }

func (m memSink) Send(e core.AuditEvent) { m.got <- e }

func TestLogSendsToSink(t *testing.T) {
	sink := memSink{got: make(chan core.AuditEvent, 1)}
	l := &Log{opts: Options{Sink: sink}, queue: make(chan core.AuditEvent, 1)}
	l.opts.defaults()
	if err := l.Record(context.Background(), core.AuditEvent{Action: "a", Actor: "bob"}); err != nil {
		t.Fatal(err)
	}
	if e := <-sink.got; e.Action != "a" || e.Outcome != core.OutcomeSuccess || e.At.IsZero() {
		t.Errorf("sink got %+v", e)
	}
}
