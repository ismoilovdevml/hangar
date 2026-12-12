package modelscan

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"
)

// pbVarint and pbBytes encode protobuf fields.
func pbVarint(x uint64) []byte { return binary.AppendUvarint(nil, x) }

func pbBytes(num uint64, b ...[]byte) []byte {
	body := bytes.Join(b, nil)
	out := pbVarint(num<<3 | 2)
	out = append(out, pbVarint(uint64(len(body)))...)
	return append(out, body...)
}

func pbStr(num uint64, s string) []byte { return pbBytes(num, []byte(s)) }

// extTensor is a TensorProto named name whose data is at location.
func extTensor(name, location string) []byte {
	return bytes.Join([][]byte{
		pbStr(8, name),
		pbBytes(13, pbStr(1, "location"), pbStr(2, location)),
		pbBytes(13, pbStr(1, "offset"), pbStr(2, "0")),
		append(pbVarint(14<<3), 1), // data_location (varint) EXTERNAL
	}, nil)
}

// irVersion is ModelProto field 1 (varint) = 8.
var irVersion = []byte{0x08, 8}

// onnxModelBytes is a ModelProto: ir_version, then the graph.
func onnxModelBytes(graph ...[]byte) []byte {
	return append(irVersion, pbBytes(7, graph...)...)
}

func TestONNX(t *testing.T) {
	weights := make([]byte, 3<<20) // tensor data the walk skips (more than a page)
	safe := onnxModelBytes(
		pbBytes(5, pbStr(8, "embedded"), pbBytes(9, weights)), // raw_data
		pbBytes(5, extTensor("w", "model.onnx_data")),
		pbBytes(5, extTensor("w2", "weights/part-1.bin")),
	)
	if r := scan("model.onnx", safe); len(r.Hazards) != 0 || r.Refusal(Scan) != "" {
		t.Fatalf("safe model: %+v", r)
	}
	evil := onnxModelBytes(pbBytes(5, extTensor("w", "../../../etc/passwd")))
	r := scan("model.onnx", evil)
	if len(r.Hazards) != 1 || !strings.Contains(r.Refusal(Scan), `reads "../../../etc/passwd" outside its folder`) || r.Refusal(Deny) == "" || r.Refusal(Allow) != "" {
		t.Fatalf("traversal: %+v %q", r, r.Refusal(Scan))
	}
	// An absolute path in a subgraph: an If node's then_branch attribute.
	sub := pbBytes(5, extTensor("s", "/root/.ssh/id_rsa"))
	node := pbBytes(1, pbStr(4, "If"), pbBytes(5, pbStr(1, "then_branch"), pbBytes(6, sub)))
	if r := scan("decoder.ONNX", onnxModelBytes(node)); len(r.Hazards) != 1 || !strings.Contains(r.Hazards[0], "/root/.ssh/id_rsa") {
		t.Fatalf("subgraph: %+v", r)
	}
	// Windows paths and functions.
	fn := pbBytes(25, pbBytes(7, pbStr(4, "Constant"), pbBytes(5, pbBytes(5, extTensor("c", `C:\Windows\win.ini`)))))
	if r := scan("m.onnx", append(append([]byte{}, irVersion...), fn...)); len(r.Hazards) != 1 {
		t.Fatalf("function: %+v", r)
	}
	// A file the walk cannot read is refused, not passed.
	if r := scan("m.onnx", evil[:len(evil)-4]); len(r.Hazards) != 1 || !strings.Contains(r.Hazards[0], "cannot be read") {
		t.Fatalf("truncated: %+v", r)
	}
	// A message whose field runs past it.
	inner := pbBytes(5, extTensor("w", "x.bin"))
	bad := append(append([]byte{}, irVersion...), pbVarint(7<<3|2)...)
	bad = append(bad, pbVarint(uint64(len(inner)-3))...)
	bad = append(bad, inner...)
	if r := scan("m.onnx", bad); len(r.Hazards) != 1 {
		t.Fatalf("a field past its message: %+v", r)
	}
	// A location too long to check.
	if r := scan("m.onnx", onnxModelBytes(pbBytes(5, extTensor("w", strings.Repeat("a/", 40000)+"../x")))); len(r.Hazards) != 1 {
		t.Fatalf("long location: %+v", r)
	}
}

