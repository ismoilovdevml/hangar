package huggingface

import (
	"fmt"
	"slices"
	"testing"
)

// A card with more tags of its own than are kept (one per language) still
// records its base model and license, which lineage and policies read.
func TestCardKeepsLineageTags(t *testing.T) {
	langs := make([]any, 60)
	for i := range langs {
		langs[i] = fmt.Sprintf("lang-%02d", i)
	}
	var info revisionInfo
	modelCard{Tags: langs, BaseModel: "Qwen/Qwen2.5-7B", BaseModelRelation: "finetune", License: "apache-2.0", Datasets: "acme/reviews"}.apply(&info)
	for _, want := range []string{"base_model:finetune:Qwen/Qwen2.5-7B", "license:apache-2.0", "dataset:acme/reviews"} {
		if !slices.Contains(info.Tags, want) {
			t.Errorf("tags lack %s: %v", want, info.Tags)
		}
	}
	if len(info.Tags) != maxTags {
		t.Errorf("%d tags kept, want %d", len(info.Tags), maxTags)
	}
}
