package api

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/scanning"
	"github.com/ismoilovdevml/hangar/internal/tasks"
	"github.com/ismoilovdevml/hangar/internal/tasks/dbbackup"
)

// PostureSettings is what GET /security/posture reports beyond the
// repositories, findings, scanner, audit forwarder and tasks the API reads
// itself: the sign-in settings in effect and the advisory source (built in
// cmd/hangar).
type PostureSettings struct {
	SignIn     PostureSignIn
	Advisories PostureAdvisories
}

// PostureSignIn is schema SecurityPosture.sign_in: the sign-in methods in
// effect and the local password rules.
type PostureSignIn struct {
	Local    bool `json:"local"`
	OIDC     bool `json:"oidc"`
	LDAP     bool `json:"ldap"`
	SAML     bool `json:"saml"`
	Kerberos bool `json:"kerberos"`
	SCIM     bool `json:"scim"`
	// PasswordMinLength is auth.password.min_length; GuessableRefused is
	// false when auth.password.allow_weak lets guessable passwords through.
	PasswordMinLength int  `json:"password_min_length"`
	GuessableRefused  bool `json:"guessable_passwords_refused"`
	// LockoutAttempts is how many failed attempts lock a username out for
	// one address; 0 when lockout is off.
	LockoutAttempts int `json:"lockout_attempts"`
}

// PostureAdvisories is where the scanner reads advisories.
type PostureAdvisories struct {
	// Source is "api" (api.osv.dev or scanning.osv.url) or "offline".
	Source string
	// Datasets counts the imported offline exports; NewestImportAt is the
	// latest import (nil when none was imported).
	Datasets       int
	NewestImportAt *time.Time
}

// postureJSON is schema SecurityPosture.
type postureJSON struct {
	GeneratedAt  time.Time                `json:"generated_at"`
	Repositories postureRepos             `json:"repositories"`
	Findings     *scanning.FindingPosture `json:"findings"`
	Scanning     postureScanning          `json:"scanning"`
	SignIn       PostureSignIn            `json:"sign_in"`
	Audit        postureAudit             `json:"audit"`
}

// postureRepos counts the readable hosted and proxy repositories (groups
// serve their members' content and have no policy of their own).
type postureRepos struct {
	Total int `json:"total"`
	// Scannable are those of a format the scanner reads (APT and RPM
	// included: they are scanned once their distribution release is known).
	Scannable          int `json:"scannable"`
	ScanOnArrival      int `json:"scan_on_arrival"`
	QuarantineCritical int `json:"quarantine_critical"`
	LicensePolicy      int `json:"license_policy"`
	// Docker repositories, and those that serve signed images only.
	Docker          int `json:"docker"`
	SignaturePolicy int `json:"signature_policy"`
	// Hosted repositories, those where a promotion needs a second person,
	// and those where a published version cannot be replaced.
	Hosted            int `json:"hosted"`
	PromotionApproval int `json:"promotion_approval"`
	Immutable         int `json:"immutable"`
	// NotScanning names the scannable repositories that do not scan new
	// packages (at most maxNotScanning, by name).
	NotScanning []string `json:"not_scanning"`
}

// maxNotScanning bounds SecurityPosture.repositories.not_scanning.
const maxNotScanning = 50

type postureScanning struct {
	Enabled        bool               `json:"enabled"`
	Source         string             `json:"source"`
	Datasets       int                `json:"datasets"`
	NewestImportAt *time.Time         `json:"newest_import_at"`
	ImageScanning  bool               `json:"image_scanning"`
	Coverage       *scanning.Coverage `json:"coverage"`
}

type postureAudit struct {
	Syslog         bool   `json:"syslog"`
	SyslogProtocol string `json:"syslog_protocol,omitempty"`
	// SyslogDropped counts events this node could not forward since it started.
	SyslogDropped uint64          `json:"syslog_dropped"`
	Backups       *postureBackups `json:"backups"`
}

// postureBackups describes the scheduled database backup tasks.
type postureBackups struct {
	// Scheduled counts enabled backup tasks with a schedule; Encrypted
	// those of them that encrypt their backups.
	Scheduled int `json:"scheduled"`
	Encrypted int `json:"encrypted"`
	// LastRun is the newest run of any backup task.
	LastRun *postureRun `json:"last_run"`
}

type postureRun struct {
	Status string    `json:"status"`
	At     time.Time `json:"at"`
}

