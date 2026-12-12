// Package modelscan inspects model files for code that runs when they are
// loaded. PyTorch checkpoints (.bin, .pt, .pth, .ckpt), joblib and plain
// pickles are Python pickle streams: loading one may call any Python
// function it names (os.system, builtins.eval, subprocess.Popen). The scan
// walks the pickle opcodes without running them and lists the functions
// and classes the stream imports (GLOBAL, INST, STACK_GLOBAL); any outside
// a list of what tensors and arrays need makes the file unsafe.
// safetensors and GGUF files hold no code and are not pickles.
//
// Files without code can still be hazards: an ONNX model whose tensors
// name data outside its folder, and a chat template (in a GGUF file,
// tokenizer_config.json or chat_template.jinja) that reaches Python
// internals to escape the Jinja sandbox.
package modelscan

import (
	"archive/zip"
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
)

// Policy is a repository's rule for pickle files.
type Policy string

const (
	// Allow serves pickles as any file (the default).
	Allow Policy = "allow"
	// Scan refuses pickles that import anything beyond what tensors and
	// arrays need, and hazards.
	Scan Policy = "scan"
	// Deny refuses every pickle, and hazards: only safetensors, GGUF and
	// other formats without code are served.
	Deny Policy = "deny"
)

// Valid reports whether p is a known policy ("" is Allow).
func (p Policy) Valid() bool { return p == "" || p == Allow || p == Scan || p == Deny }

// Limits of a scan.
const (
	// MaxPickleBytes bounds one pickle stream read (a checkpoint's
	// data.pkl is small: tensors are stored beside it).
	MaxPickleBytes = 64 << 20
	maxPickles     = 8  // streams one after another (legacy torch.save)
	maxZipPickles  = 16 // pickles in one zip checkpoint
)

// pickleExts are the file names that may hold pickles. Others are not
// looked at: a .safetensors or .gguf file cannot run code.
var pickleExts = map[string]bool{
	".pkl": true, ".pickle": true, ".pt": true, ".pth": true, ".bin": true, ".ckpt": true,
	".joblib": true, ".dill": true, ".model": true,
	// Keras: a Lambda layer carries Python bytecode that runs when the model loads.
	".keras": true, ".h5": true, ".hdf5": true,
}

// hazardExts are the files without code that are checked for hazards.
var hazardExts = map[string]bool{".onnx": true, ".gguf": true, ".jinja": true}

// templateConfigs are the JSON files whose chat_template is checked.
var templateConfigs = map[string]bool{"tokenizer_config.json": true, "chat_template.json": true}

// MayHold reports whether a file of this name is looked at.
func MayHold(name string) bool { return Kind(name) != "" }

// Kind names the check File applies to a file of this name, "" for none.
// A result holds for that check only: callers that remember results by a
// file's content key them by its kind too, or a file scanned under one
// name would pass unchecked under another.
func Kind(name string) string {
	ext := strings.ToLower(path.Ext(name))
	switch {
	case ext == ".onnx":
		return "onnx"
	case ext == ".gguf":
		return "gguf"
	case ext == ".jinja":
		return "template"
	case templateConfigs[path.Base(name)]:
		return "template-config"
	case ext == ".keras" || ext == ".h5" || ext == ".hdf5":
		return "keras"
	case pickleExts[ext]:
		return "pickle"
	}
	return ""
}

// Result is what a scan found.
type Result struct {
	// Pickle is true when the file holds a pickle stream.
	Pickle bool
	// Imports are the module.name pairs the pickles import, sorted.
	Imports []string
	// Unsafe are those outside the safe list, and anything that kept the
	// scan from finishing ("unreadable: ...").
	Unsafe []string
	// Hazards are what makes a file without code unsafe to load, each
	// phrased to follow "a model file that".
	Hazards []string
}

