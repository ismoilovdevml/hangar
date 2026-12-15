package huggingface

import (
	"bytes"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// maxCardHeader bounds the YAML header of a model card that is read, and
// maxCardFile the README.md read for it.
const (
	maxCardHeader = 64 << 10
	maxCardFile   = 1 << 20
)

// cardOf is what a README.md's model card says, as a revision.
func cardOf(readme []byte) revisionInfo {
	var i revisionInfo
	if c, ok := readCard(readme); ok {
		c.apply(&i)
	}
	return i
}

// modelCard is the YAML header of a README.md as the Hub reads it.
type modelCard struct {
	Tags              any    `yaml:"tags"`
	PipelineTag       string `yaml:"pipeline_tag"`
	LibraryName       string `yaml:"library_name"`
	License           any    `yaml:"license"`
	BaseModel         any    `yaml:"base_model"`
	BaseModelRelation string `yaml:"base_model_relation"`
	Datasets          any    `yaml:"datasets"`
}

// readCard reads a README.md's YAML header (between --- lines); ok is
// false when it has none or it does not parse.
func readCard(readme []byte) (modelCard, bool) {
	var c modelCard
	readme = bytes.TrimPrefix(readme, []byte("\xef\xbb\xbf"))
	rest, ok := bytes.CutPrefix(bytes.ReplaceAll(readme, []byte("\r\n"), []byte("\n")), []byte("---\n"))
	if !ok {
		return c, false
	}
	header, _, ok := bytes.Cut(rest, []byte("\n---"))
	if !ok || len(header) > maxCardHeader {
		return c, false
	}
	if yaml.Unmarshal(header, &c) != nil {
		return modelCard{}, false
	}
	return c, true
}

// strs reads a YAML string or list of strings.
func strs(v any) []string {
	switch v := v.(type) {
	case string:
		if s := strings.TrimSpace(v); s != "" {
			return []string{s}
		}
	case []any:
		var out []string
		for _, x := range v {
			if s, ok := x.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	}
	return nil
}

// apply sets what the Hub derives from a model card on a revision: its
// task, library and license, and tags that record its base models and
// datasets as the Hub writes them (base_model:<relation>:<id>,
// dataset:<id>), for lineage and the ML-BOM.
func (c modelCard) apply(i *revisionInfo) {
	i.PipelineTag = c.PipelineTag
	i.LibraryName = c.LibraryName
	i.CardData.License = c.License
	var tags []string
	seen := map[string]bool{}
	add := func(t string) {
		if t != "" && !seen[t] && len(tags) < maxTags {
			seen[t] = true
			tags = append(tags, t)
		}
	}
	// Lineage and license first: a card with many tags of its own (one per
	// language) must not push them past maxTags.
	var bases []core.ModelBase
	for _, b := range strs(c.BaseModel) {
		bases = append(bases, core.ModelBase{Name: b, Relation: strings.TrimSpace(c.BaseModelRelation)})
	}
	for _, t := range core.ModelBaseTags(bases) {
		add(t)
	}
	for _, d := range strs(c.Datasets) {
		add("dataset:" + d)
	}
	for _, l := range strs(c.License) {
		add("license:" + l)
	}
	for _, t := range strs(c.Tags) {
		add(t)
	}
	i.Tags = tags
}
