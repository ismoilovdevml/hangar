package audit

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// Sink receives every audit event as it is recorded (Options.Sink). Send
// must not block.
type Sink interface {
	Send(e core.AuditEvent)
}

// SyslogConfig is where and how the audit events are forwarded.
type SyslogConfig struct {
	// Address is udp://host:port, tcp://host:port or tls://host:port.
	Address  string
	Facility int
	AppName  string
	// Framing on tcp and tls: octet-counting or newline.
	Framing   string
	CAFile    string
	QueueSize int
	Logger    *slog.Logger
}

// Syslog forwards audit events to a syslog receiver as RFC 5424 messages
// whose text is the event as JSON. It never blocks the request that
// records an event: when its queue is full, the event is dropped and
// counted (the database keeps it).
type Syslog struct {
	cfg      SyslogConfig
	network  string // udp or tcp
	addr     string
	tls      *tls.Config
	hostname string
	queue    chan core.AuditEvent
	done     chan struct{}
	stop     chan struct{}
	once     sync.Once

	sent    atomic.Uint64
	dropped atomic.Uint64
}

// SyslogStats counts what the forwarder did.
type SyslogStats struct{ Sent, Dropped uint64 }

// NewSyslog starts the forwarder; Close stops it.
func NewSyslog(cfg SyslogConfig) (*Syslog, error) {
	u, err := url.Parse(cfg.Address)
	if err != nil || u.Host == "" || u.Port() == "" {
		return nil, fmt.Errorf("audit syslog: address %q: want udp://, tcp:// or tls://host:port", cfg.Address)
	}
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = 10000
	}
	if cfg.AppName == "" {
		cfg.AppName = "hangar"
	}
	if cfg.Framing == "" {
		cfg.Framing = "octet-counting"
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	s := &Syslog{cfg: cfg, addr: u.Host, queue: make(chan core.AuditEvent, cfg.QueueSize),
		done: make(chan struct{}), stop: make(chan struct{})}
	switch u.Scheme {
	case "udp":
		s.network = "udp"
	case "tcp":
		s.network = "tcp"
	case "tls":
		s.network = "tcp"
		s.tls = &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12}
		if cfg.CAFile != "" {
			pem, err := os.ReadFile(cfg.CAFile)
			if err != nil {
				return nil, fmt.Errorf("audit syslog: ca_file: %w", err)
			}
			pool, err := x509.SystemCertPool()
			if err != nil || pool == nil {
				pool = x509.NewCertPool()
			}
			if !pool.AppendCertsFromPEM(pem) {
				return nil, fmt.Errorf("audit syslog: ca_file %s holds no PEM certificate", cfg.CAFile)
			}
			s.tls.RootCAs = pool
		}
	default:
		return nil, fmt.Errorf("audit syslog: address %q: want udp://, tcp:// or tls://", cfg.Address)
	}
	if s.hostname, err = os.Hostname(); err != nil || s.hostname == "" {
		s.hostname = "-"
	}
	s.hostname = header(s.hostname, 255)
	go s.run()
	return s, nil
}

// Send queues e; a full queue drops it.
func (s *Syslog) Send(e core.AuditEvent) {
	select {
	case s.queue <- e:
	default:
		if n := s.dropped.Add(1); n == 1 || n%1000 == 0 {
			s.cfg.Logger.Warn("audit syslog: queue full, events dropped", "dropped", n, "address", s.cfg.Address)
		}
	}
}

// Stats returns the counters.
func (s *Syslog) Stats() SyslogStats {
	return SyslogStats{Sent: s.sent.Load(), Dropped: s.dropped.Load()}
}

// Close sends what is queued, until ctx ends, and stops.
func (s *Syslog) Close(ctx context.Context) error {
	s.once.Do(func() { close(s.stop) })
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Syslog) run() {
	defer close(s.done)
	var conn net.Conn
	defer func() {
		if conn != nil {
			_ = conn.Close()
		}
	}()
	backoff := time.Second
	for {
		var e core.AuditEvent
		select {
		case e = <-s.queue:
		case <-s.stop:
			// Drain what is queued, once, without waiting on a dead receiver.
			for {
				select {
				case e = <-s.queue:
					if conn == nil {
						var err error
						if conn, err = s.dial(); err != nil {
							return
						}
					}
					if s.write(conn, e) != nil {
						return
					}
				default:
					return
				}
			}
		}
		msg := s.format(e)
		// One event is retried until it is written or the forwarder stops:
		// a receiver that restarts loses nothing that fit in the queue.
		for {
			if conn == nil {
				c, err := s.dial()
				if err != nil {
					s.cfg.Logger.Warn("audit syslog: cannot connect", "address", s.cfg.Address, "error", err, "retry_in", backoff)
					select {
					case <-time.After(backoff):
						backoff = min(backoff*2, 30*time.Second)
						continue
					case <-s.stop:
						s.dropped.Add(1)
						return
					}
				}
				conn, backoff = c, time.Second
			}
			if !s.alive(conn) {
				_ = conn.Close()
				conn = nil
				continue
			}
			if err := s.writeMsg(conn, msg); err != nil {
				_ = conn.Close()
				conn = nil
				if s.network == "udp" {
					s.dropped.Add(1) // a datagram is not retried
					break
				}
				continue
			}
			s.sent.Add(1)
			break
		}
	}
}

