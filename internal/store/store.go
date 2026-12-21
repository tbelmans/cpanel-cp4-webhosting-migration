// Package store keeps the state of every migration in the xenius database:
// one row per hosting account in migration_jobs, and its log in
// migration_job_events. Every step reads what it needs from the row, so a
// job can be stopped and picked up again at the step it was at.
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"
)

// Statuses.
const (
	Pending            = "PENDING"
	Queued             = "QUEUED"
	Provisioning       = "PROVISIONING"
	MigratingData      = "MIGRATING_DATA"
	Verifying          = "VERIFYING"
	Repairing          = "REPAIRING" // the AI repair is examining a copy that failed verification
	Verified           = "VERIFIED"  // passed, waiting for an operator to run the DNS step
	VerificationFailed = "VERIFICATION_FAILED"
	DNSUpdated         = "DNS_UPDATED"
	DNSManualRequired  = "DNS_MANUAL_REQUIRED"
	CompletedNoDNS     = "COMPLETED_NO_DNS" // migrated and verified; DNS left alone on purpose (skip_dns)
	Failed             = "FAILED"
	// ClosedFailed: an operator gave up on the account (domain not
	// registered, customer left, …). Nothing retries it; only Reopen
	// brings it back.
	ClosedFailed = "CLOSED_FAILED"
)

// Steps, in order. A job's next_step is where it resumes.
const (
	StepDiscover  = "DISCOVER"
	StepProvision = "PROVISION"
	StepData      = "DATA"
	StepVerify    = "VERIFY"
	StepDNS       = "DNS"
	StepDone      = "DONE"
	// StepRepair is not in the normal order: it runs after a VERIFY that
	// failed, and VERIFY runs again after it.
	StepRepair = "REPAIR"
)

// Steps lists the steps a job can be retried from.
var Steps = []string{StepProvision, StepData, StepVerify, StepDNS}

// Error codes for failures an operator acts on differently.
const (
	CodeMissingOrg   = "MISSING_CP4_ORG"
	CodeNoSource     = "SOURCE_NOT_FOUND"
	CodeProvision    = "PROVISION_FAILED"
	CodeData         = "DATA_FAILED"
	CodeVerifyHTTP   = "VERIFY_HTTP"
	CodeVerifyDiff   = "VERIFY_DIFF"
	CodeVerifyAssets = "VERIFY_ASSETS"
	CodeVerifyVisual = "VERIFY_VISUAL"
	CodeDNS          = "DNS_FAILED"
	CodeInterrupted  = "INTERRUPTED"
	CodeInvalidInput = "INVALID_INPUT"
	CodeClosed       = "CLOSED_BY_OPERATOR"
	CodeTooManySites = "TOO_MANY_SITES"

	// MaxSites is how many sites (the website and its virtual hosts) CP4
	// lets one project hold ("Invalid component count").
	MaxSites = 10
)

const schema = `CREATE TABLE IF NOT EXISTS migration_jobs (
	id                  INT UNSIGNED NOT NULL AUTO_INCREMENT,
	hosting_id          INT UNSIGNED NOT NULL,
	domain              VARCHAR(255) NOT NULL,
	client_id           INT UNSIGNED NOT NULL,
	client_name         VARCHAR(255) NOT NULL DEFAULT '',
	client_email        VARCHAR(255) NOT NULL DEFAULT '',
	cpanel_user         VARCHAR(64)  NOT NULL DEFAULT '',
	source_server       VARCHAR(128) NOT NULL DEFAULT '',
	cp4_organisation_id INT UNSIGNED NULL,
	cp4_project_id      INT UNSIGNED NULL,
	cp4_website_id      INT UNSIGNED NULL,
	cp4_demo_url        VARCHAR(255) NOT NULL DEFAULT '',
	target_server_ip    VARCHAR(64)  NOT NULL DEFAULT '',
	status              VARCHAR(32)  NOT NULL DEFAULT 'PENDING',
	next_step           VARCHAR(16)  NOT NULL DEFAULT 'PROVISION',
	failed_step         VARCHAR(16)  NOT NULL DEFAULT '',
	error_code          VARCHAR(64)  NOT NULL DEFAULT '',
	error_message       TEXT         NULL,
	nameservers_json    TEXT         NULL,
	is_xenius_ns        TINYINT(1)   NULL,
	diff_score          DECIMAL(6,4) NULL,
	verification_notes  TEXT         NULL,
	diff_preview        MEDIUMTEXT   NULL,
	attempts            INT UNSIGNED NOT NULL DEFAULT 0,
	selected            TINYINT(1)   NOT NULL DEFAULT 0,
	removed_at          DATETIME     NULL,
	removed_reason      VARCHAR(255) NOT NULL DEFAULT '',
	skip_dns            TINYINT(1)   NOT NULL DEFAULT 0,
	client_language     VARCHAR(8)   NOT NULL DEFAULT '',
	dns_email_sent_at   DATETIME     NULL,
	dns_email_to        VARCHAR(255) NOT NULL DEFAULT '',
	dns_ticket_id       INT          NOT NULL DEFAULT 0,
	dns_ticket_number   VARCHAR(32)  NOT NULL DEFAULT '',
	migrated_email_sent_at DATETIME  NULL,
	migrated_email_to   VARCHAR(255) NOT NULL DEFAULT '',
	dns_reminders       INT          NOT NULL DEFAULT 0,
	dns_reminder_at     DATETIME     NULL,
	target_json         TEXT         NULL,
	created_at          DATETIME     NOT NULL DEFAULT CURRENT_TIMESTAMP,
	updated_at          DATETIME     NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
	completed_at        DATETIME     NULL,
	PRIMARY KEY (id),
	UNIQUE KEY uq_hosting_id (hosting_id),
	KEY ix_status (status),
	KEY ix_domain (domain),
	KEY ix_server (source_server, status)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`

const eventsSchema = `CREATE TABLE IF NOT EXISTS migration_job_events (
	id         BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
	job_id     INT UNSIGNED NOT NULL,
	level      VARCHAR(8)  NOT NULL,
	step       VARCHAR(16) NOT NULL,
	message    TEXT        NOT NULL,
	created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
	PRIMARY KEY (id),
	KEY ix_job (job_id, id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`

// Target is what the provisioning step created in CP4, kept for the later
// steps and for retries. It holds the database password, so it never leaves
// the server: the API does not return it.
type Target struct {
	AppID            int    `json:"appId"`
	PHPComponentID   int    `json:"phpComponentId"`
	PHPComponentName string `json:"phpComponentName"`
	MySQLComponentID int    `json:"mysqlComponentId"`
	MySQLName        string `json:"mysqlName"`
	SystemID         int    `json:"systemId"`
	SSHUser          string `json:"sshUser"`
	TargetDocroot    string `json:"targetDocroot"`
	SourceDocroot    string `json:"sourceDocroot"`
	PHPVersion       string `json:"phpVersion"`
	// Databases pairs every source database with the CP4 MySQL component
	// it goes to. The first is the package's own component.
	Databases []Database `json:"databases"`
	// PreviousRecords are the A/AAAA records as they were before cutover,
	// to undo it by hand if needed.
	PreviousRecords []string `json:"previousRecords,omitempty"`
	// SourceHome and TargetHome are the account's home on cPanel and CP4:
	// the whole home is copied (mail and cPanel's own files left out).
	SourceHome string `json:"sourceHome,omitempty"`
	TargetHome string `json:"targetHome,omitempty"`
	// SourceIP is the cPanel server's address, for mail records that keep
	// pointing there after the website moved.
	SourceIP string `json:"sourceIp,omitempty"`
	// PHPOptions are php.ini values the customer set on the cPanel server
	// (CloudLinux selector), written to each site's .user.ini.
	PHPOptions map[string]string `json:"phpOptions,omitempty"`
	// SourcePHPExtensions are the extensions enabled on the cPanel server
	// (CloudLinux selector); compared with CP4's after the copy.
	SourcePHPExtensions []string `json:"sourcePhpExtensions,omitempty"`
	// DomainTypes is cPanel's type per domain: main, addon, parked, sub.
	DomainTypes map[string]string `json:"domainTypes,omitempty"`
	// Report is what was found in the account and what became of it.
	Report Report `json:"report"`
}

