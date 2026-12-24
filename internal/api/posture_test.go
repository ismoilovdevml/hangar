package api

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/api/apitest"
	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/scanning"
	"github.com/ismoilovdevml/hangar/internal/scanning/osv"
	"github.com/ismoilovdevml/hangar/internal/tasks"
)

// noAdvisories is an advisory database that knows nothing (nothing is
// scanned in these tests; findings are seeded).
type noAdvisories struct{}

func (noAdvisories) QueryBatch(_ context.Context, q []osv.Query) ([][]osv.VulnRef, error) {
	return make([][]osv.VulnRef, len(q)), nil
}

func (noAdvisories) Vuln(_ context.Context, id string) (*osv.Vuln, error) {
	return nil, errors.New("no advisory " + id)
}

// TestSecurityPosture drives GET /security/posture against PostgreSQL: the
// repository policies, the findings and their use, the scanner, sign-in,
// the audit forwarder and the backup tasks, for the readable repositories.
func TestSecurityPosture(t *testing.T) {
	pool := apitest.MigratedPool(t)
	s := apitest.Seeder{T: t, Pool: pool}
	f := newFixture(t)
	f.env.AuthZ.Grant("bob", "system:security:read", "repo:npm-*:read")
	f.env.AuthZ.Grant("carol", "repo:*:read")
	f.tokens["carol"] = f.env.Auth.AddToken("carol")
	ctx := context.Background()
	now := time.Now().UTC()

	store := s.Store("default", "fs", nil)
	add := func(name, format string, typ core.RepoType, cfg core.RepoConfig) string {
		storeID := store
		if typ == core.RepoGroup {
			storeID = ""
		}
		id := s.Repo(name, format, string(typ), storeID)
		f.env.Repos.Put(&core.Repository{ID: id, Name: name, Format: format, Type: typ, Online: true, Config: cfg})
		return id
	}
	npm := add("npm-hosted", "npm", core.RepoHosted, core.RepoConfig{ScanOnArrival: true, QuarantineCritical: true,
		LicensePolicy: &core.LicensePolicy{Deny: []string{"AGPL-3.0"}},
		Hosted:        &core.HostedConfig{WritePolicy: core.WriteAllowOnce, PromotionApproval: true}})
	npmProxy := add("npm-proxy", "npm", core.RepoProxy, core.RepoConfig{Proxy: &core.ProxyConfig{RemoteURL: "https://registry.npmjs.org"}})
	add("npm-all", "npm", core.RepoGroup, core.RepoConfig{Group: &core.GroupConfig{Members: []string{"npm-hosted", "npm-proxy"}}})
	add("docker-prod", "docker", core.RepoHosted, core.RepoConfig{Hosted: &core.HostedConfig{WritePolicy: core.WriteDeny},
		Format: map[string]any{"signature_policy": map[string]any{"enforce": true, "keys": []string{"k"}}}})
	add("docker-dev", "docker", core.RepoHosted, core.RepoConfig{Hosted: &core.HostedConfig{WritePolicy: core.WriteAllow},
		Format: map[string]any{"signature_policy": map[string]any{"enforce": false}}})
	add("raw-files", "raw", core.RepoHosted, core.RepoConfig{Hosted: &core.HostedConfig{WritePolicy: core.WriteAllow}})
	mvn := add("maven-releases", "maven", core.RepoHosted, core.RepoConfig{ScanOnArrival: true, Hosted: &core.HostedConfig{WritePolicy: core.WriteAllowOnce}})

	// Findings: an open critical in a version pulled yesterday, an open
	// high pulled 40 days ago, an assigned high never pulled, two waivers
	// (one ending in 3 days), a fixed critical, and a critical in Maven.
	used := s.Component(npm, "@acme", "ui-kit", "1.0.0", now.Add(-48*time.Hour), 3, "ci")
	stale := s.Component(npmProxy, "", "left-pad", "1.3.0", now.Add(-90*24*time.Hour), 1, "")
	quiet := s.Component(npm, "@acme", "api", "2.0.0", now.Add(-time.Hour), 0, "ci")
	ledger := s.Component(mvn, "com.acme", "ledger", "7.0.0", now.Add(-time.Hour), 0, "ci")
	apitest.Exec(t, pool, `UPDATE component_downloads SET last_downloaded_at = $2 WHERE component_id = $1`, used, now.Add(-24*time.Hour))
	apitest.Exec(t, pool, `UPDATE component_downloads SET last_downloaded_at = $2 WHERE component_id = $1`, stale, now.Add(-40*24*time.Hour))
	s.Finding(used, "CVE-2026-1", "critical")
	s.Finding(stale, "CVE-2026-2", "high")
	s.Finding(quiet, "CVE-2026-3", "high")
	s.Finding(quiet, "CVE-2026-4", "medium")
	s.Finding(used, "CVE-2026-5", "high")
	s.Finding(quiet, "CVE-2026-6", "critical")
	s.Finding(used, "CVE-2026-7", "low")
	s.Finding(ledger, "CVE-2026-8", "critical")
	apitest.Exec(t, pool, `UPDATE findings SET status = 'assigned', assignee = 'ann' WHERE advisory_id = 'CVE-2026-3'`)
	apitest.Exec(t, pool, `UPDATE findings SET status = 'waived', waiver_reason = 'build only', waiver_until = $1 WHERE advisory_id = 'CVE-2026-5'`,
		now.Add(3*24*time.Hour))
	apitest.Exec(t, pool, `UPDATE findings SET status = 'waived', waiver_reason = 'not reachable', waiver_until = $1 WHERE advisory_id = 'CVE-2026-7'`,
		now.Add(60*24*time.Hour))
	apitest.Exec(t, pool, `UPDATE findings SET status = 'fixed', resolved_at = now() WHERE advisory_id = 'CVE-2026-6'`)
	apitest.Exec(t, pool, `UPDATE components SET quarantined = true WHERE id = ANY($1::uuid[])`, []string{used, ledger})

	scanner, err := scanning.New(scanning.Options{Pool: pool, Advisories: noAdvisories{}, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	f.api.Scanning = scanner

	// Not wired: 501.
	f.expect("admin", "GET", "/api/v1/security/posture", nil, 501)

	newest := now.Add(-2 * time.Hour).Truncate(time.Second)
	f.api.Posture = func(context.Context) (*PostureSettings, error) {
		return &PostureSettings{
			SignIn:     PostureSignIn{Local: true, OIDC: true, SCIM: true, PasswordMinLength: 12, GuessableRefused: true, LockoutAttempts: 5},
			Advisories: PostureAdvisories{Source: "offline", Datasets: 3, NewestImportAt: &newest},
		}, nil
	}
	f.api.Integrations = func() Integrations {
		return Integrations{Syslog: SyslogStatus{Enabled: true, Address: "siem.example.com:6514", Protocol: "tls", Sent: 10, Dropped: 2}}
	}
	// Backups: one scheduled and encrypted (by default), one scheduled
	// in plain gzip, one disabled; the newest run failed.
	taskSvc := tasks.New(pool, tasks.Options{Jobs: f.env.Jobs, Events: f.env.Events, Audit: f.env.Audit})
	t.Cleanup(func() { taskSvc.Close(ctx) })
	f.api.Tasks = taskSvc
	backup := func(name, schedule, config string, enabled bool) string {
		var id string
		var sched any
		if schedule != "" {
			sched = schedule
		}
		if err := pool.QueryRow(ctx, `INSERT INTO tasks (name, type, schedule, config, enabled) VALUES ($1, 'db_backup', $2, $3, $4) RETURNING id::text`,
			name, sched, config, enabled).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	nightly := backup("db-nightly", "0 2 * * *", `{"repository":"raw-files"}`, true)
	backup("db-plain", "0 3 * * *", `{"repository":"raw-files","encrypt":false}`, true)
	backup("db-off", "0 4 * * *", `{"repository":"raw-files"}`, false)
	backup("db-manual", "", `{"repository":"raw-files"}`, true)
	ran := now.Add(-26 * time.Hour).Truncate(time.Second)
	apitest.Exec(t, pool, `INSERT INTO task_runs (task_id, status, created_at, started_at, finished_at) VALUES ($1, 'succeeded', $2, $2, $2)`, nightly, ran.Add(-24*time.Hour))
	apitest.Exec(t, pool, `INSERT INTO task_runs (task_id, status, created_at, started_at, finished_at) VALUES ($1, 'failed', $2, $2, $2)`, nightly, ran)

	// Without system:security:read: refused, also for a reader of every repository.
	f.expect("alice", "GET", "/api/v1/security/posture", nil, 403)
	f.expect("carol", "GET", "/api/v1/security/posture", nil, 403)
	f.expect("", "GET", "/api/v1/security/posture", nil, 401)

	var got postureJSON
	if err := json.Unmarshal(f.expect("admin", "GET", "/api/v1/security/posture", nil, 200), &got); err != nil {
		t.Fatal(err)
	}
	r := got.Repositories
	// Hosted and proxy only (not npm-all); docker is not scannable without image scanning.
	want := postureRepos{Total: 6, Scannable: 3, ScanOnArrival: 2, QuarantineCritical: 1, LicensePolicy: 1, Docker: 2, SignaturePolicy: 1,
		Hosted: 5, PromotionApproval: 1, Immutable: 3}
	if r.Total != want.Total || r.Scannable != want.Scannable || r.ScanOnArrival != want.ScanOnArrival || r.QuarantineCritical != want.QuarantineCritical ||
		r.LicensePolicy != want.LicensePolicy || r.Docker != want.Docker || r.SignaturePolicy != want.SignaturePolicy || r.Hosted != want.Hosted ||
		r.PromotionApproval != want.PromotionApproval || r.Immutable != want.Immutable || len(r.NotScanning) != 1 || r.NotScanning[0] != "npm-proxy" {
		t.Errorf("repositories = %+v, want %+v and not_scanning [npm-proxy]", r, want)
	}
	fp := got.Findings
	if fp == nil || fp.Critical != 2 || fp.High != 2 || fp.CriticalInUse != 1 || fp.HighInUse != 0 || fp.InUseDays != 30 ||
		fp.Waived != 2 || fp.WaiversExpiring != 1 || fp.WaiverExpiryDays != 14 || fp.Quarantined != 2 {
		t.Errorf("findings = %+v", fp)
	}
	sc := got.Scanning
	if !sc.Enabled || sc.Source != "offline" || sc.Datasets != 3 || sc.NewestImportAt == nil || !sc.NewestImportAt.Equal(newest) ||
		sc.ImageScanning || sc.Coverage == nil {
		t.Errorf("scanning = %+v", sc)
	}
	if in := got.SignIn; !in.Local || !in.OIDC || in.LDAP || !in.SCIM || in.LockoutAttempts != 5 {
		t.Errorf("sign_in = %+v", in)
	}
	a := got.Audit
	if !a.Syslog || a.SyslogProtocol != "tls" || a.SyslogDropped != 2 || a.Backups == nil || a.Backups.Scheduled != 2 || a.Backups.Encrypted != 1 ||
		a.Backups.LastRun == nil || a.Backups.LastRun.Status != tasks.StatusFailed || !a.Backups.LastRun.At.Equal(ran) {
		t.Errorf("audit = %+v (backups %+v)", a, a.Backups)
	}
	// The address of the SIEM is for settings administrators only.
	if raw := string(f.expect("admin", "GET", "/api/v1/security/posture", nil, 200)); strings.Contains(raw, "siem.example.com") {
		t.Errorf("posture names the syslog receiver: %s", raw)
	}

	// bob reads security but only the npm repositories: the counts cover those.
	got = postureJSON{}
	if err := json.Unmarshal(f.expect("bob", "GET", "/api/v1/security/posture", nil, 200), &got); err != nil {
		t.Fatal(err)
	}
	if r := got.Repositories; r.Total != 2 || r.Scannable != 2 || r.ScanOnArrival != 1 || r.Docker != 0 {
		t.Errorf("bob repositories = %+v", r)
	}
	if fp := got.Findings; fp.Critical != 1 || fp.High != 2 || fp.CriticalInUse != 1 || fp.Quarantined != 1 {
		t.Errorf("bob findings = %+v", fp)
	}
}