// byteOrder encodes both ways (binary.LittleEndian, binary.BigEndian).
type byteOrder interface {
	binary.ByteOrder
	binary.AppendByteOrder
}

// ggufFile builds a version 3 GGUF file with the metadata kv.
func ggufFile(bo byteOrder, kv ...[]byte) []byte {
	b := []byte("GGUF")
	b = bo.AppendUint32(b, 3)
	b = bo.AppendUint64(b, 0)
	b = bo.AppendUint64(b, uint64(len(kv)))
	for _, x := range kv {
		b = append(b, x...)
	}
	return append(b, make([]byte, 64)...) // tensor data
}

func ggufStr(bo byteOrder, s string) []byte {
	return append(bo.AppendUint64(nil, uint64(len(s))), s...)
}

func ggufKV(bo byteOrder, key string, t uint32, v []byte) []byte {
	b := ggufStr(bo, key)
	b = bo.AppendUint32(b, t)
	return append(b, v...)
}

func ggufModel(bo byteOrder, template string) []byte {
	tokens := bo.AppendUint32(nil, ggufString)
	tokens = bo.AppendUint64(tokens, 3)
	for _, s := range []string{"<s>", "</s>", "hello"} {
		tokens = append(tokens, ggufStr(bo, s)...)
	}
	scores := bo.AppendUint32(nil, 6)
	scores = bo.AppendUint64(scores, 3)
	scores = append(scores, make([]byte, 12)...)
	return ggufFile(bo,
		ggufKV(bo, "general.name", ggufString, ggufStr(bo, "tiny")),
		ggufKV(bo, "general.alignment", 4, bo.AppendUint32(nil, 32)),
		ggufKV(bo, "tokenizer.ggml.tokens", ggufArray, tokens),
		ggufKV(bo, "tokenizer.ggml.scores", ggufArray, scores),
		ggufKV(bo, "tokenizer.chat_template", ggufString, ggufStr(bo, template)),
	)
}

const chatML = "{% for message in messages %}{{'<|im_start|>' + message['role'] + '\\n' + message['content'] + '<|im_end|>' + '\\n'}}{% endfor %}{% if add_generation_prompt %}{{ '<|im_start|>assistant\\n' }}{% endif %}"

func TestGGUF(t *testing.T) {
	le := binary.LittleEndian
	if r := scan("qwen.Q4_K_M.gguf", ggufModel(le, chatML)); len(r.Hazards) != 0 || r.Refusal(Deny) != "" {
		t.Fatalf("chatml: %+v", r)
	}
	evil := "{% for m in messages %}{{ m['content'] }}{% endfor %}{{ cycler.__init__.__globals__.os.popen('id').read() }}"
	r := scan("evil.gguf", ggufModel(le, evil))
	if len(r.Hazards) != 1 || !strings.Contains(r.Refusal(Scan), "reaches Python internals") {
		t.Fatalf("evil template: %+v", r)
	}
	// The underscores spelled as escapes, in a big-endian file.
	esc := `{{ ''['\x5f\x5fclass\x5f\x5f'] }}`
	if r := scan("be.gguf", ggufModel(binary.BigEndian, esc)); len(r.Hazards) != 1 {
		t.Fatalf("escaped, big-endian: %+v", r)
	}
	// Dunders outside the template's tags are text, not code.
	if r := scan("t.gguf", ggufModel(le, "say __init__ {{ message }}")); len(r.Hazards) != 0 {
		t.Fatalf("text: %+v", r)
	}
	// A named template.
	named := ggufFile(le, ggufKV(le, "tokenizer.chat_template.tool_use", ggufString, ggufStr(le, "{{ self.__dict__ }}")))
	if r := scan("n.gguf", named); len(r.Hazards) != 1 {
		t.Fatalf("named template: %+v", r)
	}
	full := ggufModel(le, evil)
	if r := scan("cut.gguf", full[:40]); len(r.Hazards) != 0 {
		t.Fatalf("truncated: %+v", r)
	}
	if r := scan("model.gguf", []byte("not a gguf file at all")); len(r.Hazards) != 0 {
		t.Fatalf("not gguf: %+v", r)
	}
}