// Refusal returns why policy refuses a file of this result, or "".
func (r Result) Refusal(p Policy) string {
	switch {
	case p == "" || p == Allow:
		return ""
	case len(r.Hazards) > 0:
		return "a model file that " + strings.Join(r.Hazards, "; ")
	case !r.Pickle:
		return ""
	case p == Deny:
		return "a model file that can run code when it is loaded; this repository accepts safetensors, GGUF and other formats without code"
	case len(r.Unsafe) > 0:
		u := r.Unsafe
		if len(u) > 5 {
			u = append(append([]string{}, u[:5]...), fmt.Sprintf("and %d more", len(r.Unsafe)-5))
		}
		return "a model file whose loading runs " + strings.Join(u, ", ")
	}
	return ""
}

// File scans the file name of size bytes read through ra.
func File(name string, ra io.ReaderAt, size int64) Result {
	if !MayHold(name) {
		return Result{}
	}
	head := make([]byte, 8)
	n, _ := ra.ReadAt(head, 0)
	head = head[:n]
	switch Kind(name) {
	case "onnx":
		return scanONNX(ra, size)
	case "gguf":
		return scanGGUF(ra, size)
	case "template":
		return scanTemplate(ra, size)
	case "template-config":
		return scanTokenizerConfig(ra, size)
	case "keras":
		return scanKeras(ra, size, bytes.HasPrefix(head, []byte("PK\x03\x04")))
	}
	switch {
	case bytes.HasPrefix(head, []byte("PK\x03\x04")):
		return scanZip(ra, size)
	case len(head) > 0 && isPickleStart(head[0]):
		var res Result
		res.Pickle = true
		scanStreams(bufio.NewReader(io.NewSectionReader(ra, 0, size)), &res)
		return res.finish()
	}
	return Result{}
}

// isPickleStart reports whether b can open a pickle stream: PROTO (the
// protocol 2+ header) or a protocol 0/1 opcode a pickle commonly starts
// with (a dict, list, tuple, mark or global).
func isPickleStart(b byte) bool {
	switch b {
	case 0x80, '(', '}', ']', ')', 'c':
		return true
	}
	return false
}

// scanZip scans the pickles of a zip checkpoint (torch.save since 1.6:
// <name>/data.pkl beside the tensor data).
func scanZip(ra io.ReaderAt, size int64) Result {
	var res Result
	zr, err := zip.NewReader(ra, size)
	if err != nil {
		return Result{}
	}
	n := 0
	for _, f := range zr.File {
		if !strings.HasSuffix(strings.ToLower(f.Name), ".pkl") {
			continue
		}
		res.Pickle = true
		if n++; n > maxZipPickles {
			res.Unsafe = append(res.Unsafe, fmt.Sprintf("unreadable: more than %d pickles", maxZipPickles))
			break
		}
		rc, err := f.Open()
		if err != nil {
			res.Unsafe = append(res.Unsafe, "unreadable: "+f.Name)
			continue
		}
		scanStreams(bufio.NewReader(rc), &res)
		_ = rc.Close()
	}
	return res.finish()
}

// scanStreams scans the pickles at the start of r, one after another.
func scanStreams(r *bufio.Reader, res *Result) {
	for i := 0; i < maxPickles; i++ {
		b, err := r.Peek(1)
		if err != nil || (i > 0 && b[0] != 0x80) {
			return // the end, or data after the pickles (legacy storages)
		}
		imports, err := scanPickle(io.LimitReader(r, MaxPickleBytes+1))
		res.Imports = append(res.Imports, imports...)
		if err != nil {
			res.Unsafe = append(res.Unsafe, "unreadable: "+err.Error())
			return
		}
	}
}

func (r Result) finish() Result {
	seen := map[string]bool{}
	var imports, unsafe []string
	for _, g := range r.Imports {
		if seen[g] {
			continue
		}
		seen[g] = true
		imports = append(imports, g)
		if !safeGlobal(g) {
			unsafe = append(unsafe, g)
		}
	}
	sort.Strings(imports)
	sort.Strings(unsafe)
	r.Imports = imports
	r.Unsafe = append(unsafe, r.Unsafe...)
	return r
}

var errTooLarge = fmt.Errorf("a pickle larger than %d bytes", MaxPickleBytes)