// Report lists what the account holds besides the main website and how
// each part was migrated, and what needs a person.
type Report struct {
	Sites       []ReportSite `json:"sites"`
	Crons       []ReportCron `json:"crons"`
	PHPSettings []string     `json:"phpSettings"` // "public_html/.user.ini: memory_limit, upload_max_filesize"
	MemoryLimit string       `json:"memoryLimit"` // CP4's app_memory_limit set from the account's memory_limit
	Redirects   []string     `json:"redirects"`   // cPanel redirects (kept in the copied .htaccess)
	HomeSizeMB  int          `json:"homeSizeMb"`
	FollowUps   []string     `json:"followUps"`   // not migrated: needs a person
	DNSSwitched []string     `json:"dnsSwitched"` // domains pointed at CP4 by the DNS step
	// MailClientHosts are the mail.<domain> names the DNS step pointed an
	// MX at, because it was the domain itself (mail stays on cPanel): mail
	// apps set up with the domain must change to them ("migrated" mail).
	MailClientHosts []string `json:"mailClientHosts,omitempty"`
	// NoHTTPS are host names that point at CP4 but have no certificate yet
	// (the request or its issue failed); the DNS watch tries again
	// (HTTPSTriedAt is the last try, HTTPSSince the first failure) and the
	// "migration finished" mail waits until the list is empty.
	NoHTTPS      []string   `json:"noHttps,omitempty"`
	HTTPSTriedAt *time.Time `json:"httpsTriedAt,omitempty"`
	HTTPSSince   *time.Time `json:"httpsSince,omitempty"`
	// AI is what the AI repair found and changed after a failed
	// verification; nil when it never ran for this account.
	AI *AIRepair `json:"ai,omitempty"`
}

// AIRepair is the outcome of the AI repair for one account: its last run's
// conclusion, and every file it changed in any run.
type AIRepair struct {
	Runs       int        `json:"runs"`
	RanAt      *time.Time `json:"ranAt"`
	Cause      string     `json:"cause"`
	Category   string     `json:"category"` // migration, platform, source, unknown
	Summary    string     `json:"summary"`
	NeedsHuman []string   `json:"needsHuman"`
	Changes    []AIChange `json:"changes"`
	// Stopped says why the last run ended early: limit, refusal, length,
	// context or error; "" when it finished.
	Stopped string `json:"stopped,omitempty"`
	Model   string `json:"model,omitempty"`
	// Tokens are summed over the runs.
	InputTokens  int64 `json:"inputTokens"`
	OutputTokens int64 `json:"outputTokens"`
	// Undone is set when an operator put the original files back.
	Undone bool `json:"undone,omitempty"`
}

// AIChange is one file the AI repair changed. Its original is next to it
// on the CP4 server as <path>.pre-ai, unless the repair created the file.
type AIChange struct {
	Path    string `json:"path"` // relative to the account's home
	Created bool   `json:"created,omitempty"`
	Lines   int    `json:"lines"`
	Reason  string `json:"reason"`
}

// ReportSite is one document root and the names it serves.
type ReportSite struct {
	Dir         string   `json:"dir"`     // relative to the home
	Domains     []string `json:"domains"` // without www.
	Main        bool     `json:"main"`    // the website's own component; else a virtual host
	ComponentID int      `json:"componentId,omitempty"`
	Note        string   `json:"note,omitempty"`
	// Removed: an operator took this virtual host out of CP4 (its domain is
	// not served there). PROVISION does not create it again; DNS, VERIFY
	// and the domain lists leave its names out. Its folder stays.
	Removed bool `json:"removed,omitempty"`
}

// ReportCron is one cron job of the account.
type ReportCron struct {
	Schedule string `json:"schedule"`
	Command  string `json:"command"` // as it runs on CP4
	Original string `json:"original"`
	CronID   int    `json:"cronId,omitempty"`
	Status   string `json:"status"` // planned, created, failed
	Note     string `json:"note,omitempty"`
}

// AddFollowUp records something to do by hand, once.
func (r *Report) AddFollowUp(f string) {
	for _, x := range r.FollowUps {
		if x == f {
			return
		}
	}
	r.FollowUps = append(r.FollowUps, f)
}

// MarkSwitched records that a domain's DNS points at CP4.
// SetNoHTTPS records whether host still lacks a certificate.
func (r *Report) SetNoHTTPS(host string, missing bool, now time.Time) {
	i := slices.Index(r.NoHTTPS, host)
	switch {
	case missing && i < 0:
		r.NoHTTPS = append(r.NoHTTPS, host)
		if r.HTTPSSince == nil {
			r.HTTPSSince = &now
		}
	case !missing && i >= 0:
		r.NoHTTPS = slices.Delete(r.NoHTTPS, i, i+1)
		// Its follow-up is done.
		r.FollowUps = slices.DeleteFunc(r.FollowUps, func(f string) bool { return strings.HasPrefix(f, "No certificate for "+host+" ") })
	}
	if len(r.NoHTTPS) == 0 {
		r.HTTPSSince = nil
	}
}

func (r *Report) MarkSwitched(d string) {
	for _, x := range r.DNSSwitched {
		if x == d {
			return
		}
	}
	r.DNSSwitched = append(r.DNSSwitched, d)
}

// Domains is every name the account's sites serve, main domain first.
func (r *Report) Domains() []string {
	var ds []string
	for _, s := range r.Sites {
		if !s.Removed {
			ds = append(ds, s.Domains...)
		}
	}
	return ds
}

// Database is one source database and where it is imported.
type Database struct {
	Source      string `json:"source"`
	ComponentID int    `json:"componentId"`
	Name        string `json:"name"`
	User        string `json:"user"`
	Pass        string `json:"pass"`
	Host        string `json:"host"`
}

// Job is one hosting account's migration.
type Job struct {
	ID                int      `json:"id"`
	HostingID         int      `json:"hostingId"`
	Domain            string   `json:"domain"`
	ClientID          int      `json:"clientId"`
	ClientName        string   `json:"clientName"`
	ClientEmail       string   `json:"clientEmail"`
	CPanelUser        string   `json:"cpanelUser"`
	SourceServer      string   `json:"sourceServer"`
	CP4OrganisationID *int     `json:"cp4OrganisationId"`
	CP4ProjectID      *int     `json:"cp4ProjectId"`
	CP4WebsiteID      *int     `json:"cp4WebsiteId"`
	CP4DemoURL        string   `json:"cp4DemoUrl"`
	TargetServerIP    string   `json:"targetServerIp"`
	Status            string   `json:"status"`
	NextStep          string   `json:"nextStep"`
	FailedStep        string   `json:"failedStep"`
	ErrorCode         string   `json:"errorCode"`
	ErrorMessage      string   `json:"errorMessage"`
	Nameservers       []string `json:"nameservers"`
	IsXeniusNS        *bool    `json:"isXeniusNs"`
	DiffScore         *float64 `json:"diffScore"`
	VerificationNotes string   `json:"verificationNotes"`
	DiffPreview       string   `json:"diffPreview"`
	Attempts          int      `json:"attempts"`
	// Selected marks the account as cleared for migration: Run batch only
	// queues selected PENDING jobs.
	Selected bool `json:"selected"`
	// RemovedAt is set when an operator took the account off the list: it
	// is hidden, never queued, and discovery leaves it removed.
	RemovedAt *time.Time `json:"removedAt"`
	// RemovedReason says who or what removed it: ReasonOperator or
	// ReasonInactive.
	RemovedReason string `json:"removedReason"`
	// SkipDNS leaves DNS alone after the migration: the DNS step only
	// records the nameservers and the job ends in COMPLETED_NO_DNS.
	SkipDNS bool `json:"skipDns"`
	// ClientLanguage is the contact's language on the legacy platform
	// ("NL", "FR", "EN" or ""), for customer mails.
	ClientLanguage string `json:"clientLanguage"`
	// DNSEmailSentAt is when the customer was last mailed to change DNS,
	// and DNSEmailTo where it went.
	DNSEmailSentAt *time.Time `json:"dnsEmailSentAt"`
	DNSEmailTo     string     `json:"dnsEmailTo"`
	// DNSTicketID and DNSTicketNumber are the help desk ticket opened with
	// that mail (0 and "" without one).
	DNSTicketID     int    `json:"dnsTicketId"`
	DNSTicketNumber string `json:"dnsTicketNumber"`
	// DNSReminders counts the reminders of that mail sent while the
	// customer's DNS is waited for (by the DNS watch or an operator), and
	// DNSReminderAt is the last one.
	DNSReminders  int        `json:"dnsReminders"`
	DNSReminderAt *time.Time `json:"dnsReminderAt"`
	// MigratedEmailSentAt is when the customer was told the migration is
	// finished, and MigratedEmailTo where that mail went.
	MigratedEmailSentAt *time.Time `json:"migratedEmailSentAt"`
	MigratedEmailTo     string     `json:"migratedEmailTo"`
	// Sites is how many sites (document roots) the account has on the
	// cPanel server, from the account scan; nil before it ran.
	Sites  *int   `json:"sites"`
	Target Target `json:"-"`
	// Report is Target.Report for the dashboard; nil before the account
	// was inspected.
	Report      *Report    `json:"report"`
	CreatedAt   time.Time  `json:"createdAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`
	CompletedAt *time.Time `json:"completedAt"`
}

