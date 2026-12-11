package promote

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// PGFindings reads open findings from the findings table: open and
// assigned ones count, waived and fixed ones do not.
type PGFindings struct{ Pool *pgxpool.Pool }

// OpenSeverities implements Findings.
func (f PGFindings) OpenSeverities(ctx context.Context, componentID string) (map[string]int, error) {
	rows, err := f.Pool.Query(ctx, `
		SELECT severity, count(*) FROM findings
		 WHERE component_id = $1 AND status IN ('open', 'assigned')
		 GROUP BY severity`, componentID)
	if err != nil {
		return nil, fmt.Errorf("promote: findings: %w", err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var sev string
		var n int
		if err := rows.Scan(&sev, &n); err != nil {
			return nil, fmt.Errorf("promote: findings: %w", err)
		}
		out[sev] = n
	}
	return out, rows.Err()
}