// getSecurityPosture answers GET /security/posture (system:security:read):
// how protected the readable repositories are, in counts.
func (a *API) getSecurityPosture(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := a.authorizeSecurityRead(ctx); err != nil {
		a.writeErr(w, r, err)
		return
	}
	if err := a.scannerReady(); err != nil {
		a.writeErr(w, r, err)
		return
	}
	if a.Posture == nil {
		a.writeErr(w, r, notImplemented("the security posture"))
		return
	}
	settings, err := a.Posture(ctx)
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	repos, err := a.readableRepos(ctx)
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	ids := make([]string, 0, len(repos))
	for _, repo := range repos {
		ids = append(ids, repo.ID)
	}
	status, err := a.Scanning.Status(ctx, ids)
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	findings, err := a.Scanning.FindingPosture(ctx, ids)
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	out := postureJSON{
		GeneratedAt:  time.Now().UTC().Truncate(time.Second),
		Repositories: repositoryPosture(repos, status.SupportedFormats),
		Findings:     findings,
		Scanning: postureScanning{Enabled: status.Enabled, Source: settings.Advisories.Source, Datasets: settings.Advisories.Datasets,
			NewestImportAt: settings.Advisories.NewestImportAt, ImageScanning: status.Images != nil && status.Images.Enabled,
			Coverage: status.Coverage},
		SignIn: settings.SignIn,
	}
	if a.Integrations != nil {
		sl := a.Integrations().Syslog
		out.Audit.Syslog, out.Audit.SyslogProtocol, out.Audit.SyslogDropped = sl.Enabled, sl.Protocol, sl.Dropped
	}
	if out.Audit.Backups, err = a.backupPosture(ctx); err != nil {
		a.writeErr(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, out)
}

// repositoryPosture counts the policies of the hosted and proxy
// repositories; scannable are the package formats the scanner reads.
func repositoryPosture(repos []*core.Repository, scannable []string) postureRepos {
	out := postureRepos{NotScanning: []string{}}
	for _, r := range repos {
		if r.Type != core.RepoHosted && r.Type != core.RepoProxy {
			continue
		}
		c := r.Config
		out.Total++
		if slices.Contains(scannable, r.Format) || scanning.IsDistroFormat(r.Format) {
			out.Scannable++
			if c.ScanOnArrival {
				out.ScanOnArrival++
			} else if len(out.NotScanning) < maxNotScanning {
				out.NotScanning = append(out.NotScanning, r.Name)
			}
			if c.QuarantineCritical {
				out.QuarantineCritical++
			}
		}
		if c.LicensePolicy != nil {
			out.LicensePolicy++
		}
		if r.Format == "docker" {
			out.Docker++
			if signaturePolicyEnforced(c) {
				out.SignaturePolicy++
			}
		}
		if r.Type == core.RepoHosted {
			out.Hosted++
			if h := c.Hosted; h != nil {
				if h.PromotionApproval {
					out.PromotionApproval++
				}
				if h.WritePolicy == core.WriteAllowOnce || h.WritePolicy == core.WriteDeny {
					out.Immutable++
				}
			}
		}
	}
	slices.Sort(out.NotScanning)
	return out
}

// signaturePolicyEnforced reports whether a docker repository serves
// signed images only (config.format.signature_policy.enforce, read by
// internal/formats/docker).
func signaturePolicyEnforced(c core.RepoConfig) bool {
	var f struct {
		SignaturePolicy *struct {
			Enforce bool `json:"enforce"`
		} `json:"signature_policy"`
	}
	return c.DecodeFormat(&f) == nil && f.SignaturePolicy != nil && f.SignaturePolicy.Enforce
}

// backupPosture describes the database backup tasks; nil without a task
// service.
func (a *API) backupPosture(ctx context.Context) (*postureBackups, error) {
	if a.Tasks == nil {
		return nil, nil
	}
	list, _, err := a.Tasks.List(ctx)
	if err != nil {
		return nil, err
	}
	out := &postureBackups{}
	for _, t := range list {
		if t.Type != dbbackup.TaskType {
			continue
		}
		if t.Enabled && t.Schedule != nil && *t.Schedule != "" {
			out.Scheduled++
			if c, err := dbbackup.Parse(t.Config); err == nil && c.Encrypted() {
				out.Encrypted++
			}
		}
		if run := lastRunOf(t); run != nil && (out.LastRun == nil || run.At.After(out.LastRun.At)) {
			out.LastRun = run
		}
	}
	return out, nil
}

// lastRunOf is the task's newest run: its status and when it finished (or
// was queued, while it has not).
func lastRunOf(t *tasks.Task) *postureRun {
	if t.LastRun == nil {
		return nil
	}
	at := t.LastRun.CreatedAt
	if t.LastRun.FinishedAt != nil {
		at = *t.LastRun.FinishedAt
	}
	return &postureRun{Status: t.LastRun.Status, At: at.UTC()}
}
