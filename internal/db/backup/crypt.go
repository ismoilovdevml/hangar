package backup

import (
	"bufio"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"golang.org/x/crypto/chacha20poly1305"
)

// Encrypted backups: the archive sealed in 64 KiB chunks with
// ChaCha20-Poly1305 (the STREAM construction of age: a chunk counter and a
// last-chunk flag in each nonce, so chunks cannot be dropped, reordered or
// cut short). The key is derived from security.secret_key with HKDF and a
// random salt in the header, so a backup is opened with the server's key
// and is useless without it.
//
//	header: "hangar-db-backup/enc1\n" | salt (16 bytes)
//	then:   chunks of up to 64 KiB plaintext + 16 bytes tag

const (
	encMagic   = "hangar-db-backup/enc1\n"
	saltSize   = 16
	chunkSize  = 64 << 10
	tagSize    = chacha20poly1305.Overhead
	nonceSize  = chacha20poly1305.NonceSize
	lastFlag   = 1
	hkdfInfo   = "hangar db backup v1"
	maxCounter = 1<<64 - 1
)

// ErrNoKey is returned when an encrypted backup opens with none of the keys.
var ErrNoKey = errors.New("the backup is encrypted with another security.secret_key")

func deriveKey(secret, salt []byte) ([]byte, error) {
	return hkdf.Key(sha256.New, secret, salt, hkdfInfo, chacha20poly1305.KeySize)
}

// Encrypt returns a writer that seals what is written to it into w with a
// key derived from secret; Close writes the last chunk and must be called.
func Encrypt(w io.Writer, secret []byte) (io.WriteCloser, error) {
	salt := make([]byte, saltSize)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	key, err := deriveKey(secret, salt)
	if err != nil {
		return nil, err
	}
	aead, err := chacha20poly1305.New(key)
	if err != nil {
		return nil, err
	}
	if _, err := io.WriteString(w, encMagic); err != nil {
		return nil, err
	}
	if _, err := w.Write(salt); err != nil {
		return nil, err
	}
	return &sealer{w: w, aead: aead, buf: make([]byte, 0, chunkSize)}, nil
}

type sealer struct {
	w       io.Writer
	aead    cipher.AEAD
	buf     []byte
	counter uint64
	out     []byte
	closed  bool
}

func nonce(counter uint64, last bool) []byte {
	n := make([]byte, nonceSize)
	binary.BigEndian.PutUint64(n[nonceSize-9:nonceSize-1], counter)
	if last {
		n[nonceSize-1] = lastFlag
	}
	return n
}

func (s *sealer) Write(p []byte) (int, error) {
	if s.closed {
		return 0, errors.New("write after close")
	}
	n := 0
	for len(p) > 0 {
		// A full buffer is sealed only once more data arrives, so the last
		// chunk (sealed by Close) is never empty unless the input is.
		if len(s.buf) == chunkSize {
			if err := s.flush(false); err != nil {
				return n, err
			}
		}
		k := min(chunkSize-len(s.buf), len(p))
		s.buf = append(s.buf, p[:k]...)
		p, n = p[k:], n+k
	}
	return n, nil
}

func (s *sealer) flush(last bool) error {
	if s.counter == maxCounter {
		return errors.New("backup too large to encrypt")
	}
	s.out = s.aead.Seal(s.out[:0], nonce(s.counter, last), s.buf, nil)
	s.counter++
	s.buf = s.buf[:0]
	_, err := s.w.Write(s.out)
	return err
}

func (s *sealer) Close() error {
	if s.closed {
		return nil
	}
	s.closed = true
	return s.flush(true)
}

// IsEncrypted reports whether r (buffered) starts with an encrypted backup header.
func IsEncrypted(r *bufio.Reader) bool {
	b, err := r.Peek(len(encMagic))
	return err == nil && string(b) == encMagic
}

// Decrypt returns the plaintext of an encrypted backup read from r, trying
// each secret (the current security.secret_key, then previous ones). The
// returned reader fails with an error on any tampering or truncation.
func Decrypt(r io.Reader, secrets [][]byte) (io.Reader, error) {
	head := make([]byte, len(encMagic)+saltSize)
	if _, err := io.ReadFull(r, head); err != nil || string(head[:len(encMagic)]) != encMagic {
		return nil, errors.New("not an encrypted Hangar database backup")
	}
	salt := head[len(encMagic):]
	first := make([]byte, chunkSize+tagSize)
	n, err := io.ReadFull(r, first)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, fmt.Errorf("read the backup: %w", err)
	}
	first = first[:n]
	for _, secret := range secrets {
		key, err := deriveKey(secret, salt)
		if err != nil {
			return nil, err
		}
		aead, err := chacha20poly1305.New(key)
		if err != nil {
			return nil, err
		}
		// The key is the one that opens the first chunk, as the last one or
		// not; nothing is read ahead until it is found.
		if len(first) < tagSize {
			return nil, errors.New("the backup is truncated")
		}
		_, e1 := aead.Open(nil, nonce(0, false), first, nil)
		_, e2 := aead.Open(nil, nonce(0, true), first, nil)
		if e1 != nil && e2 != nil {
			continue
		}
		o := &opener{r: r, aead: aead, pending: first}
		if err := o.next(); err != nil {
			return nil, err
		}
		return o, nil
	}
	return nil, ErrNoKey
}

type opener struct {
	r       io.Reader
	aead    cipher.AEAD
	counter uint64
	pending []byte // the next sealed chunk, read ahead
	plain   []byte
	done    bool
	err     error
}

// next opens the pending chunk; it is the last one exactly when nothing
// follows it.
func (o *opener) next() error {
	sealed := o.pending
	if len(sealed) < tagSize {
		return errors.New("the backup is truncated")
	}
	ahead := make([]byte, chunkSize+tagSize)
	n, err := io.ReadFull(o.r, ahead)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return err
	}
	last := n == 0
	if !last && len(sealed) != chunkSize+tagSize {
		return errors.New("the backup is damaged: a short chunk before the end")
	}
	plain, err := o.aead.Open(nil, nonce(o.counter, last), sealed, nil)
	if err != nil {
		return errors.New("the backup is damaged or truncated (authentication failed)")
	}
	o.counter++
	o.plain, o.pending, o.done = plain, ahead[:n], last
	return nil
}

func (o *opener) Read(p []byte) (int, error) {
	for len(o.plain) == 0 {
		if o.err != nil {
			return 0, o.err
		}
		if o.done {
			return 0, io.EOF
		}
		if err := o.next(); err != nil {
			o.err = err
			return 0, err
		}
	}
	n := copy(p, o.plain)
	o.plain = o.plain[n:]
	return n, nil
}

// ErrPlain is returned by OpenArchive for a backup that is not encrypted
// while a key is given: a replaced file must not pass for the server's own.
var ErrPlain = errors.New("the backup is not encrypted, yet security.secret_key is set: restore it with --allow-unencrypted if it is yours")

// OpenArchive returns the archive of a backup file read from r, decrypted
// with secrets. A backup that is not encrypted is read as it is only when
// no secret is given or allowPlain is set.
func OpenArchive(r io.Reader, secrets [][]byte, allowPlain bool) (io.Reader, error) {
	br := bufio.NewReader(r)
	if !IsEncrypted(br) {
		if len(secrets) > 0 && !allowPlain {
			return nil, ErrPlain
		}
		return br, nil
	}
	if len(secrets) == 0 {
		return nil, errors.New("the backup is encrypted: give the server's security.secret_key")
	}
	return Decrypt(br, secrets)
}