func (s *Syslog) dial() (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	d := &net.Dialer{}
	var c net.Conn
	var err error
	if s.tls != nil {
		c, err = (&tls.Dialer{NetDialer: d, Config: s.tls}).DialContext(ctx, "tcp", s.addr)
	} else {
		c, err = d.DialContext(ctx, s.network, s.addr)
	}
	if err != nil || s.network == "udp" {
		return c, err
	}
	return watch(c), nil
}

func (s *Syslog) write(conn net.Conn, e core.AuditEvent) error {
	if err := s.writeMsg(conn, s.format(e)); err != nil {
		return err
	}
	s.sent.Add(1)
	return nil
}

// watched is a stream connection whose reader notices the receiver
// closing it: a socket the receiver left takes the next write without
// error and loses it. Receivers send nothing, so any end of reading means
// the connection is gone.
type watched struct {
	net.Conn
	gone chan struct{}
}

func watch(c net.Conn) *watched {
	w := &watched{Conn: c, gone: make(chan struct{})}
	go func() {
		_, _ = io.Copy(io.Discard, c)
		close(w.gone)
	}()
	return w
}

// alive reports whether conn is still open as far as is known.
func (s *Syslog) alive(conn net.Conn) bool {
	w, ok := conn.(*watched)
	if !ok {
		return true
	}
	select {
	case <-w.gone:
		return false
	default:
		return true
	}
}

// writeMsg sends one message with the framing of the transport.
func (s *Syslog) writeMsg(conn net.Conn, msg []byte) error {
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	var frame []byte
	switch {
	case s.network == "udp":
		frame = msg
	case s.cfg.Framing == "newline":
		// A new slice: msg is sent again after a failed write.
		frame = make([]byte, 0, len(msg)+1)
		frame = append(frame, msg...)
		frame = append(frame, '\n')
	default:
		frame = append([]byte(strconv.Itoa(len(msg))+" "), msg...)
	}
	_, err := conn.Write(frame)
	return err
}

// Severities of RFC 5424.
const (
	sevError   = 3
	sevWarning = 4
	sevInfo    = 6
)

// format is the RFC 5424 message of e: the event as JSON for its text,
// the action as MSGID.
func (s *Syslog) format(e core.AuditEvent) []byte {
	sev := sevInfo
	switch e.Outcome {
	case core.OutcomeDenied:
		sev = sevWarning
	case core.OutcomeError:
		sev = sevError
	}
	body, err := json.Marshal(map[string]any{
		"at": e.At.UTC().Format(time.RFC3339Nano), "actor": e.Actor, "action": e.Action, "target": e.Target,
		"outcome": e.Outcome, "ip": e.IP, "details": e.Details,
	})
	if err != nil {
		body, _ = json.Marshal(map[string]any{"action": e.Action, "error": "details not encodable"})
	}
	pri := s.cfg.Facility*8 + sev
	// PRI VERSION TIMESTAMP HOSTNAME APP-NAME PROCID MSGID STRUCTURED-DATA MSG
	head := fmt.Sprintf("<%d>1 %s %s %s %d %s - ", pri, e.At.UTC().Format("2006-01-02T15:04:05.000000Z"),
		s.hostname, header(s.cfg.AppName, 48), os.Getpid(), header(e.Action, 32))
	return append([]byte(head), body...)
}

// header is s as a header field: printable ASCII without spaces, at most n
// bytes, "-" when empty.
func header(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r <= ' ' || r > '~' {
			return '_'
		}
		return r
	}, s)
	if len(s) > n {
		s = s[:n]
	}
	if s == "" {
		return "-"
	}
	return s
}

var _ Sink = (*Syslog)(nil)