// The ways a template assembles a dunder, each refused.
func TestChatTemplateBypasses(t *testing.T) {
	for name, tpl := range map[string]string{
		"brace in a string ends the tag early": `{{ '}}' ~ cycler.__init__.__globals__ }}`,
		"concatenated underscores":             `{{ ''['_' ~ '_class_' ~ '_'] }}`,
		"attr filter":                          `{{ x|attr(name) }}`,
		"format filter":                        `{{ '%c'|format(95) }}`,
		"chr":                                  `{{ chr(95) }}`,
		"joined parts":                         `{{ ['_','_']|join }}`,
		"reversed":                             `{{ '__ssalc__'|reverse }}`,
		"replaced":                             `{{ 'xxclassxx'|replace('x', '_') }}`,
		"hex escape":                           `{{ '\x5f\x5fclass\x5f\x5f' }}`,
		"long unicode escape":                  `{{ '\U0000005f' }}`,
		"named escape":                         `{{ '\N{LOW LINE}' }}`,
		"octal escape":                         `{{ '\137' }}`,
		"lipsum":                               `{{ lipsum }}`,
		"joiner":                               `{% set j = joiner() %}`,
		"self":                                 `{{ self }}`,
		"open tag":                             `{{ messages`,
		"open string":                          `{{ 'abc }}`,
		"open comment":                         `{# note`,
	} {
		if h := templateHazard(tpl); h == "" {
			t.Errorf("%s: %s passes", name, tpl)
		}
	}
	// What real templates do passes: namespace, strftime_now, raise_exception,
	// \n in strings, braces in output text, comments.
	ok := `{%- set ns = namespace(found=false) -%}{# a note #}{{- bos_token }}{% for m in messages %}` +
		`{{ '<|start_header_id|>' + m['role'] + '<|end_header_id|>\n\n' + m['content'] | trim + '<|eot_id|>' }}` +
		`{% if m['role'] == 'system' %}{{ raise_exception('no') }}{% endif %}{% endfor %}{{ strftime_now('%d %b %Y') }} text {braces}`
	if h := templateHazard(ok); h != "" {
		t.Errorf("a real-looking template: %s", h)
	}
}

func TestChatTemplateFiles(t *testing.T) {
	if r := scan("chat_template.jinja", []byte(chatML)); len(r.Hazards) != 0 {
		t.Fatalf("jinja: %+v", r)
	}
	if r := scan("chat_template.jinja", []byte("{%- set x = lipsum.__globals__ -%}")); len(r.Hazards) != 1 {
		t.Fatalf("evil jinja: %+v", r)
	}
	one := `{"model_max_length": 32768, "chat_template": "{{ request.application.__globals__ }}"}`
	if r := scan("org/model/tokenizer_config.json", []byte(one)); len(r.Hazards) != 1 {
		t.Fatalf("tokenizer_config: %+v", r)
	}
	list := `{"chat_template": [{"name": "default", "template": "{{ messages }}"}, {"name": "tool_use", "template": "{{ x.__class__ }}"}]}`
	if r := scan("tokenizer_config.json", []byte(list)); len(r.Hazards) != 1 {
		t.Fatalf("named list: %+v", r)
	}
	if r := scan("tokenizer_config.json", []byte(`{"chat_template": "`+strings.ReplaceAll(chatML, `"`, `\"`)+`"}`)); len(r.Hazards) != 0 {
		t.Fatalf("chatml config: %+v", r)
	}
	if r := scan("config.json", []byte(one)); len(r.Hazards) != 0 {
		t.Fatalf("config.json is not a tokenizer config: %+v", r)
	}
	if r := scan("chat_template.json", []byte(`{"chat_template": "{{ x.__class__ }}"}`)); len(r.Hazards) != 1 {
		t.Fatalf("chat_template.json: %+v", r)
	}
	if r := scan("tokenizer_config.json", []byte(`{"chat_template": "{{ x }}", `)); len(r.Hazards) != 1 {
		t.Fatalf("unreadable tokenizer_config.json passes: %+v", r)
	}
	if r := scan("tokenizer_config.json", []byte(`{"model_max_length": 10}`)); len(r.Hazards) != 0 {
		t.Fatalf("no template: %+v", r)
	}
}
