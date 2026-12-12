package modelscan

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// maxTemplate bounds a chat template that is checked; a real one is a few
// kilobytes.
const maxTemplate = 1 << 20

// maxTokenizerConfig bounds a tokenizer_config.json read for its
// chat_template.
const maxTokenizerConfig = 16 << 20

// A template leaves the Jinja sandbox through Python's object internals
// ("".__class__.__mro__, cycler.__init__.__globals__.os) and needs a
// dunder name for that. It can spell one in a literal, or assemble it at
// render time from parts ('_' ~ '_class_' ~ '_', '%c'|format(95), a
// reversed or replaced string, an escape such as \x5f), and it reaches the
// attribute with "." or "[...]" (Jinja's subscript falls back to the
// attribute) or with |attr. A chat template only formats messages: it
// needs none of the pieces, so the check refuses each of them inside the
// template's tags:
//
//   - "__" anywhere, in a name or a string;
//   - a string that starts or ends with "_" (the parts of an assembled
//     dunder) or holds an escape other than \n, \r, \t, \\, \' and \";
//   - the attr and format filters, and chr;
//   - the globals sandbox escapes start from: cycler, joiner, lipsum, self,
//     config, request.
//
// Text outside the tags is output, not code. A tag left open, or a
// template too large to read, is refused too.

// riskyName are the names inside tags the check refuses.
var riskyName = regexp.MustCompile(`(?:\|\s*(attr|format)\b)|\b(chr|cycler|joiner|lipsum|self|config|request)\b`)

// templateHazard returns why a chat template is unsafe to render, or "".
// Renderers that do not sandbox Jinja (llama-cpp-python before 0.2.72,
// CVE-2024-34359) run what such a template reaches.
func templateHazard(tpl string) string {
	if len(tpl) > maxTemplate {
		return fmt.Sprintf("has a chat template larger than %d bytes", maxTemplate)
	}
	tags, ok := jinjaTags(tpl)
	if !ok {
		return "has a chat template with a tag left open"
	}
	for _, t := range tags {
		if strings.Contains(t.code, "__") {
			return "has a chat template that reaches Python internals (__)"
		}
		if m := riskyName.FindStringSubmatch(t.code); m != nil {
			name := m[1] + m[2]
			return fmt.Sprintf("has a chat template that reaches Python internals (%s)", name)
		}
		for _, s := range t.strings {
			if strings.Contains(s, "__") || strings.HasPrefix(s, "_") || strings.HasSuffix(s, "_") {
				return fmt.Sprintf("has a chat template that assembles a Python name (%q)", clip(s, 40))
			}
		}
		if t.escape != "" {
			return fmt.Sprintf("has a chat template with an escape that can spell a Python name (%s)", t.escape)
		}
	}
	return ""
}

// jinjaTag is the code of one {{ }} or {% %} tag, its string literals
// taken out (the code keeps a placeholder for each).
type jinjaTag struct {
	code    string
	strings []string
	escape  string // the first escape other than \n \r \t \\ \' \"
}

// jinjaTags lexes the tags of a template: string literals are read with
// their escapes, so "}}" in a string does not end a tag; comments are
// skipped. ok is false for a tag or a comment left open.
func jinjaTags(tpl string) (tags []jinjaTag, ok bool) {
	i := 0
	for {
		j := strings.Index(tpl[i:], "{")
		if j < 0 {
			return tags, true
		}
		i += j
		if i+1 >= len(tpl) {
			return tags, true
		}
		var end string
		switch tpl[i+1] {
		case '{':
			end = "}}"
		case '%':
			end = "%}"
		case '#':
			k := strings.Index(tpl[i+2:], "#}")
			if k < 0 {
				return tags, false
			}
			i += 2 + k + 2
			continue
		default:
			i++
			continue
		}
		t, n, ok := lexTag(tpl[i+2:], end)
		if !ok {
			return tags, false
		}
		tags = append(tags, t)
		i += 2 + n
	}
}

// lexTag reads one tag's content up to end, outside string literals, and
// returns it and the bytes read (end included).
func lexTag(s, end string) (jinjaTag, int, bool) {
	var t jinjaTag
	var code strings.Builder
	for i := 0; i < len(s); {
		if strings.HasPrefix(s[i:], end) {
			t.code = code.String()
			return t, i + len(end), true
		}
		c := s[i]
		if c != '\'' && c != '"' {
			code.WriteByte(c)
			i++
			continue
		}
		var lit strings.Builder
		j := i + 1
		for ; j < len(s) && s[j] != c; j++ {
			if s[j] != '\\' || j+1 >= len(s) {
				lit.WriteByte(s[j])
				continue
			}
			j++
			switch s[j] {
			case 'n', 'r', 't', '\\', '\'', '"':
				lit.WriteByte(s[j])
			default:
				if t.escape == "" {
					t.escape = `\` + string(s[j])
				}
				lit.WriteByte(s[j])
			}
		}
		if j >= len(s) {
			return t, 0, false // a string left open
		}
		t.strings = append(t.strings, lit.String())
		code.WriteString(`""`)
		i = j + 1
	}
	return t, 0, false
}

// scanTemplate checks a template file (chat_template.jinja).
func scanTemplate(ra io.ReaderAt, size int64) Result {
	if size > maxTemplate {
		return Result{Hazards: []string{fmt.Sprintf("has a chat template larger than %d bytes", maxTemplate)}}
	}
	b := make([]byte, size)
	n, _ := ra.ReadAt(b, 0)
	return hazards(templateHazard(string(b[:n])))
}

// scanTokenizerConfig checks the chat_template of a tokenizer_config.json
// or a chat_template.json: one template, or a list of named ones. A file
// that cannot be read as JSON is refused: transformers would not load it
// either, and a check that gives up must not pass it.
func scanTokenizerConfig(ra io.ReaderAt, size int64) Result {
	if size > maxTokenizerConfig {
		return Result{Hazards: []string{fmt.Sprintf("is a tokenizer configuration larger than %d bytes", maxTokenizerConfig)}}
	}
	b := make([]byte, size)
	n, _ := ra.ReadAt(b, 0)
	var cfg struct {
		ChatTemplate json.RawMessage `json:"chat_template"`
	}
	if json.Unmarshal(b[:n], &cfg) != nil {
		return Result{Hazards: []string{"is a tokenizer configuration that cannot be read"}}
	}
	if len(cfg.ChatTemplate) == 0 || string(cfg.ChatTemplate) == "null" {
		return Result{}
	}
	var one string
	if json.Unmarshal(cfg.ChatTemplate, &one) == nil {
		return hazards(templateHazard(one))
	}
	var named []struct {
		Template string `json:"template"`
	}
	if json.Unmarshal(cfg.ChatTemplate, &named) != nil {
		return Result{Hazards: []string{"has a chat_template that is neither a template nor a list of them"}}
	}
	for _, t := range named {
		if h := templateHazard(t.Template); h != "" {
			return hazards(h)
		}
	}
	return Result{}
}

func hazards(h ...string) Result {
	var r Result
	for _, s := range h {
		if s != "" {
			r.Hazards = append(r.Hazards, s)
		}
	}
	return r
}
