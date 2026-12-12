package lineage_test

import (
	"context"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/service/lineage"
	"github.com/ismoilovdevml/hangar/internal/service/repository/pgtest"
)

func TestLineage(t *testing.T) {
	pool := pgtest.Pool(t)
	ctx := context.Background()
	store := pgtest.AddBlobStore(t, pool, "default", "fs", nil)
	repo := func(name, format string) string {
		var id string
		if err := pool.QueryRow(ctx, `INSERT INTO repositories (name, format, type, blob_store_id) VALUES ($1, $2, 'hosted', $3) RETURNING id`,
			name, format, store).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	hub, private, npm := repo("hf-proxy", "huggingface"), repo("hf-private", "huggingface"), repo("npm-x", "npm")
	add := func(repoID, ns, name, version string, tags ...string) *core.Component {
		attrs := map[string]any{"kind": "model"}
		if len(tags) > 0 {
			var ts []any
			for _, x := range tags {
				ts = append(ts, x)
			}
			attrs["tags"] = ts
		}
		c := &core.Component{RepositoryID: repoID, Namespace: ns, Name: name, Version: version, Attributes: attrs}
		if err := pool.QueryRow(ctx, `INSERT INTO components (repo_id, namespace, name, version, attributes) VALUES ($1, $2, $3, $4, $5) RETURNING id`,
			repoID, ns, name, version, attrs).Scan(&c.ID); err != nil {
			t.Fatal(err)
		}
		return c
	}
	add(hub, "meta-llama", "Llama-3.1-8B", "aaa")
	add(hub, "meta-llama", "Llama-3.1-8B", "bbb") // newer
	ft := add(hub, "acme", "llama-ft", "c1", "base_model:meta-llama/Llama-3.1-8B", "base_model:finetune:meta-llama/Llama-3.1-8B", "chat")
	add(hub, "acme", "llama-ft", "c2", "base_model:meta-llama/Llama-3.1-8B", "base_model:finetune:meta-llama/Llama-3.1-8B")
	add(hub, "acme", "llama-gguf", "g1", "base_model:quantized:meta-llama/Llama-3.1-8B")
	add(hub, "acme", "llama_8b_like", "x1", "base_model:meta-llama/Llama-3%1-8B") // LIKE wildcards are escaped
	add(private, "secret", "llama-ft2", "s1", "base_model:adapter:meta-llama/Llama-3.1-8B")
	add(npm, "", "llama-ft", "1.0.0", "base_model:meta-llama/Llama-3.1-8B")
	base := &core.Component{Namespace: "meta-llama", Name: "Llama-3.1-8B", Version: "bbb", Attributes: map[string]any{}}

	svc := lineage.New(pool)
	got, err := svc.Lineage(ctx, base, []string{hub, npm})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Bases) != 0 || len(got.Derivatives) != 2 {
		t.Fatalf("lineage = %+v", got)
	}
	rel := map[string]string{}
	for _, d := range got.Derivatives {
		rel[d.Name+"@"+d.Version] = d.Relation
	}
	if rel["llama-ft@c2"] != "finetune" || rel["llama-gguf@g1"] != "quantized" {
		t.Errorf("derivatives = %v", rel)
	}
	got, _ = svc.Lineage(ctx, base, []string{hub, private})
	if len(got.Derivatives) != 3 {
		t.Errorf("with the private repository: %+v", got.Derivatives)
	}

	got, err = svc.Lineage(ctx, ft, []string{hub})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Bases) != 1 || got.Bases[0].Name != "meta-llama/Llama-3.1-8B" || got.Bases[0].Relation != "finetune" ||
		len(got.Bases[0].Models) != 1 || got.Bases[0].Models[0].Version != "bbb" || got.Bases[0].Models[0].Repository != "hf-proxy" {
		t.Errorf("bases = %+v", got.Bases)
	}
	if len(got.Derivatives) != 0 {
		t.Errorf("derivatives of the fine-tune = %+v", got.Derivatives)
	}
}