// Event is one line of a job's log.
type Event struct {
	ID        int64     `json:"id"`
	JobID     int       `json:"jobId"`
	Level     string    `json:"level"`
	Step      string    `json:"step"`
	Message   string    `json:"message"`
	CreatedAt time.Time `json:"createdAt"`
}

// ErrNotFound is returned for a job id that does not exist.
var ErrNotFound = errors.New("job not found")

type Store struct {
	db *sql.DB
	// replaceMu lets one scan result at a time replace a server's rows:
	// two "delete this server's rows, insert the new ones" transactions on
	// the same table deadlock in InnoDB when they overlap.
	replaceMu sync.Mutex
}

// settingsSchema holds settings changed from the dashboard, which win over
// the config file.
const settingsSchema = `CREATE TABLE IF NOT EXISTS migration_settings (
	name       VARCHAR(64)  NOT NULL,
	value      VARCHAR(255) NOT NULL,
	updated_at DATETIME     NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
	PRIMARY KEY (name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`

// mailSchema holds the last mailbox scan of the cPanel servers: one row per
// mail domain of an account (see mail.go).
const mailSchema = `CREATE TABLE IF NOT EXISTS migration_mail_domains (
	source_server VARCHAR(64)  NOT NULL,
	cpanel_user   VARCHAR(64)  NOT NULL,
	domain        VARCHAR(255) NOT NULL,
	mailboxes     INT UNSIGNED NOT NULL DEFAULT 0,
	suspended     INT UNSIGNED NOT NULL DEFAULT 0,
	unlimited     INT UNSIGNED NOT NULL DEFAULT 0,
	quota_bytes   BIGINT UNSIGNED NOT NULL DEFAULT 0,
	used_bytes    BIGINT UNSIGNED NOT NULL DEFAULT 0,
	mx_here       TINYINT(1)   NOT NULL DEFAULT 1,
	mx            VARCHAR(255) NOT NULL DEFAULT '',
	scanned_at    DATETIME     NOT NULL,
	PRIMARY KEY (source_server, cpanel_user, domain)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`

// diskSchema holds what the cPanel servers last reported about the disk
// quota and use of their accounts (see disk.go).
const diskSchema = `CREATE TABLE IF NOT EXISTS migration_account_disk (
	source_server VARCHAR(64)  NOT NULL,
	cpanel_user   VARCHAR(64)  NOT NULL,
	quota_bytes   BIGINT UNSIGNED NOT NULL DEFAULT 0,
	unlimited     TINYINT(1)   NOT NULL DEFAULT 0,
	used_bytes    BIGINT UNSIGNED NOT NULL DEFAULT 0,
	scanned_at    DATETIME     NOT NULL,
	PRIMARY KEY (source_server, cpanel_user)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`

// replaceRows runs a "replace this server's rows" transaction, one at a
// time in this process, and again when the database reports a deadlock all
// the same (another process writing the table).
func (s *Store) replaceRows(replace func(tx *sql.Tx) error) error {
	s.replaceMu.Lock()
	defer s.replaceMu.Unlock()
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if err = func() error {
			tx, err := s.db.Begin()
			if err != nil {
				return err
			}
			defer tx.Rollback() //nolint:errcheck // no-op after Commit
			if err := replace(tx); err != nil {
				return err
			}
			return tx.Commit()
		}(); err == nil {
			return nil
		}
		var me *mysql.MySQLError
		if !errors.As(err, &me) || me.Number != 1213 {
			return err
		}
		time.Sleep(time.Duration(attempt+1) * 200 * time.Millisecond)
	}
	return err
}

// Setting returns a stored setting and whether it is set.
func (s *Store) Setting(name string) (string, bool, error) {
	var v string
	err := s.db.QueryRow(`SELECT value FROM migration_settings WHERE name = ?`, name).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return v, err == nil, err
}

// SetSetting stores a setting.
func (s *Store) SetSetting(name, value string) error {
	_, err := s.db.Exec(`INSERT INTO migration_settings (name, value) VALUES (?, ?)
		ON DUPLICATE KEY UPDATE value = VALUES(value)`, name, value)
	return err
}

