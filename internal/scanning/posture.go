package scanning

import (
	"context"
	"fmt"
	"time"
)

// WaiverExpiryWindow is how far ahead FindingPosture looks for waivers
// about to expire.
const WaiverExpiryWindow = 14 * 24 * time.Hour

// FindingPosture counts the findings of the Security posture page.
type FindingPosture struct {
	// Critical and High are open (open or assigned) findings.
	Critical int `json:"critical"`
	High     int `json:"high"`
	// CriticalInUse and HighInUse are those whose version was downloaded
	// within InUseDays, as the fix plan's "in use".
	CriticalInUse int `json:"critical_in_use"`
	HighInUse     int `json:"high_in_use"`
	InUseDays     int `json:"in_use_days"`
	// Waived are findings under a waiver; WaiversExpiring end within
	// WaiverExpiryDays, after which the findings count as open again.
	Waived           int `json:"waived"`
	WaiversExpiring  int `json:"waivers_expiring"`
	WaiverExpiryDays int `json:"waiver_expiry_days"`
	// Quarantined are versions blocked from download, by a vulnerability
	// or a license policy.
	Quarantined int `json:"quarantined"`
}

// FindingPosture counts the findings and quarantined versions of the
// allowed repositories (nil = all, empty = none).
func (s *Service) FindingPosture(ctx context.Context, repoIDs []string) (*FindingPosture, error) {
	now := s.now()
	out := &FindingPosture{
		InUseDays:        int(s.opts.InUseWindow / (24 * time.Hour)),
		WaiverExpiryDays: int(WaiverExpiryWindow / (24 * time.Hour)),
	}
	if repoIDs != nil && len(repoIDs) == 0 {
		return out, nil
	}
	var b builder
	inUseAfter, expiresBefore := b.arg(now.Add(-s.opts.InUseWindow)), b.arg(now.Add(WaiverExpiryWindow))
	scope := ""
	if repoIDs != nil {
		scope = " WHERE c.repo_id = ANY(" + b.arg(repoIDs) + "::uuid[])"
	}
	const open = "f.status IN ('open', 'assigned')"
	inUse := "cd.last_downloaded_at >= " + inUseAfter
	err := s.store.pool.QueryRow(ctx, `SELECT
		count(*) FILTER (WHERE `+open+` AND f.severity = 'critical'),
		count(*) FILTER (WHERE `+open+` AND f.severity = 'high'),
		count(*) FILTER (WHERE `+open+` AND f.severity = 'critical' AND `+inUse+`),
		count(*) FILTER (WHERE `+open+` AND f.severity = 'high' AND `+inUse+`),
		count(*) FILTER (WHERE f.status = 'waived'),
		count(*) FILTER (WHERE f.status = 'waived' AND f.waiver_until <= `+expiresBefore+`)
		FROM findings f JOIN components c ON c.id = f.component_id
		LEFT JOIN component_downloads cd ON cd.component_id = c.id`+scope, b.args...).
		Scan(&out.Critical, &out.High, &out.CriticalInUse, &out.HighInUse, &out.Waived, &out.WaiversExpiring)
	if err != nil {
		return nil, fmt.Errorf("finding posture: %w", err)
	}
	var q builder
	cond := ""
	if repoIDs != nil {
		cond = " AND repo_id = ANY(" + q.arg(repoIDs) + "::uuid[])"
	}
	if err := s.store.pool.QueryRow(ctx, `SELECT count(*) FROM components WHERE quarantined`+cond, q.args...).Scan(&out.Quarantined); err != nil {
		return nil, fmt.Errorf("quarantined versions: %w", err)
	}
	return out, nil
}