// scanPickle reads one pickle stream to its STOP and returns the globals it
// imports. It does not build the objects; it follows the strings pushed so
// STACK_GLOBAL (protocol 4) can be named, also through the memo.
func scanPickle(r io.Reader) ([]string, error) {
	br := &countingReader{r: r}
	var (
		imports  []string
		strs     []string              // recent strings on the stack, last on top
		memo     = map[uint64]string{} // memo index -> string stored there
		nextMemo uint64
	)
	push := func(s string) {
		strs = append(strs, s)
		if len(strs) > 16 {
			strs = strs[len(strs)-16:]
		}
	}
	pushOther := func() { strs = append(strs, "\x00") }
	for {
		op, err := br.byte()
		if err != nil {
			return imports, wrapEOF(err, br)
		}
		switch op {
		case '.': // STOP
			return imports, nil
		case 'c', 'i': // GLOBAL, INST: module\nname\n
			mod, err := br.line()
			if err != nil {
				return imports, wrapEOF(err, br)
			}
			name, err := br.line()
			if err != nil {
				return imports, wrapEOF(err, br)
			}
			imports = append(imports, mod+"."+name)
			pushOther()
		case 0x93: // STACK_GLOBAL: module and name from the stack
			if len(strs) < 2 || strs[len(strs)-1] == "\x00" || strs[len(strs)-2] == "\x00" {
				imports = append(imports, "an import whose name the scan cannot follow")
			} else {
				imports = append(imports, strs[len(strs)-2]+"."+strs[len(strs)-1])
				strs = strs[:len(strs)-2]
			}
			pushOther()
		case 'X', 'T', 'B': // BINUNICODE, BINSTRING, BINBYTES: 4-byte length
			s, err := br.counted(4)
			if err != nil {
				return imports, wrapEOF(err, br)
			}
			if op == 'X' {
				push(s)
			} else {
				pushOther()
			}
		case 0x8c, 'U', 'C': // SHORT_BINUNICODE, SHORT_BINSTRING, SHORT_BINBYTES: 1-byte length
			s, err := br.counted(1)
			if err != nil {
				return imports, wrapEOF(err, br)
			}
			if op == 0x8c {
				push(s)
			} else {
				pushOther()
			}
		case 0x8d, 0x8e, 0x96: // BINUNICODE8, BINBYTES8, BYTEARRAY8: 8-byte length
			s, err := br.counted(8)
			if err != nil {
				return imports, wrapEOF(err, br)
			}
			if op == 0x8d {
				push(s)
			} else {
				pushOther()
			}
		case 'V', 'S': // UNICODE, STRING: a line
			s, err := br.line()
			if err != nil {
				return imports, wrapEOF(err, br)
			}
			if op == 'V' {
				push(s)
			} else {
				push(strings.Trim(s, `'"`))
			}
		case 0x94: // MEMOIZE
			if len(strs) > 0 {
				memo[nextMemo] = strs[len(strs)-1]
			}
			nextMemo++
		case 'q', 'r', 'p': // BINPUT, LONG_BINPUT, PUT
			idx, err := br.index(op)
			if err != nil {
				return imports, wrapEOF(err, br)
			}
			if len(strs) > 0 {
				memo[idx] = strs[len(strs)-1]
			}
		case 'h', 'j', 'g': // BINGET, LONG_BINGET, GET
			idx, err := br.index(op)
			if err != nil {
				return imports, wrapEOF(err, br)
			}
			if s, ok := memo[idx]; ok {
				push(s)
			} else {
				pushOther()
			}
		case 0x82, 0x83, 0x84: // EXT1, EXT2, EXT4: the copyreg extension registry
			n := map[byte]int{0x82: 1, 0x83: 2, 0x84: 4}[op]
			if _, err := br.skip(int64(n)); err != nil {
				return imports, wrapEOF(err, br)
			}
			imports = append(imports, "an import from the extension registry")
			pushOther()
		default:
			n, ok := argBytes[op]
			if !ok {
				return imports, fmt.Errorf("not a pickle (opcode 0x%02x at byte %d)", op, br.n-1)
			}
			switch {
			case n == lineArg:
				if _, err := br.line(); err != nil {
					return imports, wrapEOF(err, br)
				}
			case n == len1Arg || n == len4Arg:
				w := 1
				if n == len4Arg {
					w = 4
				}
				if _, err := br.counted(w); err != nil {
					return imports, wrapEOF(err, br)
				}
			case n > 0:
				if _, err := br.skip(int64(n)); err != nil {
					return imports, wrapEOF(err, br)
				}
			}
			if op == 'R' || op == 0x81 || op == 0x92 || op == 'o' || op == 'b' {
				// REDUCE, NEWOBJ, NEWOBJ_EX, OBJ, BUILD consume the stack top.
				if len(strs) > 0 {
					strs = strs[:len(strs)-1]
				}
			}
			pushOther()
		}
	}
}

