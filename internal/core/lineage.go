package core

import "strings"

// ModelBase is a model another one derives from, as a Hugging Face model
// card records it (base_model, base_model_relation) and the Hub repeats it
// in tags: base_model:<id> and base_model:<relation>:<id>.
type ModelBase struct {
	// Name is the base model's id: org/name, or name alone.
	Name string `json:"name"`
	// Relation is finetune, quantized, adapter or merge; empty when the
	// card does not say.
	Relation string `json:"relation,omitempty"`
}

// ModelBases reads the base models from a version's "tags" attribute,
// one entry per model (with a relation when a tag names one).
func ModelBases(attrs map[string]any) []ModelBase {
	var tags []string
	switch v := attrs["tags"].(type) {
	case []string:
		tags = v
	case []any:
		for _, t := range v {
			if s, ok := t.(string); ok {
				tags = append(tags, s)
			}
		}
	}
	var out []ModelBase
	index := map[string]int{}
	for _, tag := range tags {
		base, ok := strings.CutPrefix(tag, "base_model:")
		if !ok {
			continue
		}
		relation := ""
		if rel, id, ok := strings.Cut(base, ":"); ok {
			relation, base = rel, id
		}
		if base == "" || strings.Count(base, "/") > 1 || strings.ContainsAny(base, " \t:") {
			continue
		}
		if i, ok := index[base]; ok {
			if out[i].Relation == "" {
				out[i].Relation = relation
			}
			continue
		}
		index[base] = len(out)
		out = append(out, ModelBase{Name: base, Relation: relation})
	}
	return out
}

// ModelBaseTags are the tags that record base models, in the Hub's form.
func ModelBaseTags(bases []ModelBase) []string {
	var out []string
	for _, b := range bases {
		out = append(out, "base_model:"+b.Name)
		if b.Relation != "" {
			out = append(out, "base_model:"+b.Relation+":"+b.Name)
		}
	}
	return out
}
