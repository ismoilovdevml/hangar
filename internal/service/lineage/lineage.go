// Package lineage relates Hugging Face models through their model cards:
// the models a version derives from (base_model, with its relation:
// fine-tune, quantization, adapter, merge) and the models in Hangar that
// derive from it.
package lineage

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// maxDerivatives bounds the derived models listed.
const maxDerivatives = 200

// Model is a model as Hangar holds it: its newest version in a repository.
type Model struct {
	ComponentID string    `json:"component_id"`
	Repository  string    `json:"repository"`
	Namespace   string    `json:"namespace,omitempty"`
	Name        string    `json:"name"`
	Version     string    `json:"version"`
	CreatedAt   time.Time `json:"created_at"`
}

// Base is a model the version derives from, with the copies Hangar holds.
type Base struct {
	core.ModelBase
	Models []Model `json:"models"`
}

// Derivative is a model in Hangar whose card names the version's model as
// its base.
type Derivative struct {
	Model
	Relation string `json:"relation,omitempty"`
}

// Lineage of a model version.
type Lineage struct {
	Bases       []Base       `json:"bases"`
	Derivatives []Derivative `json:"derivatives"`
	// More: there were more derivatives than listed.
	More bool `json:"more,omitempty"`
}

// Service reads lineage from the database.
type Service struct{ pool *pgxpool.Pool }

// New returns the service.
func New(pool *pgxpool.Pool) *Service { return &Service{pool: pool} }

// Lineage relates c (a version of a huggingface repository) to the models
// in the repositories of repoIDs (those the caller may read).
func (s *Service) Lineage(ctx context.Context, c *core.Component, repoIDs []string) (*Lineage, error) {
	out := &Lineage{Bases: []Base{}, Derivatives: []Derivative{}}
	for _, b := range core.ModelBases(c.Attributes) {
		ns, name := splitID(b.Name)
		models, err := s.models(ctx, `c.namespace = $2 AND c.name = $3`, repoIDs, ns, name)
		if err != nil {
			return nil, err
		}
		out.Bases = append(out.Bases, Base{ModelBase: b, Models: models})
	}
	id := c.Name
	if c.Namespace != "" {
		id = c.Namespace + "/" + c.Name
	}
	rows, err := s.pool.Query(ctx, `
SELECT DISTINCT ON (c.repo_id, c.namespace, c.name) c.id, r.name, c.namespace, c.name, c.version, c.created_at, t.tag
FROM components c
JOIN repositories r ON r.id = c.repo_id AND r.format = 'huggingface'
CROSS JOIN LATERAL jsonb_array_elements_text(CASE WHEN jsonb_typeof(c.attributes->'tags') = 'array' THEN c.attributes->'tags' ELSE '[]' END) AS t(tag)
WHERE c.repo_id = ANY($1::uuid[])
  AND (t.tag = 'base_model:' || $2 OR t.tag LIKE 'base_model:%:' || $3)
  AND NOT (c.namespace = $4 AND c.name = $5)
ORDER BY c.repo_id, c.namespace, c.name, c.created_at DESC, length(t.tag) DESC
LIMIT $6`, repoIDs, id, likeEscape(id), c.Namespace, c.Name, maxDerivatives+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var d Derivative
		var tag string
		if err := rows.Scan(&d.ComponentID, &d.Repository, &d.Namespace, &d.Name, &d.Version, &d.CreatedAt, &tag); err != nil {
			return nil, err
		}
		if rel, _, ok := strings.Cut(strings.TrimPrefix(tag, "base_model:"), ":"); ok && strings.HasSuffix(tag, ":"+id) {
			d.Relation = rel
		}
		if len(out.Derivatives) == maxDerivatives {
			out.More = true
			break
		}
		out.Derivatives = append(out.Derivatives, d)
	}
	return out, rows.Err()
}

// models are the newest versions of a model in each readable repository.
func (s *Service) models(ctx context.Context, where string, repoIDs []string, args ...any) ([]Model, error) {
	rows, err := s.pool.Query(ctx, `
SELECT DISTINCT ON (c.repo_id) c.id, r.name, c.namespace, c.name, c.version, c.created_at
FROM components c JOIN repositories r ON r.id = c.repo_id AND r.format = 'huggingface'
WHERE c.repo_id = ANY($1::uuid[]) AND `+where+`
ORDER BY c.repo_id, c.created_at DESC`, append([]any{repoIDs}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Model{}
	for rows.Next() {
		var m Model
		if err := rows.Scan(&m.ComponentID, &m.Repository, &m.Namespace, &m.Name, &m.Version, &m.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// splitID splits org/name; a name alone has no namespace.
func splitID(id string) (string, string) {
	if ns, name, ok := strings.Cut(id, "/"); ok {
		return ns, name
	}
	return "", id
}

// likeEscape escapes LIKE's wildcards.
func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}