// Argument kinds in argBytes besides a fixed byte count.
const (
	lineArg = -1 // up to a newline
	len1Arg = -2 // a 1-byte length, then that many bytes
	len4Arg = -3 // a 4-byte length, then that many bytes
)

// argBytes are the remaining opcodes and their arguments (pickletools).
var argBytes = map[byte]int{
	'(': 0, '0': 0, '1': 0, '2': 0, 'F': lineArg, 'I': lineArg, 'J': 4, 'K': 1, 'L': lineArg, 'M': 2,
	'N': 0, 'P': lineArg, 'Q': 0, 'R': 0, 'a': 0, 'b': 0, 'd': 0, '}': 0, 'e': 0, 'l': 0, ']': 0,
	'o': 0, 's': 0, 't': 0, ')': 0, 'u': 0, 'G': 8,
	0x80: 1, 0x81: 0, 0x85: 0, 0x86: 0, 0x87: 0, 0x88: 0, 0x89: 0, 0x8a: len1Arg, 0x8b: len4Arg,
	0x8f: 0, 0x90: 0, 0x91: 0, 0x92: 0, 0x95: 8, 0x97: 0, 0x98: 0,
}

func wrapEOF(err error, br *countingReader) error {
	if br.n > MaxPickleBytes {
		return errTooLarge
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("a pickle cut short at byte %d", br.n)
	}
	return err
}

type countingReader struct {
	r   io.Reader
	n   int64
	buf [8]byte
}

func (c *countingReader) byte() (byte, error) {
	if _, err := io.ReadFull(c.r, c.buf[:1]); err != nil {
		return 0, err
	}
	c.n++
	return c.buf[0], nil
}

func (c *countingReader) line() (string, error) {
	var b []byte
	for {
		ch, err := c.byte()
		if err != nil {
			return "", err
		}
		if ch == '\n' {
			return string(b), nil
		}
		if len(b) > 1<<16 {
			return "", errors.New("a line longer than 64 KiB")
		}
		b = append(b, ch)
	}
}

