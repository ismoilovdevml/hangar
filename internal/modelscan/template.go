package modelscan

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"
)

// maxTemplate bounds a chat template that is checked; a real one is a few
// kilobytes.
const maxTemplate = 1 << 20

// maxTokenizerConfig bounds a tokenizer_config.json read for its
// chat_template.
const maxTokenizerConfig = 16 << 20

// jinjaTag finds the expressions and statements of a Jinja template.
var jinjaTag = regexp.MustCompile(`(?s)\{\{.*?\}\}|\{%.*?%\}`)

// pythonInternal is what a template uses to leave the Jinja sandbox and
// reach Python ("".__class__.__mro__, cycler.__init__.__globals__.os):
// a dunder attribute, or an underscore spelled as an escape so the dunder
// is assembled at render time. A chat template only formats messages and
// needs neither.
var pythonInternal = regexp.MustCompile(`__[A-Za-z][A-Za-z0-9_]*__|\\x5[fF]|\\u005[fF]|\\137`)

// templateHazard returns why a chat template is unsafe to render, or "".
// Renderers that do not sandbox Jinja (llama-cpp-python before 0.2.72,
// CVE-2024-34359) run what such a template reaches.
func templateHazard(tpl string) string {
	if len(tpl) > maxTemplate {
		return fmt.Sprintf("has a chat template larger than %d bytes", maxTemplate)
	}
	for _, tag := range jinjaTag.FindAllString(tpl, -1) {
		if m := pythonInternal.FindString(tag); m != "" {
			return fmt.Sprintf("has a chat template that reaches Python internals (%s)", m)
		}
	}
	return ""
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

// scanTokenizerConfig checks the chat_template of a tokenizer_config.json:
// one template, or a list of named ones.
func scanTokenizerConfig(ra io.ReaderAt, size int64) Result {
	if size > maxTokenizerConfig {
		return Result{Hazards: []string{fmt.Sprintf("is a tokenizer configuration larger than %d bytes", maxTokenizerConfig)}}
	}
	b := make([]byte, size)
	n, _ := ra.ReadAt(b, 0)
	var cfg struct {
		ChatTemplate json.RawMessage `json:"chat_template"`
	}
	if json.Unmarshal(b[:n], &cfg) != nil || len(cfg.ChatTemplate) == 0 {
		return Result{}
	}
	var one string
	if json.Unmarshal(cfg.ChatTemplate, &one) == nil {
		return hazards(templateHazard(one))
	}
	var named []struct {
		Template string `json:"template"`
	}
	if json.Unmarshal(cfg.ChatTemplate, &named) == nil {
		for _, t := range named {
			if h := templateHazard(t.Template); h != "" {
				return hazards(h)
			}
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