// Open creates the tables if needed.
func Open(db *sql.DB) (*Store, error) {
	for _, s := range []string{schema, eventsSchema, settingsSchema, mailSchema, diskSchema, mailJobsSchema, mailboxesSchema, mailForwardersSchema, mailSSHSchema, mailSwitchSchema} {
		if _, err := db.Exec(s); err != nil {
			return nil, fmt.Errorf("create tables: %w", err)
		}
	}
	// Columns added after the first release. MySQL has no ADD COLUMN IF NOT
	// EXISTS (only MariaDB does), so information_schema is asked first.
	for _, c := range []struct{ table, name, ddl string }{
		{"migration_jobs", "selected", "ADD COLUMN selected TINYINT(1) NOT NULL DEFAULT 0 AFTER attempts, ADD KEY ix_server (source_server, status)"},
		{"migration_jobs", "removed_at", "ADD COLUMN removed_at DATETIME NULL AFTER selected"},
		{"migration_jobs", "removed_reason", "ADD COLUMN removed_reason VARCHAR(255) NOT NULL DEFAULT '' AFTER removed_at"},
		{"migration_jobs", "skip_dns", "ADD COLUMN skip_dns TINYINT(1) NOT NULL DEFAULT 0 AFTER removed_reason"},
		{"migration_jobs", "client_language", "ADD COLUMN client_language VARCHAR(8) NOT NULL DEFAULT '' AFTER skip_dns"},
		{"migration_jobs", "dns_email_sent_at", "ADD COLUMN dns_email_sent_at DATETIME NULL AFTER client_language"},
		{"migration_jobs", "dns_email_to", "ADD COLUMN dns_email_to VARCHAR(255) NOT NULL DEFAULT '' AFTER dns_email_sent_at"},
		{"migration_jobs", "dns_ticket_id", "ADD COLUMN dns_ticket_id INT NOT NULL DEFAULT 0 AFTER dns_email_to"},
		{"migration_jobs", "dns_ticket_number", "ADD COLUMN dns_ticket_number VARCHAR(32) NOT NULL DEFAULT '' AFTER dns_ticket_id"},
		{"migration_jobs", "migrated_email_sent_at", "ADD COLUMN migrated_email_sent_at DATETIME NULL AFTER dns_ticket_number"},
		{"migration_jobs", "migrated_email_to", "ADD COLUMN migrated_email_to VARCHAR(255) NOT NULL DEFAULT '' AFTER migrated_email_sent_at"},
		{"migration_jobs", "dns_reminders", "ADD COLUMN dns_reminders INT NOT NULL DEFAULT 0 AFTER migrated_email_to"},
		{"migration_jobs", "dns_reminder_at", "ADD COLUMN dns_reminder_at DATETIME NULL AFTER dns_reminders"},
		// The mail move (see mailmove.go): plan, phase and switch of an
		// account's mail.
		{"migration_mail_jobs", "planned_at", "ADD COLUMN planned_at DATETIME NULL"},
		{"migration_mail_jobs", "phase", "ADD COLUMN phase VARCHAR(16) NOT NULL DEFAULT '', ADD KEY ix_phase (phase)"},
		{"migration_mail_jobs", "phase_note", "ADD COLUMN phase_note TEXT NULL"},
		{"migration_mail_jobs", "announced_at", "ADD COLUMN announced_at DATETIME NULL"},
		{"migration_mail_jobs", "announce_to", "ADD COLUMN announce_to VARCHAR(255) NOT NULL DEFAULT ''"},
		{"migration_mail_jobs", "last_copy_at", "ADD COLUMN last_copy_at DATETIME NULL"},
		{"migration_mail_jobs", "switched_at", "ADD COLUMN switched_at DATETIME NULL"},
		{"migration_mail_jobs", "catchups_done", "ADD COLUMN catchups_done INT NOT NULL DEFAULT 0"},
		{"migration_mail_jobs", "catchup_note", "ADD COLUMN catchup_note TEXT NULL"},
		{"migration_mail_jobs", "action_mail_at", "ADD COLUMN action_mail_at DATETIME NULL"},
		{"migration_mail_jobs", "reminder_at", "ADD COLUMN reminder_at DATETIME NULL"},
		{"migration_mail_jobs", "moved_mail_at", "ADD COLUMN moved_mail_at DATETIME NULL"},
		{"migration_mail_jobs", "ticket_id", "ADD COLUMN ticket_id INT NOT NULL DEFAULT 0"},
		{"migration_mail_jobs", "ticket_number", "ADD COLUMN ticket_number VARCHAR(32) NOT NULL DEFAULT ''"},
		// An operator's choice of CP4 organisation for the account's mail,
		// when its mail domains belong to another organisation of the same
		// customer than the hosting client.
		{"migration_mail_jobs", "mail_org", "ADD COLUMN mail_org INT NOT NULL DEFAULT 0"},
		{"migration_mailboxes", "handover_at", "ADD COLUMN handover_at DATETIME NULL AFTER copied_at"},
		{"migration_mail_jobs", "reminders", "ADD COLUMN reminders INT NOT NULL DEFAULT 0"},
		{"migration_mail_jobs", "alert", "ADD COLUMN alert TEXT NULL"},
		{"migration_mail_switch", "routed_at", "ADD COLUMN routed_at DATETIME NULL"},
		{"migration_mail_switch", "stopped_at", "ADD COLUMN stopped_at DATETIME NULL"},
		{"migration_mail_switch", "moved_mail_at", "ADD COLUMN moved_mail_at DATETIME NULL"},
		{"migration_mail_switch", "mx_state", "ADD COLUMN mx_state VARCHAR(16) NOT NULL DEFAULT ''"},
		{"migration_mail_switch", "mx_checked_at", "ADD COLUMN mx_checked_at DATETIME NULL"},
		{"migration_mail_switch", "ns_checked_at", "ADD COLUMN ns_checked_at DATETIME NULL"},
		{"migration_mail_switch", "spf_mail_at", "ADD COLUMN spf_mail_at DATETIME NULL"},
		{"migration_mail_switch", "proxy_at", "ADD COLUMN proxy_at DATETIME NULL"},
		{"migration_mail_switch", "proxy_note", "ADD COLUMN proxy_note VARCHAR(500) NOT NULL DEFAULT ''"},
		{"migration_mail_switch", "back_copies", "ADD COLUMN back_copies INT NOT NULL DEFAULT 0"},
		{"migration_mail_switch", "cpanel_dns", "ADD COLUMN cpanel_dns TINYINT(1) NOT NULL DEFAULT 0"},
		{"migration_mail_switch", "back_copy_at", "ADD COLUMN back_copy_at DATETIME NULL"},
		{"migration_mail_switch", "back_note", "ADD COLUMN back_note VARCHAR(500) NOT NULL DEFAULT ''"},
		{"migration_mail_switch", "mx_back_at", "ADD COLUMN mx_back_at DATETIME NULL"},
		{"migration_account_disk", "sites", "ADD COLUMN sites INT NULL AFTER used_bytes"},
		{"migration_mailboxes", "handover_note", "ADD COLUMN handover_note VARCHAR(500) NOT NULL DEFAULT '' AFTER handover_at"},
	} {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM information_schema.columns
			WHERE table_schema = DATABASE() AND table_name = ? AND column_name = ?`, c.table, c.name).Scan(&n); err != nil {
			return nil, err
		}
		if n == 0 {
			if _, err := db.Exec("ALTER TABLE " + c.table + " " + c.ddl); err != nil {
				return nil, fmt.Errorf("add column %s.%s: %w", c.table, c.name, err)
			}
		}
	}
	// Earlier versions left the tick on a job that finished, which made the
	// "selected" counters count accounts that need nothing any more.
	if _, err := db.Exec("UPDATE migration_jobs SET selected = 0 WHERE selected = 1 AND status IN " + finishedSQL); err != nil {
		return nil, fmt.Errorf("clear the selection of finished jobs: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) DB() *sql.DB { return s.db }

const jobColumns = `id, hosting_id, domain, client_id, client_name, client_email, cpanel_user, source_server,
	cp4_organisation_id, cp4_project_id, cp4_website_id, cp4_demo_url, target_server_ip,
	status, next_step, failed_step, error_code, COALESCE(error_message, ''), COALESCE(nameservers_json, ''),
	is_xenius_ns, diff_score, COALESCE(verification_notes, ''), COALESCE(diff_preview, ''), attempts, selected, removed_at, removed_reason, skip_dns, client_language, dns_email_sent_at, dns_email_to, dns_ticket_id, dns_ticket_number, migrated_email_sent_at, migrated_email_to, dns_reminders, dns_reminder_at,
	COALESCE(target_json, ''), created_at, updated_at, completed_at,
	(SELECT d.sites FROM migration_account_disk d WHERE d.source_server = migration_jobs.source_server AND d.cpanel_user = migration_jobs.cpanel_user)`

type scanner interface{ Scan(...any) error }

func scanJob(r scanner) (*Job, error) {
	var (
		j               Job
		org, proj, web  sql.NullInt64
		nsJSON, tgtJSON string
		isX             sql.NullBool
		score           sql.NullFloat64
		completed       sql.NullTime
		removed         sql.NullTime
		dnsMail         sql.NullTime
		dnsReminder     sql.NullTime
		migratedMail    sql.NullTime
		sites           sql.NullInt64
	)
	err := r.Scan(&j.ID, &j.HostingID, &j.Domain, &j.ClientID, &j.ClientName, &j.ClientEmail, &j.CPanelUser, &j.SourceServer,
		&org, &proj, &web, &j.CP4DemoURL, &j.TargetServerIP,
		&j.Status, &j.NextStep, &j.FailedStep, &j.ErrorCode, &j.ErrorMessage, &nsJSON,
		&isX, &score, &j.VerificationNotes, &j.DiffPreview, &j.Attempts, &j.Selected, &removed, &j.RemovedReason, &j.SkipDNS, &j.ClientLanguage, &dnsMail, &j.DNSEmailTo, &j.DNSTicketID, &j.DNSTicketNumber, &migratedMail, &j.MigratedEmailTo, &j.DNSReminders, &dnsReminder,
		&tgtJSON, &j.CreatedAt, &j.UpdatedAt, &completed, &sites)
	if err != nil {
		return nil, err
	}
	if sites.Valid {
		n := int(sites.Int64)
		j.Sites = &n
	}
	j.CP4OrganisationID = intPtr(org)
	j.CP4ProjectID = intPtr(proj)
	j.CP4WebsiteID = intPtr(web)
	if isX.Valid {
		j.IsXeniusNS = &isX.Bool
	}
	if score.Valid {
		j.DiffScore = &score.Float64
	}
	if completed.Valid {
		j.CompletedAt = &completed.Time
	}
	if dnsMail.Valid {
		j.DNSEmailSentAt = &dnsMail.Time
	}
	if dnsReminder.Valid {
		j.DNSReminderAt = &dnsReminder.Time
	}
	if migratedMail.Valid {
		j.MigratedEmailSentAt = &migratedMail.Time
	}
	if removed.Valid {
		j.RemovedAt = &removed.Time
	}
	j.Nameservers = []string{}
	if nsJSON != "" {
		_ = json.Unmarshal([]byte(nsJSON), &j.Nameservers)
	}
	if tgtJSON != "" {
		_ = json.Unmarshal([]byte(tgtJSON), &j.Target)
	}
	if len(j.Target.Report.Sites) > 0 {
		j.Report = &j.Target.Report
	}
	return &j, nil
}

func intPtr(n sql.NullInt64) *int {
	if !n.Valid || n.Int64 == 0 {
		return nil
	}
	v := int(n.Int64)
	return &v
}

func nullInt(p *int) any {
	if p == nil || *p == 0 {
		return nil
	}
	return *p
}

// Get returns one job.
func (s *Store) Get(id int) (*Job, error) {
	j, err := scanJob(s.db.QueryRow(`SELECT `+jobColumns+` FROM migration_jobs WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return j, err
}

// Filter narrows List.
type Filter struct {
	Statuses []string
	Query    string // matches domain, cPanel user, client id/name/email
	Server   string // source_server; "-" for jobs without one
	Selected *bool
	Removed  bool // only removed jobs (instead of only the others)
	// ManySites: only accounts with more sites than a CP4 project holds
	// (MaxSites), as the account scan counted them.
	ManySites bool
	Limit     int
	Offset    int
}

// List returns a page of jobs and the total that match.
func (s *Store) List(f Filter) ([]*Job, int, error) {
	where := " WHERE removed_at IS NULL"
	if f.Removed {
		where = " WHERE removed_at IS NOT NULL"
	}
	var args []any
	if len(f.Statuses) > 0 {
		where += " AND status IN (?" + strings.Repeat(",?", len(f.Statuses)-1) + ")"
		for _, st := range f.Statuses {
			args = append(args, st)
		}
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		like := "%" + q + "%"
		where += " AND (domain LIKE ? OR cpanel_user LIKE ? OR client_name LIKE ? OR client_email LIKE ? OR CAST(client_id AS CHAR) = ?)"
		args = append(args, like, like, like, like, q)
	}
	if f.Server == "-" {
		where += " AND source_server = ''"
	} else if f.Server != "" {
		where += " AND source_server = ?"
		args = append(args, f.Server)
	}
	if f.Selected != nil {
		where += " AND selected = ?"
		args = append(args, *f.Selected)
	}
	if f.ManySites {
		where += ` AND (SELECT d.sites FROM migration_account_disk d WHERE d.source_server = migration_jobs.source_server AND d.cpanel_user = migration_jobs.cpanel_user) > ?`
		args = append(args, MaxSites)
	}
	var total int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM migration_jobs`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	if f.Limit <= 0 || f.Limit > 1000 {
		f.Limit = 100
	}
	rows, err := s.db.Query(`SELECT `+jobColumns+` FROM migration_jobs`+where+` ORDER BY updated_at DESC, id DESC LIMIT ? OFFSET ?`,
		append(args, f.Limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	jobs := []*Job{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, 0, err
		}
		jobs = append(jobs, j)
	}
	return jobs, total, rows.Err()
}

// Domains returns the domain of every job in one of the statuses (removed
// jobs left out), sorted by name.
func (s *Store) Domains(statuses []string) ([]string, error) {
	if len(statuses) == 0 {
		return nil, nil
	}
	args := make([]any, len(statuses))
	for i, st := range statuses {
		args[i] = st
	}
	rows, err := s.db.Query(`SELECT domain FROM migration_jobs WHERE removed_at IS NULL AND status IN (?`+
		strings.Repeat(",?", len(statuses)-1)+`) ORDER BY domain`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Stats are the dashboard's counters.
type Stats struct {
	Total              int  `json:"total"`
	Pending            int  `json:"pending"`
	Queued             int  `json:"queued"`
	InProgress         int  `json:"inProgress"`
	Migrated           int  `json:"migrated"`
	Verified           int  `json:"verified"`
	VerificationFailed int  `json:"verificationFailed"`
	Failed             int  `json:"failed"`
	DNSManual          int  `json:"dnsManual"`
	MissingOrg         int  `json:"missingOrg"`
	SelectedPending    int  `json:"selectedPending"` // what Run batch would take
	CompletedNoDNS     int  `json:"completedNoDns"`
	ClosedFailed       int  `json:"closedFailed"`
	Paused             bool `json:"paused"`
	Running            int  `json:"running"`
	// NextNewSiteAt: when the next new CP4 project may be built (the
	// Let's Encrypt pace), nil when now.
	NextNewSiteAt *time.Time `json:"nextNewSiteAt,omitempty"`
}

func (s *Store) Stats() (Stats, error) {
	var st Stats
	rows, err := s.db.Query(`SELECT status, error_code, COUNT(*) FROM migration_jobs WHERE removed_at IS NULL GROUP BY status, error_code`)
	if err != nil {
		return st, err
	}
	defer rows.Close()
	for rows.Next() {
		var status, code string
		var n int
		if err := rows.Scan(&status, &code, &n); err != nil {
			return st, err
		}
		st.Total += n
		switch status {
		case Pending:
			st.Pending += n
		case Queued:
			st.Queued += n
		case Provisioning, MigratingData, Verifying, Repairing:
			st.InProgress += n
		case DNSUpdated:
			st.Migrated += n
		case CompletedNoDNS:
			st.CompletedNoDNS += n
		case Verified:
			st.Verified += n
		case VerificationFailed:
			st.VerificationFailed += n
		case DNSManualRequired:
			st.DNSManual += n
		case ClosedFailed:
			st.ClosedFailed += n
		case Failed:
			if code == CodeMissingOrg {
				st.MissingOrg += n
			} else {
				st.Failed += n
			}
		}
	}
	if err := rows.Err(); err != nil {
		return st, err
	}
	err = s.db.QueryRow(`SELECT COUNT(*) FROM migration_jobs WHERE status = 'PENDING' AND selected = 1 AND removed_at IS NULL`).Scan(&st.SelectedPending)
	return st, err
}

// ServerSummary counts a source server's jobs.
type ServerSummary struct {
	Server          string `json:"server"` // "" when the account's server is not known
	Total           int    `json:"total"`
	Selected        int    `json:"selected"`
	Pending         int    `json:"pending"`
	SelectedPending int    `json:"selectedPending"`
	InProgress      int    `json:"inProgress"`
	Migrated        int    `json:"migrated"`
	Waiting         int    `json:"waiting"` // VERIFIED or DNS_MANUAL_REQUIRED
	Errors          int    `json:"errors"`
	Failed          int    `json:"failed"` // FAILED with a cause a retry can get past: what "Retry failed" takes
	MissingOrg      int    `json:"missingOrg"`
	Closed          int    `json:"closed"` // CLOSED_FAILED: given up on by an operator
	Removed         int    `json:"removed"`
}

// finishedSQL lists the statuses after which nothing more happens to a job.
// The tick ("cleared for migration") means nothing there: it is taken off
// when a job gets there and cannot be put on again.
const finishedSQL = `('` + DNSUpdated + `', '` + CompletedNoDNS + `', '` + ClosedFailed + `')`

// Servers summarises jobs per source server.
func (s *Store) Servers() ([]ServerSummary, error) {
	rows, err := s.db.Query(`SELECT source_server, COUNT(*),
		SUM(selected = 1 AND status NOT IN ` + finishedSQL + `),
		SUM(status = 'PENDING'),
		SUM(status = 'PENDING' AND selected = 1),
		SUM(status IN ('QUEUED','PROVISIONING','MIGRATING_DATA','VERIFYING','REPAIRING')),
		SUM(status IN ('DNS_UPDATED', 'COMPLETED_NO_DNS')),
		SUM(status IN ('VERIFIED','DNS_MANUAL_REQUIRED')),
		SUM(status = 'VERIFICATION_FAILED' OR (status = 'FAILED' AND error_code <> 'MISSING_CP4_ORG')),
		SUM(status = 'FAILED' AND error_code = 'MISSING_CP4_ORG'),
		SUM(status = 'FAILED' AND error_code <> 'MISSING_CP4_ORG'),
		SUM(status = 'CLOSED_FAILED')
		FROM migration_jobs WHERE removed_at IS NULL GROUP BY source_server ORDER BY source_server = '', source_server`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ServerSummary{}
	for rows.Next() {
		var v ServerSummary
		if err := rows.Scan(&v.Server, &v.Total, &v.Selected, &v.Pending, &v.SelectedPending, &v.InProgress,
			&v.Migrated, &v.Waiting, &v.Errors, &v.MissingOrg, &v.Failed, &v.Closed); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	// Removed jobs per server, merged in (a server may have only removed ones).
	rrows, err := s.db.Query(`SELECT source_server, COUNT(*) FROM migration_jobs WHERE removed_at IS NOT NULL GROUP BY source_server`)
	if err != nil {
		return nil, err
	}
	defer rrows.Close()
	for rrows.Next() {
		var srv string
		var n int
		if err := rrows.Scan(&srv, &n); err != nil {
			return nil, err
		}
		found := false
		for i := range out {
			if out[i].Server == srv {
				out[i].Removed, found = n, true
			}
		}
		if !found {
			out = append(out, ServerSummary{Server: srv, Removed: n})
		}
	}
	return out, rrows.Err()
}

// SetRemoved takes jobs off the list (removed true) or puts them back.
// Removing also unselects them. Jobs a worker may be acting on (queued or
// mid-step) are left alone; returns how many changed.
func (s *Store) SetRemoved(removed bool, ids []int) (int, error) {
	if len(ids) == 0 {
		return 0, errors.New("no ids")
	}
	q := `UPDATE migration_jobs SET removed_at = NOW(), removed_reason = '` + ReasonOperator + `', selected = 0 WHERE removed_at IS NULL
		AND status NOT IN ('QUEUED', 'PROVISIONING', 'MIGRATING_DATA', 'VERIFYING', 'REPAIRING')`
	if !removed {
		q = `UPDATE migration_jobs SET removed_at = NULL, removed_reason = '' WHERE removed_at IS NOT NULL`
	}
	args := []any{}
	q += " AND id IN (?" + strings.Repeat(",?", len(ids)-1) + ")"
	for _, id := range ids {
		args = append(args, id)
	}
	res, err := s.db.Exec(q, args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// SetSkipDNS turns "leave DNS alone" on or off for jobs.
func (s *Store) SetSkipDNS(skip bool, ids []int) (int, error) {
	if len(ids) == 0 {
		return 0, errors.New("no ids")
	}
	args := []any{skip, skip}
	for _, id := range ids {
		args = append(args, id)
	}
	res, err := s.db.Exec(`UPDATE migration_jobs SET skip_dns = ? WHERE skip_dns <> ? AND id IN (?`+strings.Repeat(",?", len(ids)-1)+`)`, args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// SetSelected marks jobs as cleared (or not) for migration: the given ids,
// or with no ids every job on server ("-" = no server) whose status is in
// statuses (all statuses when empty). A finished job is
// never marked. Returns how many rows changed.
func (s *Store) SetSelected(selected bool, ids []int, server string, statuses []string) (int, error) {
	q := `UPDATE migration_jobs SET selected = ? WHERE selected <> ? AND removed_at IS NULL`
	args := []any{selected, selected}
	if selected {
		q += " AND status NOT IN " + finishedSQL
	}
	switch {
	case len(ids) > 0:
		q += " AND id IN (?" + strings.Repeat(",?", len(ids)-1) + ")"
		for _, id := range ids {
			args = append(args, id)
		}
	case server == "-":
		q += " AND source_server = ''"
	case server != "":
		q += " AND source_server = ?"
		args = append(args, server)
	default:
		return 0, errors.New("give ids or a server")
	}
	if len(statuses) > 0 {
		q += " AND status IN (?" + strings.Repeat(",?", len(statuses)-1) + ")"
		for _, st := range statuses {
			args = append(args, st)
		}
	}
	res, err := s.db.Exec(q, args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// Discovered is one account as the discovery query returns it.
type Discovered struct {
	HostingID         int
	Domain            string
	ClientID          int
	CPanelUser        string
	SourceServer      string
	CP4OrganisationID int
	ClientName        string
	ClientEmail       string
	ClientLanguage    string
}

// Upsert records a discovered account. A new account without a CP4
// organisation is recorded as failed with MISSING_CP4_ORG; one that was
// failed for that reason goes back to PENDING once it has one. Jobs past
// PENDING keep their status. Returns whether the row was inserted, changed
// or left as it was.
func (s *Store) Upsert(d Discovered) (inserted, changed bool, err error) {
	status, step, code, msg := Pending, "", "", ""
	if d.CP4OrganisationID == 0 {
		status, step, code = Failed, StepDiscover, CodeMissingOrg
		msg = fmt.Sprintf("client %d has no CP4 organisation in xenius_level27_clientid", d.ClientID)
	}
	res, err := s.db.Exec(`INSERT INTO migration_jobs
		(hosting_id, domain, client_id, client_name, client_email, client_language, cpanel_user, source_server, cp4_organisation_id,
		 status, failed_step, error_code, error_message)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON DUPLICATE KEY UPDATE
		 domain = VALUES(domain), client_id = VALUES(client_id), client_name = VALUES(client_name),
		 client_email = VALUES(client_email), client_language = VALUES(client_language), cpanel_user = VALUES(cpanel_user),
		 source_server = IF(VALUES(source_server) = '', source_server, VALUES(source_server)),
		 status        = IF(error_code = 'MISSING_CP4_ORG' AND VALUES(cp4_organisation_id) IS NOT NULL, 'PENDING', status),
		 failed_step   = IF(error_code = 'MISSING_CP4_ORG' AND VALUES(cp4_organisation_id) IS NOT NULL, '', failed_step),
		 error_message = IF(error_code = 'MISSING_CP4_ORG' AND VALUES(cp4_organisation_id) IS NOT NULL, NULL, error_message),
		 error_code    = IF(error_code = 'MISSING_CP4_ORG' AND VALUES(cp4_organisation_id) IS NOT NULL, '', error_code),
		 cp4_organisation_id = COALESCE(VALUES(cp4_organisation_id), cp4_organisation_id)`,
		d.HostingID, d.Domain, d.ClientID, d.ClientName, d.ClientEmail, d.ClientLanguage, d.CPanelUser, d.SourceServer,
		nullInt(&d.CP4OrganisationID), status, step, code, nullStr(msg))
	if err != nil {
		return false, false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, n == 2, nil // MySQL: 1 = inserted, 2 = updated, 0 = unchanged
}

// LegacyExpiration is the date the account is paid until on the legacy
// platform (tblsharedhosting.expiration_date, in the same database). ok is
// false when the account has none.
func (s *Store) LegacyExpiration(hostingID int) (date time.Time, ok bool, err error) {
	var v sql.NullString
	err = s.db.QueryRow(`SELECT expiration_date FROM tblsharedhosting WHERE id = ?`, hostingID).Scan(&v)
	if err == sql.ErrNoRows {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	if len(v.String) < 10 {
		return time.Time{}, false, nil
	}
	date, err = time.Parse("2006-01-02", v.String[:10])
	if err != nil || date.Year() < 2000 {
		return time.Time{}, false, nil // 0000-00-00 and the like
	}
	return date, true, nil
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// Save writes every field a step may change.
func (s *Store) Save(j *Job) error {
	ns, _ := json.Marshal(j.Nameservers)
	tgt, _ := json.Marshal(j.Target)
	var isX any
	if j.IsXeniusNS != nil {
		isX = *j.IsXeniusNS
	}
	var score any
	if j.DiffScore != nil {
		score = *j.DiffScore
	}
	var completed any
	if j.CompletedAt != nil {
		completed = *j.CompletedAt
	}
	_, err := s.db.Exec(`UPDATE migration_jobs SET
		source_server = ?, cp4_project_id = ?, cp4_website_id = ?, cp4_demo_url = ?, target_server_ip = ?,
		status = ?, next_step = ?, failed_step = ?, error_code = ?, error_message = ?,
		nameservers_json = ?, is_xenius_ns = ?, diff_score = ?, verification_notes = ?, diff_preview = ?,
		attempts = ?, target_json = ?, completed_at = ?,
		selected = IF(? IN `+finishedSQL+`, 0, selected)
		WHERE id = ?`,
		j.SourceServer, nullInt(j.CP4ProjectID), nullInt(j.CP4WebsiteID), j.CP4DemoURL, j.TargetServerIP,
		j.Status, j.NextStep, j.FailedStep, j.ErrorCode, nullStr(validText(j.ErrorMessage)),
		string(ns), isX, score, nullStr(validText(j.VerificationNotes)), nullStr(validText(j.DiffPreview)),
		j.Attempts, string(tgt), completed, j.Status, j.ID)
	return err
}

// validText replaces bytes that are not UTF-8 (a page in Latin-1 quoted in
// a diff or a note) with U+FFFD: the database refuses them, and the failed
// save would leave the job in its running status.
func validText(s string) string {
	return strings.ToValidUTF8(s, "\uFFFD")
}

// SaveTarget stores only a job's target (what was built in CP4 and the
// account report), leaving its status alone: for work that runs next to
// the queue and the operator.
func (s *Store) SaveTarget(id int, t Target) error {
	tgt, _ := json.Marshal(t)
	_, err := s.db.Exec(`UPDATE migration_jobs SET target_json = ? WHERE id = ?`, string(tgt), id)
	return err
}

// Transition changes a job's status only when it is in one of from; it
// reports whether it did. Used for operator actions that race the worker.
func (s *Store) Transition(id int, from []string, to, nextStep string) (bool, error) {
	args := []any{to, nextStep, id}
	for _, f := range from {
		args = append(args, f)
	}
	res, err := s.db.Exec(`UPDATE migration_jobs SET status = ?, next_step = ?, failed_step = '', error_code = '', error_message = NULL
		WHERE id = ? AND removed_at IS NULL AND status IN (?`+strings.Repeat(",?", len(from)-1)+`)`, args...)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// Closable are the statuses an operator may close as failed: everything a
// worker is not acting on and that is not live on CP4.
var Closable = []string{Pending, Failed, VerificationFailed, Verified, DNSManualRequired}

// Close ends a job as CLOSED_FAILED with the operator's reason. The step it
// stopped in is kept. It reports whether the job was in a closable status.
func (s *Store) Close(id int, reason string) (bool, error) {
	args := []any{ClosedFailed, CodeClosed, reason, id}
	for _, f := range Closable {
		args = append(args, f)
	}
	res, err := s.db.Exec(`UPDATE migration_jobs SET status = ?, error_code = ?, error_message = ?, selected = 0
		WHERE id = ? AND removed_at IS NULL AND status IN (?`+strings.Repeat(",?", len(Closable)-1)+`)`, args...)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// Reopen turns a closed job into an ordinary failed one, which can be
// retried again.
func (s *Store) Reopen(id int) (bool, error) {
	res, err := s.db.Exec(`UPDATE migration_jobs SET status = ?, error_code = '',
		error_message = CONCAT('Reopened by an operator. It was closed as failed: ', COALESCE(error_message, ''))
		WHERE id = ? AND removed_at IS NULL AND status = ?`, Failed, id, ClosedFailed)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// MarkDNSDone records that DNS was moved outside the DNS step: by the
// operator's word, or seen by the DNS watch.
func (s *Store) MarkDNSDone(id int) (bool, error) {
	res, err := s.db.Exec(`UPDATE migration_jobs SET status = 'DNS_UPDATED', next_step = 'DONE', failed_step = '',
		error_code = '', error_message = NULL, completed_at = NOW(), selected = 0
		WHERE id = ? AND removed_at IS NULL AND (status IN ('DNS_MANUAL_REQUIRED', 'VERIFIED') OR (status = 'FAILED' AND next_step = 'DNS'))`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// QueuePending moves up to limit selected PENDING jobs (or the given ids, when they
// are PENDING) to QUEUED, oldest first.
func (s *Store) QueuePending(limit int, ids []int) (int, error) {
	q := `UPDATE migration_jobs SET status = 'QUEUED', next_step = 'PROVISION' WHERE status = 'PENDING' AND selected = 1 AND removed_at IS NULL`
	var args []any
	if len(ids) > 0 {
		q += " AND id IN (?" + strings.Repeat(",?", len(ids)-1) + ")"
		for _, id := range ids {
			args = append(args, id)
		}
	}
	q += " ORDER BY id"
	if limit > 0 {
		q += " LIMIT ?"
		args = append(args, limit)
	}
	res, err := s.db.Exec(q, args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// Claim takes the oldest QUEUED job for the worker, or returns nil.
func (s *Store) Claim(exclude map[int]bool, noNewSite bool) (*Job, error) {
	// noNewSite leaves the jobs that would build a new CP4 project in the
	// queue (the Let's Encrypt pace of the worker's newsite.go).
	rows, err := s.db.Query(`SELECT id FROM migration_jobs WHERE status = 'QUEUED' AND removed_at IS NULL
		AND NOT (? AND cp4_project_id IS NULL AND next_step IN ('', 'DISCOVER', 'PROVISION', 'DONE'))
		ORDER BY updated_at, id LIMIT 50`, noNewSite)
	if err != nil {
		return nil, err
	}
	var ids []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	for _, id := range ids {
		if exclude[id] {
			continue
		}
		res, err := s.db.Exec(`UPDATE migration_jobs SET status = 'PROVISIONING', attempts = attempts + 1 WHERE id = ? AND status = 'QUEUED'`, id)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			return s.Get(id)
		}
	}
	return nil, nil
}

// ClaimID takes the job id for the worker when it is QUEUED. queued tells
// a job that is no longer in the queue (nothing to wait for) from one the
// new-site pace holds back for now (noNewSite, as in Claim).
func (s *Store) ClaimID(id int, noNewSite bool) (job *Job, queued bool, err error) {
	res, err := s.db.Exec(`UPDATE migration_jobs SET status = 'PROVISIONING', attempts = attempts + 1
		WHERE id = ? AND status = 'QUEUED' AND removed_at IS NULL
		AND NOT (? AND cp4_project_id IS NULL AND next_step IN ('', 'DISCOVER', 'PROVISION', 'DONE'))`, id, noNewSite)
	if err != nil {
		return nil, false, err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		j, err := s.Get(id)
		return j, true, err
	}
	var status string
	if err := s.db.QueryRow(`SELECT status FROM migration_jobs WHERE id = ? AND removed_at IS NULL`, id).Scan(&status); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return nil, status == Queued, nil
}

// LastEventLike is when the newest job log line matching the LIKE pattern
// was written, zero when there is none.
func (s *Store) LastEventLike(pattern string) (time.Time, error) {
	var t sql.NullTime
	if err := s.db.QueryRow(`SELECT MAX(created_at) FROM migration_job_events WHERE message LIKE ?`, pattern).Scan(&t); err != nil {
		return time.Time{}, err
	}
	return t.Time, nil
}

// RequeueInterrupted puts jobs a previous run left mid-step back in the
// queue. Every step is safe to run again.
func (s *Store) RequeueInterrupted() (int, error) {
	res, err := s.db.Exec(`UPDATE migration_jobs SET status = 'QUEUED' WHERE status IN ('PROVISIONING', 'MIGRATING_DATA', 'VERIFYING', 'REPAIRING')`)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// AddEvent appends to a job's log.
func (s *Store) AddEvent(jobID int, level, step, msg string) error {
	_, err := s.db.Exec(`INSERT INTO migration_job_events (job_id, level, step, message) VALUES (?, ?, ?, ?)`, jobID, level, step, msg)
	return err
}

// Events returns a job's log, oldest first (the last 1000 lines).
func (s *Store) Events(jobID int) ([]Event, error) {
	rows, err := s.db.Query(`SELECT id, job_id, level, step, message, created_at FROM
		(SELECT * FROM migration_job_events WHERE job_id = ? ORDER BY id DESC LIMIT 1000) e ORDER BY id`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.ID, &e.JobID, &e.Level, &e.Step, &e.Message, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Why a job was removed from the list.
const (
	ReasonOperator = "removed by an operator"
	ReasonInactive = "no longer active on the legacy platform"
	ReasonExcluded = "hosting package excluded from the migration (filter.exclude_package_ids)"
)

// Reconciled counts what ReconcileActive did.
type Reconciled struct {
	Removed  int // inactive, nothing done in CP4 yet: taken off the list
	Restored int // removed for being inactive, active again: back on the list
	Kept     int // inactive but already (partly) migrated: left on the list
	Excluded int // excluded package, nothing done in CP4 yet: taken off the list
}

// untouched reports whether a job has done nothing in CP4 yet: pending, or
// failed only because the client had no CP4 organisation.
func untouched(status, failedStep string) bool {
	return status == Pending || (status == Failed && failedStep == StepDiscover)
}

// ReconcileActive compares the list with the accounts that are active on
// the legacy platform (by hosting id). Inactive accounts that were never
// started are removed; inactive ones that were (partly) migrated stay and
// get a warning in their log, once — terminating the old account after a
// migration is expected. Accounts removed for being inactive that are
// active again come back. Accounts an operator removed are left alone.
//
// excluded are the active accounts the config keeps out of the migration
// (their hosting package). They are treated the same way under their own
// reason: removed when never started, kept with a warning when started,
// back on the list once the exclusion is lifted.
func (s *Store) ReconcileActive(active, excluded map[int]bool) (Reconciled, error) {
	var r Reconciled
	// A mail migration counts as started too: an account with only mail
	// has a website job that stays PENDING.
	rows, err := s.db.Query(`SELECT j.id, j.hosting_id, j.status, j.failed_step, j.removed_at IS NOT NULL, j.removed_reason,
			COALESCE(mj.status, 'MAIL_PENDING') <> 'MAIL_PENDING' OR COALESCE(mj.phase, '') NOT IN ('', 'STOPPED', 'ROLLED_BACK')
		FROM migration_jobs j LEFT JOIN migration_mail_jobs mj ON mj.job_id = j.id`)
	if err != nil {
		return r, err
	}
	type row struct {
		id, hosting       int
		status, step, why string
		removed, mail     bool
	}
	var all []row
	for rows.Next() {
		var x row
		if err := rows.Scan(&x.id, &x.hosting, &x.status, &x.step, &x.removed, &x.why, &x.mail); err != nil {
			rows.Close()
			return r, err
		}
		all = append(all, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return r, err
	}
	for _, x := range all {
		gone := !active[x.hosting]
		out := gone || excluded[x.hosting]
		reason := ReasonInactive
		if !gone {
			reason = ReasonExcluded
		}
		warning := reason + "; kept on the list because its migration has started"
		switch {
		case !x.removed && out && untouched(x.status, x.step) && !x.mail:
			res, err := s.db.Exec(`UPDATE migration_jobs SET removed_at = NOW(), removed_reason = ?, selected = 0
				WHERE id = ? AND removed_at IS NULL AND (status = 'PENDING' OR (status = 'FAILED' AND failed_step = 'DISCOVER'))`,
				reason, x.id)
			if err != nil {
				return r, err
			}
			if n, _ := res.RowsAffected(); n == 1 {
				if gone {
					r.Removed++
				} else {
					r.Excluded++
				}
				_ = s.AddEvent(x.id, "info", StepDiscover, reason+": removed from the list")
			}
		case !x.removed && out:
			if gone {
				r.Kept++
			}
			var n int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM migration_job_events WHERE job_id = ? AND message = ?`, x.id, warning).Scan(&n); err != nil {
				return r, err
			}
			if n == 0 {
				_ = s.AddEvent(x.id, "warn", StepDiscover, warning)
			}
		case x.removed && (x.why == ReasonInactive || x.why == ReasonExcluded) && !out:
			if _, err := s.db.Exec(`UPDATE migration_jobs SET removed_at = NULL, removed_reason = '' WHERE id = ?`, x.id); err != nil {
				return r, err
			}
			r.Restored++
			note := "active again on the legacy platform: back on the list"
			if x.why == ReasonExcluded {
				note = "hosting package no longer excluded: back on the list"
			}
			_ = s.AddEvent(x.id, "info", StepDiscover, note)
		}
	}
	return r, nil
}

