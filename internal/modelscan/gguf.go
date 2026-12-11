package modelscan

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Limits of a GGUF metadata walk. A model's metadata (with a 150k-token
// vocabulary) has a few hundred thousand values.
const (
	maxGGUFKeys     = 1 << 16
	maxGGUFValues   = 1 << 24
	maxGGUFKeyBytes = 1 << 16
	maxGGUFDepth    = 4
)

// GGUF metadata value types (ggml docs/gguf.md).
const (
	ggufString = 8
	ggufArray  = 9
)

// ggufFixed are the sizes of the fixed-size value types.
var ggufFixed = map[uint32]uint64{0: 1, 1: 1, 2: 2, 3: 2, 4: 4, 5: 4, 6: 4, 7: 1, 10: 8, 11: 8, 12: 8}

// scanGGUF checks the chat templates in a GGUF file's metadata
// (tokenizer.chat_template, tokenizer.chat_template.<name>). Tensors hold
// no code and are not read. A file that is not GGUF, or is cut short,
// is not looked at: a runtime would not load it.
func scanGGUF(ra io.ReaderAt, size int64) Result {
	w := &ggufWalk{p: newPager(ra, size)}
	if err := w.walk(); errors.Is(err, errTooBig) {
		return Result{Hazards: []string{"has GGUF metadata too large to check"}}
	}
	return hazards(w.hazard)
}

type ggufWalk struct {
	p      *pager
	bo     binary.ByteOrder
	v1     bool // version 1: 32-bit counts and lengths
	values int
	hazard string
}

var errTooBig = errors.New("beyond the scan's limits")

func (w *ggufWalk) walk() error {
	b, err := w.p.read(8)
	if err != nil {
		return err
	}
	if string(b[:4]) != "GGUF" {
		return nil
	}
	w.bo = binary.LittleEndian
	version := w.bo.Uint32(b[4:])
	if version > 0xFFFF {
		w.bo = binary.BigEndian // version 3 big-endian files
		version = w.bo.Uint32(b[4:])
	}
	w.v1 = version == 1
	if _, err := w.count(); err != nil { // tensor count
		return err
	}
	keys, err := w.count()
	if err != nil {
		return err
	}
	if keys > maxGGUFKeys {
		return errTooBig
	}
	for i := uint64(0); i < keys && w.hazard == ""; i++ {
		key, err := w.str(maxGGUFKeyBytes)
		if err != nil {
			return err
		}
		t, err := w.u32()
		if err != nil {
			return err
		}
		if t == ggufString && (key == "tokenizer.chat_template" || strings.HasPrefix(key, "tokenizer.chat_template.")) {
			if err := w.template(); err != nil {
				return err
			}
			continue
		}
		if err := w.value(t, 0); err != nil {
			return err
		}
	}
	return nil
}

// template reads a chat template and checks it.
func (w *ggufWalk) template() error {
	n, err := w.count()
	if err != nil {
		return err
	}
	if n > w.p.left() {
		return errTruncated
	}
	if n > maxTemplate {
		w.hazard = fmt.Sprintf("has a chat template larger than %d bytes", maxTemplate)
		return nil
	}
	b, err := w.p.read(int(n))
	if err != nil {
		return err
	}
	w.hazard = templateHazard(string(b))
	return nil
}

// value skips a value of type t.
func (w *ggufWalk) value(t uint32, depth int) error {
	if w.values++; w.values > maxGGUFValues {
		return errTooBig
	}
	if n, ok := ggufFixed[t]; ok {
		return w.p.skip(n)
	}
	switch t {
	case ggufString:
		n, err := w.count()
		if err != nil {
			return err
		}
		return w.p.skip(n)
	case ggufArray:
		if depth >= maxGGUFDepth {
			return errTooBig
		}
		et, err := w.u32()
		if err != nil {
			return err
		}
		n, err := w.count()
		if err != nil {
			return err
		}
		if size, ok := ggufFixed[et]; ok {
			if n > w.p.left() {
				return errTruncated
			}
			w.values += int(min(n, maxGGUFValues))
			return w.p.skip(n * size)
		}
		for i := uint64(0); i < n; i++ {
			if err := w.value(et, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	return errTruncated // an unknown type: not a file a runtime loads
}

func (w *ggufWalk) u32() (uint32, error) {
	b, err := w.p.read(4)
	if err != nil {
		return 0, err
	}
	return w.bo.Uint32(b), nil
}

// count reads a count or length: 32 bits in version 1, 64 after.
func (w *ggufWalk) count() (uint64, error) {
	if w.v1 {
		n, err := w.u32()
		return uint64(n), err
	}
	b, err := w.p.read(8)
	if err != nil {
		return 0, err
	}
	return w.bo.Uint64(b), nil
}

// str reads a string of at most limit bytes.
func (w *ggufWalk) str(limit int) (string, error) {
	n, err := w.count()
	if err != nil {
		return "", err
	}
	switch {
	case n > w.p.left():
		return "", errTruncated
	case n >= uint64(limit): //nolint:gosec // limit > 0
		return "", errTooBig
	}
	b, err := w.p.read(int(n)) //nolint:gosec // n < limit
	return string(b), err
}
