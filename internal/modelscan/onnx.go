package modelscan

import (
	"errors"
	"fmt"
	"io"
	"strings"
)

// Limits of an ONNX walk. Subgraphs (If, Loop, Scan) nest; a model has
// some thousands of nodes.
const (
	maxONNXDepth  = 32
	maxONNXFields = 1 << 24
	maxONNXString = 1 << 16
)

// onnxMsg names the ONNX messages the walk enters (onnx/onnx.proto).
type onnxMsg int

const (
	onnxModel onnxMsg = iota
	onnxGraph
	onnxNode
	onnxAttribute
	onnxTensor
	onnxSparse
	onnxFunction
	onnxTraining
	onnxEntry // StringStringEntryProto of TensorProto.external_data
)

// onnxFields are, per message, the fields that hold a message the walk
// enters: those that lead to a tensor's external_data.
var onnxFields = map[onnxMsg]map[uint64]onnxMsg{
	onnxModel:     {7: onnxGraph, 20: onnxTraining, 25: onnxFunction},
	onnxGraph:     {1: onnxNode, 5: onnxTensor, 15: onnxSparse},
	onnxNode:      {5: onnxAttribute},
	onnxAttribute: {5: onnxTensor, 6: onnxGraph, 10: onnxTensor, 11: onnxGraph, 22: onnxSparse, 23: onnxSparse},
	onnxTensor:    {13: onnxEntry},
	onnxSparse:    {1: onnxTensor, 2: onnxTensor},
	onnxFunction:  {7: onnxNode, 11: onnxAttribute},
	onnxTraining:  {1: onnxGraph, 2: onnxGraph},
}

// scanONNX checks where an ONNX model's tensors keep their data. A tensor
// stored outside the model names a file by a path relative to the model;
// one that is absolute or climbs out with ".." makes loading read (and
// onnx.save_model write) a file elsewhere on the machine (CVE-2022-25882,
// CVE-2024-27318). Tensor data is skipped, not read. A file the walk
// cannot read to its end (cut short, a field past its message, a wire type
// ONNX does not use) is refused: a check that gives up must not pass it.
func scanONNX(ra io.ReaderAt, size int64) Result {
	w := &onnxWalk{p: newPager(ra, size)}
	switch err := w.message(size, onnxModel, 0); {
	case errors.Is(err, errTooBig):
		w.hazards = append(w.hazards, "is an ONNX model too large to check")
	case err != nil:
		w.hazards = append(w.hazards, "is an ONNX model that cannot be read")
	}
	return hazards(w.hazards...)
}

type onnxWalk struct {
	p       *pager
	fields  int
	hazards []string
}

// message walks the fields of a message of kind m that ends at end.
func (w *onnxWalk) message(end int64, m onnxMsg, depth int) error {
	if depth > maxONNXDepth {
		return errTooBig
	}
	var key, value string
	for !w.p.at(end) {
		if w.fields++; w.fields > maxONNXFields {
			return errTooBig
		}
		tag, err := w.varint()
		if err != nil {
			return err
		}
		num, wire := tag>>3, tag&7
		switch wire {
		case 0:
			if _, err := w.varint(); err != nil {
				return err
			}
		case 1:
			err = w.p.skip(8)
		case 5:
			err = w.p.skip(4)
		case 2:
			err = w.field(end, m, num, depth, &key, &value)
		default:
			return errTruncated // groups: not in ONNX
		}
		if err != nil {
			return err
		}
		if w.p.off > end {
			return errTruncated // a field runs past its message
		}
	}
	if m == onnxEntry && key == "location" && escapes(value) && len(w.hazards) < 5 {
		w.hazards = append(w.hazards, fmt.Sprintf("reads %q outside its folder (ONNX external data)", clip(value, 120)))
	}
	return nil
}

// field walks a length-delimited field: enters the messages that lead to
// external data, keeps an entry's key and value, skips the rest.
func (w *onnxWalk) field(end int64, m onnxMsg, num uint64, depth int, key, value *string) error {
	n, err := w.varint()
	if err != nil {
		return err
	}
	if w.p.off > end || n > uint64(end-w.p.off) { //nolint:gosec // off <= end here
		return errTruncated
	}
	if m == onnxEntry && (num == 1 || num == 2) {
		if n > maxONNXString {
			return errTooBig // a location too long to check is not passed
		}
		b, err := w.p.read(int(n))
		if err != nil {
			return err
		}
		if num == 1 {
			*key = string(b)
		} else {
			*value = string(b)
		}
		return nil
	}
	if next, ok := onnxFields[m][num]; ok {
		return w.message(w.p.off+int64(n), next, depth+1) //nolint:gosec // n <= end-off
	}
	return w.p.skip(n)
}

func (w *onnxWalk) varint() (uint64, error) {
	var x uint64
	for shift := uint(0); shift < 64; shift += 7 {
		b, err := w.p.read(1)
		if err != nil {
			return 0, err
		}
		x |= uint64(b[0]&0x7f) << shift
		if b[0] < 0x80 {
			return x, nil
		}
	}
	return 0, errTruncated
}

// escapes reports whether an external data location leaves the model's
// folder: an absolute path, a drive, or a ".." step.
func escapes(loc string) bool {
	l := strings.ReplaceAll(loc, `\`, "/")
	if strings.HasPrefix(l, "/") || (len(l) > 1 && l[1] == ':') {
		return true
	}
	for _, seg := range strings.Split(l, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