// MarkDNSEmailSent records that the customer was mailed to change DNS.
func (s *Store) MarkDNSEmailSent(id int, to string) error {
	_, err := s.db.Exec(`UPDATE migration_jobs SET dns_email_sent_at = UTC_TIMESTAMP(), dns_email_to = ? WHERE id = ?`, to, id)
	return err
}

// CountDNSReminder records a reminder of the "change your DNS" mail.
func (s *Store) CountDNSReminder(id int, at time.Time) error {
	_, err := s.db.Exec(`UPDATE migration_jobs SET dns_reminders = dns_reminders + 1, dns_reminder_at = ? WHERE id = ?`, at.UTC(), id)
	return err
}

// MarkMigratedEmailSent records that the customer was told the migration
// is finished.
func (s *Store) MarkMigratedEmailSent(id int, to string) error {
	_, err := s.db.Exec(`UPDATE migration_jobs SET migrated_email_sent_at = UTC_TIMESTAMP(), migrated_email_to = ? WHERE id = ?`, to, id)
	return err
}

// MarkDNSTicket records the help desk ticket opened for the DNS change.
func (s *Store) MarkDNSTicket(id, ticketID int, number string) error {
	_, err := s.db.Exec(`UPDATE migration_jobs SET dns_ticket_id = ?, dns_ticket_number = ? WHERE id = ?`, ticketID, number, id)
	return err
}

