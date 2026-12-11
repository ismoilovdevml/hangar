package modelscan

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"
)

// pickle protocol 2 of OrderedDict() with a tensor rebuilt through GLOBAL,
// as torch.save writes for a state dict (trimmed).
var tensorPickle = []byte("\x80\x02ccollections\nOrderedDict\nq\x00)Rq\x01X\x06\x00\x00\x00weightq\x02ctorch._utils\n_rebuild_tensor_v2\nq\x03(ctorch\nFloatStorage\nq\x04X\x01\x00\x00\x000q\x05K\x00tq\x06Rq\x07s.")

// os.system("id") through GLOBAL and REDUCE: what a malicious checkpoint does.
var evilPickle = []byte("\x80\x02cos\nsystem\nq\x00X\x02\x00\x00\x00idq\x01\x85q\x02Rq\x03.")

// Protocol 4 names the function through the stack: builtins.eval.
var evilStackPickle = []byte("\x80\x04\x95\x1f\x00\x00\x00\x00\x00\x00\x00\x8c\x08builtins\x94\x8c\x04eval\x94\x93\x94\x8c\x041+1\x94\x85\x94R\x94.")

func scan(name string, b []byte) Result {
	return File(name, bytes.NewReader(b), int64(len(b)))
}

func TestScan(t *testing.T) {
	if r := scan("pytorch_model.bin", tensorPickle); !r.Pickle || len(r.Unsafe) != 0 || r.Refusal(Scan) != "" || r.Refusal(Deny) == "" {
		t.Fatalf("tensor pickle: %+v", r)
	}
	if r := scan("model.pt", evilPickle); len(r.Unsafe) != 1 || r.Unsafe[0] != "os.system" || !strings.Contains(r.Refusal(Scan), "os.system") {
		t.Fatalf("os.system pickle: %+v", r)
	}
	if r := scan("model.pkl", evilStackPickle); len(r.Unsafe) != 1 || r.Unsafe[0] != "builtins.eval" {
		t.Fatalf("STACK_GLOBAL eval: %+v", r)
	}
	// A zip checkpoint (torch.save >= 1.6) is scanned through its data.pkl.
	var zb bytes.Buffer
	zw := zip.NewWriter(&zb)
	f, _ := zw.Create("archive/data.pkl")
	_, _ = f.Write(evilPickle)
	f, _ = zw.Create("archive/data/0")
	_, _ = f.Write(make([]byte, 64))
	_ = zw.Close()
	if r := scan("pytorch_model.bin", zb.Bytes()); !r.Pickle || len(r.Unsafe) != 1 {
		t.Fatalf("zip checkpoint: %+v", r)
	}
	// Files without code, and binaries that are not pickles, are left alone.
	if r := scan("model.safetensors", evilPickle); r.Pickle {
		t.Fatalf("safetensors scanned: %+v", r)
	}
	if r := scan("tokenizer.bin", []byte("GGUF\x03\x00\x00\x00")); r.Pickle || r.Refusal(Deny) != "" {
		t.Fatalf("a .bin that is not a pickle: %+v", r)
	}
	// A truncated or garbled pickle is unsafe in scan mode, not passed.
	if r := scan("model.pkl", evilPickle[:12]); len(r.Unsafe) == 0 {
		t.Fatalf("truncated pickle: %+v", r)
	}
	if r := scan("model.pkl", []byte("\x80\x02\xff\xff")); len(r.Unsafe) == 0 {
		t.Fatalf("unknown opcode: %+v", r)
	}
}

func TestPolicyValid(t *testing.T) {
	for _, p := range []Policy{"", Allow, Scan, Deny} {
		if !p.Valid() {
			t.Errorf("%q invalid", p)
		}
	}
	if Policy("strict").Valid() {
		t.Error("unknown policy valid")
	}
}