// counted reads a w-byte little-endian length, then that many bytes; long
// values are skipped, not kept.
func (c *countingReader) counted(w int) (string, error) {
	if _, err := io.ReadFull(c.r, c.buf[:w]); err != nil {
		return "", err
	}
	c.n += int64(w)
	var n uint64
	switch w {
	case 1:
		n = uint64(c.buf[0])
	case 4:
		n = uint64(binary.LittleEndian.Uint32(c.buf[:4]))
	default:
		n = binary.LittleEndian.Uint64(c.buf[:8])
	}
	if n > MaxPickleBytes {
		return "", errTooLarge
	}
	if n > 4096 {
		_, err := c.skip(int64(n))
		return "\x00", err
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(c.r, b); err != nil {
		return "", err
	}
	c.n += int64(n)
	return string(b), nil
}

func (c *countingReader) skip(n int64) (int64, error) {
	m, err := io.CopyN(io.Discard, c.r, n)
	c.n += m
	if err == nil && c.n > MaxPickleBytes {
		return m, errTooLarge
	}
	return m, err
}

func (c *countingReader) index(op byte) (uint64, error) {
	switch op {
	case 'q', 'h':
		b, err := c.byte()
		return uint64(b), err
	case 'r', 'j':
		if _, err := io.ReadFull(c.r, c.buf[:4]); err != nil {
			return 0, err
		}
		c.n += 4
		return uint64(binary.LittleEndian.Uint32(c.buf[:4])), nil
	}
	s, err := c.line()
	if err != nil {
		return 0, err
	}
	var n uint64
	_, err = fmt.Sscanf(s, "%d", &n)
	return n, err
}

// maxKerasConfig bounds a .keras file's config.json, and how much of an
// HDF5 file is searched for its model_config.
const (
	maxKerasConfig = 8 << 20
	maxH5Search    = 64 << 20
)

// scanKeras checks a Keras model. Every Keras file can name Python
// objects to deserialize, so it counts as a file that may run code
// (refused under deny); a Lambda layer, whose function is Python bytecode
// that runs when the model loads, makes it unsafe (refused under scan
// too). The configuration is read as JSON, so escapes do not hide a
// layer's class; a configuration that cannot be read is unsafe.
func scanKeras(ra io.ReaderAt, size int64, isZip bool) Result {
	res := Result{Pickle: true}
	if isZip {
		cfg, err := kerasZipConfig(ra, size)
		if err != nil {
			res.Unsafe = []string{"unreadable: " + err.Error()}
			return res
		}
		if cfg != nil && hasLambda(cfg) {
			return lambdaResult()
		}
		return res
	}
	// HDF5 (.h5): model_config is a JSON string attribute of the root group,
	// written near the start; weights-only files have none.
	n := min(size, maxH5Search)
	b := make([]byte, n)
	k, _ := ra.ReadAt(b, 0)
	b = b[:k]
	found := false
	for i := 0; ; {
		j := bytes.Index(b[i:], []byte(`{"class_name"`))
		if j < 0 {
			break
		}
		i += j
		var v any
		dec := json.NewDecoder(bytes.NewReader(b[i:]))
		if dec.Decode(&v) == nil {
			found = true
			if hasLambda(v) {
				return lambdaResult()
			}
			i += int(dec.InputOffset())
			continue
		}
		i++
	}
	if !found && bytes.Contains(b, []byte("model_config")) {
		res.Unsafe = []string{"unreadable: an HDF5 model_config that is not JSON"}
	}
	return res
}

func lambdaResult() Result {
	return Result{Pickle: true, Imports: []string{"a Keras Lambda layer"}, Unsafe: []string{"a Keras Lambda layer (Python code)"}}
}

// kerasZipConfig reads the config.json of a .keras archive (nil when it
// has none).
func kerasZipConfig(ra io.ReaderAt, size int64) (any, error) {
	zr, err := zip.NewReader(ra, size)
	if err != nil {
		return nil, errors.New("not a zip archive")
	}
	var cfg any
	seen := false
	for _, f := range zr.File {
		if f.Name != "config.json" {
			continue
		}
		if seen {
			return nil, errors.New("two config.json files")
		}
		seen = true
		if f.UncompressedSize64 > maxKerasConfig {
			return nil, fmt.Errorf("config.json larger than %d MiB", maxKerasConfig>>20)
		}
		rc, err := f.Open()
		if err != nil {
			return nil, errors.New("config.json")
		}
		b, err := io.ReadAll(io.LimitReader(rc, maxKerasConfig+1))
		_ = rc.Close()
		if err != nil || len(b) > maxKerasConfig {
			return nil, errors.New("config.json")
		}
		if err := json.Unmarshal(b, &cfg); err != nil {
			return nil, errors.New("config.json is not JSON")
		}
	}
	return cfg, nil
}

// hasLambda reports a Lambda layer anywhere in a Keras configuration.
func hasLambda(v any) bool {
	switch x := v.(type) {
	case map[string]any:
		if c, _ := x["class_name"].(string); c == "Lambda" {
			return true
		}
		for _, e := range x {
			if hasLambda(e) {
				return true
			}
		}
	case []any:
		for _, e := range x {
			if hasLambda(e) {
				return true
			}
		}
	}
	return false
}