// ReclassifyNS applies isXenius to the nameservers recorded per job and
// updates is_xenius_ns where the answer changed (after the Xenius
// nameserver list or rule changed). A job waiting on the customer
// (DNS_MANUAL_REQUIRED) whose domain now counts as Xenius' goes back to
// VERIFIED, where DNS can be updated in CP4. Returns the jobs changed.
func (s *Store) ReclassifyNS(isXenius func(ns []string) bool) (int, error) {
	rows, err := s.db.Query(`SELECT id, nameservers_json, is_xenius_ns, status FROM migration_jobs
		WHERE nameservers_json IS NOT NULL AND nameservers_json NOT IN ('', 'null', '[]')`)
	if err != nil {
		return 0, err
	}
	type change struct {
		id     int
		x      bool
		status string
	}
	var changes []change
	for rows.Next() {
		var (
			id     int
			raw    string
			cur    sql.NullBool
			status string
		)
		if err := rows.Scan(&id, &raw, &cur, &status); err != nil {
			rows.Close()
			return 0, err
		}
		var ns []string
		if json.Unmarshal([]byte(raw), &ns) != nil || len(ns) == 0 {
			continue
		}
		x := isXenius(ns)
		if cur.Valid && cur.Bool == x {
			continue
		}
		changes = append(changes, change{id, x, status})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, c := range changes {
		if _, err := s.db.Exec(`UPDATE migration_jobs SET is_xenius_ns = ? WHERE id = ?`, c.x, c.id); err != nil {
			return 0, err
		}
		msg := "nameservers now count as external"
		if c.x {
			msg = "nameservers now count as Xenius': DNS can be updated in CP4"
			if c.status == DNSManualRequired {
				if _, err := s.db.Exec(`UPDATE migration_jobs SET status = ? WHERE id = ? AND status = ?`, Verified, c.id, DNSManualRequired); err != nil {
					return 0, err
				}
				msg += "; back to VERIFIED"
			}
		}
		_ = s.AddEvent(c.id, "info", "DNS", msg)
	}
	return len(changes), nil
}

// ClientContact is a hosting client's contact on the legacy platform.
type ClientContact struct {
	FirstName, LastName, Company, Email, Phone string
	Address, Zip, Town, Country, VAT           string
}

// ClientContactOf reads the contact discovery takes for a client (its main
// contact, else its first), from the legacy tables in the same database.
func (s *Store) ClientContactOf(clientID int) (ClientContact, error) {
	var c ClientContact
	err := s.db.QueryRow(`SELECT COALESCE(ct.first_name,''), COALESCE(ct.last_name,''), COALESCE(ct.company,''),
			COALESCE(NULLIF(ct.email,''), c.email, ''), COALESCE(ct.phone,''), COALESCE(ct.address,''), COALESCE(ct.postalcode,''),
			COALESCE(ct.town,''), COALESCE(ct.country,''), COALESCE(ct.vat,'')
		FROM tblclients c
		LEFT JOIN tblcontacts ct ON ct.id = COALESCE(c.contact_id, (SELECT MIN(x.id) FROM tblcontacts x WHERE x.client_id = c.id))
		WHERE c.id = ?`, clientID).Scan(&c.FirstName, &c.LastName, &c.Company, &c.Email, &c.Phone, &c.Address, &c.Zip, &c.Town, &c.Country, &c.VAT)
	for _, p := range []*string{&c.FirstName, &c.LastName, &c.Company, &c.Email, &c.Phone, &c.Address, &c.Zip, &c.Town, &c.Country, &c.VAT} {
		*p = strings.TrimSpace(*p)
	}
	return c, err
}
