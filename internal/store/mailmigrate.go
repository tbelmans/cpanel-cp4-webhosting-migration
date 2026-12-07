package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// The mail migration (part 1): per hosting account, the mailboxes and
// forwarders of its mail domains are created in CP4, and every mailbox's
// password hash goes into the hash file of its cPanel server. Its state is
// kept apart from the website's: migration_mail_jobs holds one row per
// account, migration_mailboxes and migration_mail_forwarders one per
// address. Password hashes are never stored here.

// Mail statuses.
const (
	MailPending      = "MAIL_PENDING"
	MailQueued       = "MAIL_QUEUED"
	MailProvisioning = "MAIL_PROVISIONING"
	MailProvisioned  = "MAIL_PROVISIONED"
	MailFailed       = "MAIL_FAILED"
)

// StepMail is the step name of the mail migration's log lines.
const StepMail = "MAIL"

// Copy statuses (parts 2 and 3: the mail copied to the mail server and
// counted on both sides), of an account and of a mailbox. "" is never.
const (
	CopyQueued  = "queued"
	CopyRunning = "copying"
	CopyDone    = "copied"  // every folder has as many messages on both sides
	CopyDiffers = "differs" // copied, but some folder's count differs
	CopyFailed  = "failed"
)

// Statuses of a mailbox or forwarder row.
const (
	ItemPending = "pending" // not in CP4 yet
	ItemCreated = "created" // in CP4
	ItemFailed  = "failed"  // CP4 refused it, or creating it failed
	ItemSkipped = "skipped" // not taken along (see the note)
)

const mailJobsSchema = `CREATE TABLE IF NOT EXISTS migration_mail_jobs (
	job_id        INT UNSIGNED NOT NULL,
	status        VARCHAR(32)  NOT NULL DEFAULT 'MAIL_PENDING',
	error_message TEXT         NULL,
	report_json   MEDIUMTEXT   NULL,
	queued_at     DATETIME     NULL,
	finished_at   DATETIME     NULL,
	copy_status   VARCHAR(16)  NOT NULL DEFAULT '',
	copy_error    TEXT         NULL,
	copy_queued_at   DATETIME  NULL,
	copy_finished_at DATETIME  NULL,
	updated_at    DATETIME     NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
	PRIMARY KEY (job_id),
	KEY ix_status (status),
	KEY ix_copy (copy_status)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`

const mailboxesSchema = `CREATE TABLE IF NOT EXISTS migration_mailboxes (
	job_id           INT UNSIGNED NOT NULL,
	address          VARCHAR(255) NOT NULL,
	domain           VARCHAR(255) NOT NULL,
	quota_bytes      BIGINT UNSIGNED NOT NULL DEFAULT 0,
	unlimited        TINYINT(1)   NOT NULL DEFAULT 0,
	used_bytes       BIGINT UNSIGNED NOT NULL DEFAULT 0,
	suspended        TINYINT(1)   NOT NULL DEFAULT 0,
	hash_kind        VARCHAR(16)  NOT NULL DEFAULT '',
	autoresponder    TINYINT(1)   NOT NULL DEFAULT 0,
	on_cpanel        TINYINT(1)   NOT NULL DEFAULT 1,
	cp4_mailgroup_id INT UNSIGNED NOT NULL DEFAULT 0,
	cp4_mailbox_id   INT UNSIGNED NOT NULL DEFAULT 0,
	cp4_username     VARCHAR(64)  NOT NULL DEFAULT '',
	cp4_quota_mb     INT          NOT NULL DEFAULT 0,
	cp4_status       VARCHAR(32)  NOT NULL DEFAULT '',
	status           VARCHAR(16)  NOT NULL DEFAULT 'pending',
	note             TEXT         NULL,
	mail_server      VARCHAR(255) NOT NULL DEFAULT '',
	copy_status      VARCHAR(16)  NOT NULL DEFAULT '',
	copy_note        TEXT         NULL,
	src_messages     INT UNSIGNED NOT NULL DEFAULT 0,
	dst_messages     INT UNSIGNED NOT NULL DEFAULT 0,
	src_bytes        BIGINT UNSIGNED NOT NULL DEFAULT 0,
	dst_bytes        BIGINT UNSIGNED NOT NULL DEFAULT 0,
	copied_at        DATETIME     NULL,
	handover_at      DATETIME     NULL,
	handover_note    VARCHAR(500) NOT NULL DEFAULT '',
	updated_at       DATETIME     NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
	PRIMARY KEY (job_id, address)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`

const mailForwardersSchema = `CREATE TABLE IF NOT EXISTS migration_mail_forwarders (
	job_id           INT UNSIGNED NOT NULL,
	address          VARCHAR(255) NOT NULL,
	destinations     TEXT         NOT NULL,
	keep_copy        TINYINT(1)   NOT NULL DEFAULT 0,
	on_cpanel        TINYINT(1)   NOT NULL DEFAULT 1,
	cp4_mailgroup_id INT UNSIGNED NOT NULL DEFAULT 0,
	status           VARCHAR(16)  NOT NULL DEFAULT 'pending',
	note             TEXT         NULL,
	updated_at       DATETIME     NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
	PRIMARY KEY (job_id, address)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`

// mailSSHSchema holds the last check of each cPanel server's login on each
// CP4 mail server its accounts' mailboxes are on.
const mailSSHSchema = `CREATE TABLE IF NOT EXISTS migration_mail_ssh (
	source_server VARCHAR(64)  NOT NULL,
	mail_host     VARCHAR(255) NOT NULL,
	ok            TINYINT(1)   NOT NULL DEFAULT 0,
	problem       VARCHAR(16)  NOT NULL DEFAULT '',
	message       TEXT         NULL,
	checked_at    DATETIME     NOT NULL,
	PRIMARY KEY (source_server, mail_host)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`

// MailSSH is the last check of a cPanel server's login on a mail server.
type MailSSH struct {
	Server   string `json:"server"`
	MailHost string `json:"mailHost"`
	OK       bool   `json:"ok"`
	// Problem is what is wrong (source.SSHDenied, …); Message says it for
	// a person, with what to do.
	Problem   string    `json:"problem"`
	Message   string    `json:"message"`
	CheckedAt time.Time `json:"checkedAt"`
	// Mailboxes of the server's accounts on that mail server.
	Mailboxes int `json:"mailboxes"`
}

// SetMailSSH stores a check.
func (s *Store) SetMailSSH(c MailSSH) error {
	_, err := s.db.Exec(`INSERT INTO migration_mail_ssh (source_server, mail_host, ok, problem, message, checked_at) VALUES (?, ?, ?, ?, ?, ?)
		ON DUPLICATE KEY UPDATE ok = VALUES(ok), problem = VALUES(problem), message = VALUES(message), checked_at = VALUES(checked_at)`,
		c.Server, clip(c.MailHost, 255), c.OK, clip(c.Problem, 16), nullStr(c.Message), c.CheckedAt.UTC())
	return err
}

// MailSSHPairs are the cPanel servers and the mail servers their accounts'
// mailboxes are on (for one cPanel server, or all with ""), with the last
// check of each pair when there is one.
func (s *Store) MailSSHPairs(server string) ([]MailSSH, error) {
	rows, err := s.db.Query(`SELECT p.source_server, p.mail_host, p.n, COALESCE(c.ok, 0), COALESCE(c.problem, ''), COALESCE(c.message, ''), c.checked_at
		FROM (SELECT j.source_server, b.mail_server AS mail_host, COUNT(*) AS n
			FROM migration_mailboxes b JOIN migration_jobs j ON j.id = b.job_id
			WHERE b.status = 'created' AND b.mail_server <> '' AND (? = '' OR j.source_server = ?)
			GROUP BY j.source_server, b.mail_server) p
		LEFT JOIN migration_mail_ssh c ON c.source_server = p.source_server AND c.mail_host = p.mail_host
		ORDER BY p.source_server, p.mail_host`, server, server)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MailSSH{}
	for rows.Next() {
		var c MailSSH
		var at sql.NullTime
		if err := rows.Scan(&c.Server, &c.MailHost, &c.Mailboxes, &c.OK, &c.Problem, &c.Message, &at); err != nil {
			return nil, err
		}
		if at.Valid {
			c.CheckedAt = at.Time
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// MailSSHOf is the last check of one pair; ok is false when there is none.
func (s *Store) MailSSHOf(server, host string) (c MailSSH, ok bool, err error) {
	var msg sql.NullString
	err = s.db.QueryRow(`SELECT source_server, mail_host, ok, problem, message, checked_at FROM migration_mail_ssh
		WHERE source_server = ? AND mail_host = ?`, server, host).Scan(&c.Server, &c.MailHost, &c.OK, &c.Problem, &msg, &c.CheckedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return c, false, nil
	}
	c.Message = msg.String
	return c, err == nil, err
}

// MailReport is what the last mail run found and did for an account,
// besides the mailboxes and forwarders themselves.
type MailReport struct {
	At time.Time `json:"at"`
	// DryRun: the run only read; nothing was created in CP4.
	DryRun bool `json:"dryRun"`
	// Domains is per mail domain where it ended up in CP4.
	Domains []MailReportDomain `json:"domains"`
	// MainMailMessages: messages in the cPanel account's own mailbox.
	MainMailMessages int `json:"mainMailMessages"`
	// Autoresponders that were taken along as out-of-office.
	Autoresponders []MailReportAutoresponder `json:"autoresponders"`
	// NeedsPerson is what the mail migration does not take along.
	NeedsPerson []string `json:"needsPerson"`
	// DNSChanges are mail records CP4 changed when a domain was linked to
	// a mailgroup, and that were put back.
	DNSChanges []string `json:"dnsChanges,omitempty"`
}

// MailReportDomain is where one mail domain went.
type MailReportDomain struct {
	Domain      string `json:"domain"`
	MailgroupID int    `json:"mailgroupId"`
	// OtherOrg is the CP4 organisation the domain belongs to when that is
	// not the account's: the domain was left out. An operator can choose
	// that organisation for the account's mail (SetMailOrg).
	OtherOrg     int    `json:"otherOrg,omitempty"`
	OtherOrgName string `json:"otherOrgName,omitempty"`
	// Linked: by this run; false when it was in the mailgroup already.
	Linked bool   `json:"linked"`
	Note   string `json:"note,omitempty"`
}

// MailReportAutoresponder is an autoresponder found on cPanel.
type MailReportAutoresponder struct {
	Address string `json:"address"`
	Subject string `json:"subject"`
	Active  bool   `json:"active"`
	Note    string `json:"note,omitempty"`
}

// MailJob is an account's mail migration.
type MailJob struct {
	JobID      int         `json:"jobId"`
	Status     string      `json:"status"`
	Error      string      `json:"error"`
	Report     *MailReport `json:"report"`
	QueuedAt   *time.Time  `json:"queuedAt"`
	FinishedAt *time.Time  `json:"finishedAt"`
	// The copy of the mail (parts 2 and 3).
	CopyStatus     string     `json:"copyStatus"`
	CopyError      string     `json:"copyError"`
	CopyQueuedAt   *time.Time `json:"copyQueuedAt"`
	CopyFinishedAt *time.Time `json:"copyFinishedAt"`
	UpdatedAt      *time.Time `json:"updatedAt"`
	// MailOrg is the CP4 organisation an operator chose for the account's
	// mail (0: the hosting client's).
	MailOrg int `json:"mailOrg"`
}

// MailboxRow is one mailbox of an account.
type MailboxRow struct {
	JobID         int    `json:"jobId"`
	Address       string `json:"address"`
	Domain        string `json:"domain"`
	QuotaBytes    int64  `json:"quotaBytes"`
	Unlimited     bool   `json:"unlimited"`
	UsedBytes     int64  `json:"usedBytes"`
	Suspended     bool   `json:"suspended"`
	HashKind      string `json:"hashKind"`
	Autoresponder bool   `json:"autoresponder"`
	// OnCPanel is false for a mailbox that was created in CP4 but no longer
	// exists on cPanel.
	OnCPanel       bool   `json:"onCpanel"`
	CP4MailgroupID int    `json:"cp4MailgroupId"`
	CP4MailboxID   int    `json:"cp4MailboxId"`
	CP4Username    string `json:"cp4Username"`
	CP4QuotaMB     int    `json:"cp4QuotaMb"`
	CP4Status      string `json:"cp4Status"`
	Status         string `json:"status"`
	Note           string `json:"note"`
	// The copy: the mail server it went to, how it went, and the messages
	// and bytes counted on both sides after it.
	MailServer  string     `json:"mailServer"`
	CopyStatus  string     `json:"copyStatus"`
	CopyNote    string     `json:"copyNote"`
	SrcMessages int        `json:"srcMessages"`
	DstMessages int        `json:"dstMessages"`
	SrcBytes    int64      `json:"srcBytes"`
	DstBytes    int64      `json:"dstBytes"`
	CopiedAt    *time.Time `json:"copiedAt"`
	// The handover message (contacts, calendars and signatures from
	// cPanel), put in the mailbox after the switch: when, and what it held
	// or why it failed. HandoverAt stays empty until it is done.
	HandoverAt   *time.Time `json:"handoverAt"`
	HandoverNote string     `json:"handoverNote"`
}

// ForwarderRow is one forwarder of an account.
type ForwarderRow struct {
	JobID          int      `json:"jobId"`
	Address        string   `json:"address"`
	Destinations   []string `json:"destinations"`
	KeepCopy       bool     `json:"keepCopy"`
	OnCPanel       bool     `json:"onCpanel"`
	CP4MailgroupID int      `json:"cp4MailgroupId"`
	Status         string   `json:"status"`
	Note           string   `json:"note"`
}

// MailAccount is a hosting account with mail on its cPanel server, for the
// list on the Mail page.
type MailAccount struct {
	JobID      int    `json:"jobId"`
	Domain     string `json:"domain"`
	CPanelUser string `json:"cpanelUser"`
	JobStatus  string `json:"jobStatus"`
	// HasProject: the website is in CP4 (its project made a mailgroup).
	HasProject bool `json:"hasProject"`
	// HasOrg: the client has a CP4 organisation, which the mailboxes need.
	HasOrg bool `json:"hasOrg"`
	// RemovedReason is why the account is off the website list ("" when it
	// is on it): its mail is migrated all the same.
	RemovedReason string   `json:"removedReason"`
	MailDomains   []string `json:"mailDomains"`
	Mailboxes     int      `json:"mailboxes"` // from the last mailbox scan
	UsedBytes     int64    `json:"usedBytes"`
	MailStatus    string   `json:"mailStatus"`
	MailError     string   `json:"mailError"`
	CopyStatus    string   `json:"copyStatus"`
	CopyError     string   `json:"copyError"`
	// The move: when it is planned and where it is.
	PlannedAt *time.Time `json:"plannedAt"`
	Phase     string     `json:"phase"`
	PhaseNote string     `json:"phaseNote"`
	// ActionMailAt is when a customer on their own DNS got the records to
	// set (the days waiting count from it), Reminders how many reminders
	// followed, Alert what an operator should look at.
	ActionMailAt *time.Time `json:"actionMailAt"`
	Reminders    int        `json:"reminders"`
	Alert        string     `json:"alert"`
	// Created and Failed count the mailbox rows.
	Created   int        `json:"created"`
	Failed    int        `json:"failed"`
	UpdatedAt *time.Time `json:"updatedAt"`
}

// MailAccounts lists the hosting accounts of a server with mail domains
// whose MX points at it, from the last mailbox scan.
func (s *Store) MailAccounts(server string) ([]MailAccount, error) {
	rows, err := s.db.Query(`SELECT j.id, j.domain, j.cpanel_user, j.status, j.cp4_project_id IS NOT NULL,
			j.cp4_organisation_id IS NOT NULL, IF(j.removed_at IS NULL, '', j.removed_reason),
			GROUP_CONCAT(m.domain ORDER BY m.domain SEPARATOR ' '), COALESCE(SUM(m.mailboxes), 0), COALESCE(SUM(m.used_bytes), 0),
			COALESCE(mj.status, 'MAIL_PENDING'), COALESCE(mj.error_message, ''), COALESCE(mj.copy_status, ''), COALESCE(mj.copy_error, ''),
			mj.planned_at, COALESCE(mj.phase, ''), COALESCE(mj.phase_note, ''), mj.updated_at,
			mj.action_mail_at, COALESCE(mj.reminders, 0), COALESCE(mj.alert, ''),
			(SELECT COUNT(*) FROM migration_mailboxes b WHERE b.job_id = j.id AND b.status = 'created'),
			(SELECT COUNT(*) FROM migration_mailboxes b WHERE b.job_id = j.id AND b.status = 'failed')
		FROM migration_jobs j
		JOIN migration_mail_domains m ON m.source_server = j.source_server AND m.cpanel_user = j.cpanel_user AND m.mx_here = 1
		LEFT JOIN migration_mail_jobs mj ON mj.job_id = j.id
		WHERE `+jobListed+` AND j.source_server = ?
		GROUP BY j.id, j.domain, j.cpanel_user, j.status, j.cp4_project_id, j.cp4_organisation_id, j.removed_at, j.removed_reason,
			mj.status, mj.error_message, mj.copy_status, mj.copy_error, mj.planned_at, mj.phase, mj.phase_note, mj.updated_at,
			mj.action_mail_at, mj.reminders, mj.alert
		ORDER BY j.domain`, server)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MailAccount{}
	for rows.Next() {
		var a MailAccount
		var domains string
		var updated, planned, action sql.NullTime
		if err := rows.Scan(&a.JobID, &a.Domain, &a.CPanelUser, &a.JobStatus, &a.HasProject, &a.HasOrg, &a.RemovedReason, &domains, &a.Mailboxes, &a.UsedBytes,
			&a.MailStatus, &a.MailError, &a.CopyStatus, &a.CopyError, &planned, &a.Phase, &a.PhaseNote, &updated,
			&action, &a.Reminders, &a.Alert, &a.Created, &a.Failed); err != nil {
			return nil, err
		}
		a.ActionMailAt = timePtr(action)
		a.MailDomains = strings.Fields(domains)
		a.PlannedAt = timePtr(planned)
		if updated.Valid {
			a.UpdatedAt = &updated.Time
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// AccountMailDomains are an account's mail domains whose MX points at its
// server, from the last mailbox scan.
func (s *Store) AccountMailDomains(server, user string) ([]string, error) {
	rows, err := s.db.Query(`SELECT domain FROM migration_mail_domains
		WHERE source_server = ? AND cpanel_user = ? AND mx_here = 1 ORDER BY domain`, server, user)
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

// GetMailJob returns an account's mail migration; a job that never had one
// gives a pending one.
func (s *Store) GetMailJob(jobID int) (*MailJob, error) {
	m := &MailJob{JobID: jobID, Status: MailPending}
	var errMsg, report, copyErr sql.NullString
	var queued, finished, updated, copyQueued, copyFinished sql.NullTime
	err := s.db.QueryRow(`SELECT status, error_message, report_json, queued_at, finished_at, copy_status, copy_error, copy_queued_at, copy_finished_at, updated_at, mail_org
		FROM migration_mail_jobs WHERE job_id = ?`, jobID).Scan(&m.Status, &errMsg, &report, &queued, &finished, &m.CopyStatus, &copyErr, &copyQueued, &copyFinished, &updated, &m.MailOrg)
	if errors.Is(err, sql.ErrNoRows) {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	m.Error, m.CopyError = errMsg.String, copyErr.String
	if report.String != "" {
		var r MailReport
		if json.Unmarshal([]byte(report.String), &r) == nil {
			m.Report = &r
		}
	}
	for _, p := range []struct {
		v  sql.NullTime
		to **time.Time
	}{{queued, &m.QueuedAt}, {finished, &m.FinishedAt}, {copyQueued, &m.CopyQueuedAt}, {copyFinished, &m.CopyFinishedAt}, {updated, &m.UpdatedAt}} {
		if p.v.Valid {
			t := p.v.Time
			*p.to = &t
		}
	}
	return m, nil
}

// QueueMail queues the mail migration of these jobs, unless it is queued
// or running already. It returns how many were queued.
func (s *Store) QueueMail(ids []int) (int, error) {
	n := 0
	for _, id := range ids {
		res, err := s.db.Exec(`INSERT INTO migration_mail_jobs (job_id, status, queued_at) VALUES (?, 'MAIL_QUEUED', UTC_TIMESTAMP())
			ON DUPLICATE KEY UPDATE
				queued_at = IF(status IN ('MAIL_QUEUED', 'MAIL_PROVISIONING'), queued_at, VALUES(queued_at)),
				status = IF(status IN ('MAIL_QUEUED', 'MAIL_PROVISIONING'), status, 'MAIL_QUEUED')`, id)
		if err != nil {
			return n, err
		}
		// MySQL counts 1 for an insert, 2 for a changed row, 0 for none.
		if c, _ := res.RowsAffected(); c > 0 {
			n++
		}
	}
	return n, nil
}

// ClaimMail takes the oldest queued mail migration and marks it running;
// nil when there is none.
func (s *Store) ClaimMail() (int, error) {
	rows, err := s.db.Query(`SELECT job_id FROM migration_mail_jobs WHERE status = 'MAIL_QUEUED' ORDER BY queued_at, job_id LIMIT 20`)
	if err != nil {
		return 0, err
	}
	var ids []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	for _, id := range ids {
		res, err := s.db.Exec(`UPDATE migration_mail_jobs SET status = 'MAIL_PROVISIONING' WHERE job_id = ? AND status = 'MAIL_QUEUED'`, id)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			return id, nil
		}
	}
	return 0, nil
}

// WaitMail puts a claimed mail migration back at the end of the queue,
// with why it waits.
func (s *Store) WaitMail(jobID int, why string) error {
	_, err := s.db.Exec(`UPDATE migration_mail_jobs SET status = 'MAIL_QUEUED', queued_at = UTC_TIMESTAMP(), error_message = ? WHERE job_id = ?`, nullStr(why), jobID)
	return err
}

// RequeueMailInterrupted puts mail runs a previous run left running back
// in the queue. Every part is safe to run again.
func (s *Store) RequeueMailInterrupted() (int, error) {
	res, err := s.db.Exec(`UPDATE migration_mail_jobs SET status = 'MAIL_QUEUED' WHERE status = 'MAIL_PROVISIONING'`)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// RequeueCopyInterrupted is RequeueMailInterrupted for copies: rsync
// carries on where it stopped.
func (s *Store) RequeueCopyInterrupted() (int, error) {
	res, err := s.db.Exec(`UPDATE migration_mail_jobs SET copy_status = 'queued' WHERE copy_status = 'copying'`)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// QueueCopy queues the mail copy of these accounts, unless it is queued or
// running already. It returns how many were queued.
func (s *Store) QueueCopy(ids []int) (int, error) {
	n := 0
	for _, id := range ids {
		res, err := s.db.Exec(`INSERT INTO migration_mail_jobs (job_id, copy_status, copy_queued_at) VALUES (?, 'queued', UTC_TIMESTAMP())
			ON DUPLICATE KEY UPDATE
				copy_queued_at = IF(copy_status IN ('queued', 'copying'), copy_queued_at, VALUES(copy_queued_at)),
				copy_status = IF(copy_status IN ('queued', 'copying'), copy_status, 'queued')`, id)
		if err != nil {
			return n, err
		}
		if c, _ := res.RowsAffected(); c > 0 {
			n++
		}
	}
	return n, nil
}

// ClaimCopy takes the oldest queued copy and marks it running; 0 when
// there is none.
func (s *Store) ClaimCopy() (int, error) {
	rows, err := s.db.Query(`SELECT job_id FROM migration_mail_jobs WHERE copy_status = 'queued' ORDER BY copy_queued_at, job_id LIMIT 20`)
	if err != nil {
		return 0, err
	}
	var ids []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	for _, id := range ids {
		res, err := s.db.Exec(`UPDATE migration_mail_jobs SET copy_status = 'copying' WHERE job_id = ? AND copy_status = 'queued'`, id)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			return id, nil
		}
	}
	return 0, nil
}

// FinishCopy records how an account's copy ended.
func (s *Store) FinishCopy(jobID int, status, errMsg string) error {
	_, err := s.db.Exec(`UPDATE migration_mail_jobs SET copy_status = ?, copy_error = ?, copy_finished_at = UTC_TIMESTAMP() WHERE job_id = ?`,
		status, nullStr(errMsg), jobID)
	return err
}

// UpdateMailboxCopy stores how a mailbox's copy went.
func (s *Store) UpdateMailboxCopy(m MailboxRow) error {
	_, err := s.db.Exec(`UPDATE migration_mailboxes SET mail_server = ?, copy_status = ?, copy_note = ?, src_messages = ?, dst_messages = ?,
			src_bytes = ?, dst_bytes = ?, copied_at = ? WHERE job_id = ? AND address = ?`,
		clip(m.MailServer, 255), m.CopyStatus, nullStr(m.CopyNote), m.SrcMessages, m.DstMessages, m.SrcBytes, m.DstBytes, m.CopiedAt, m.JobID, m.Address)
	return err
}

// SetMailboxGone marks a mailbox that no longer exists on cPanel (its
// Maildir is gone): it is not copied again.
func (s *Store) SetMailboxGone(jobID int, address, note string) error {
	_, err := s.db.Exec(`UPDATE migration_mailboxes SET on_cpanel = 0, copy_note = ? WHERE job_id = ? AND address = ?`, nullStr(note), jobID, address)
	return err
}

// SetHandover records the handover message of a mailbox: at is when it
// was done (nil while it still has to be tried again), note what it held
// or why it failed.
func (s *Store) SetHandover(jobID int, address string, at *time.Time, note string) error {
	_, err := s.db.Exec(`UPDATE migration_mailboxes SET handover_at = ?, handover_note = ? WHERE job_id = ? AND address = ?`,
		at, clip(note, 500), jobID, address)
	return err
}

// FinishMail records how an account's mail migration ended.
func (s *Store) FinishMail(jobID int, status, errMsg string, report *MailReport) error {
	var rep any
	if report != nil {
		b, err := json.Marshal(report)
		if err != nil {
			return err
		}
		rep = string(b)
	}
	_, err := s.db.Exec(`INSERT INTO migration_mail_jobs (job_id, status, error_message, report_json, finished_at)
		VALUES (?, ?, ?, ?, UTC_TIMESTAMP())
		ON DUPLICATE KEY UPDATE status = VALUES(status), error_message = VALUES(error_message),
			report_json = COALESCE(VALUES(report_json), report_json), finished_at = VALUES(finished_at)`,
		jobID, status, nullStr(errMsg), rep)
	return err
}

const mailboxColumns = `job_id, address, domain, quota_bytes, unlimited, used_bytes, suspended, hash_kind, autoresponder, on_cpanel,
	cp4_mailgroup_id, cp4_mailbox_id, cp4_username, cp4_quota_mb, cp4_status, status, COALESCE(note, ''),
	mail_server, copy_status, COALESCE(copy_note, ''), src_messages, dst_messages, src_bytes, dst_bytes, copied_at,
	handover_at, handover_note`

// Mailboxes lists an account's mailbox rows.
func (s *Store) Mailboxes(jobID int) ([]MailboxRow, error) {
	rows, err := s.db.Query(`SELECT `+mailboxColumns+` FROM migration_mailboxes WHERE job_id = ? ORDER BY domain, address`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MailboxRow{}
	for rows.Next() {
		var m MailboxRow
		var copied, handover sql.NullTime
		if err := rows.Scan(&m.JobID, &m.Address, &m.Domain, &m.QuotaBytes, &m.Unlimited, &m.UsedBytes, &m.Suspended, &m.HashKind, &m.Autoresponder, &m.OnCPanel,
			&m.CP4MailgroupID, &m.CP4MailboxID, &m.CP4Username, &m.CP4QuotaMB, &m.CP4Status, &m.Status, &m.Note,
			&m.MailServer, &m.CopyStatus, &m.CopyNote, &m.SrcMessages, &m.DstMessages, &m.SrcBytes, &m.DstBytes, &copied,
			&handover, &m.HandoverNote); err != nil {
			return nil, err
		}
		if copied.Valid {
			t := copied.Time
			m.CopiedAt = &t
		}
		if handover.Valid {
			t := handover.Time
			m.HandoverAt = &t
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// SyncMailboxes stores what cPanel has now: new mailboxes are added, known
// ones get the new quota, use and hash kind, and the CP4 side of a row is
// left as it is. A row whose mailbox left cPanel is removed when it never
// reached CP4, and marked OnCPanel false when it did.
func (s *Store) SyncMailboxes(jobID int, now []MailboxRow) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	seen := map[string]bool{}
	for _, m := range now {
		seen[m.Address] = true
		if _, err := tx.Exec(`INSERT INTO migration_mailboxes (job_id, address, domain, quota_bytes, unlimited, used_bytes, suspended, hash_kind, autoresponder, on_cpanel)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 1)
			ON DUPLICATE KEY UPDATE domain = VALUES(domain), quota_bytes = VALUES(quota_bytes), unlimited = VALUES(unlimited),
				used_bytes = VALUES(used_bytes), suspended = VALUES(suspended), hash_kind = VALUES(hash_kind),
				autoresponder = VALUES(autoresponder), on_cpanel = 1`,
			jobID, m.Address, m.Domain, m.QuotaBytes, m.Unlimited, m.UsedBytes, m.Suspended, m.HashKind, m.Autoresponder); err != nil {
			return err
		}
	}
	old, err := tx.Query(`SELECT address, status FROM migration_mailboxes WHERE job_id = ?`, jobID)
	if err != nil {
		return err
	}
	var gone, goneCreated []string
	for old.Next() {
		var a, st string
		if err := old.Scan(&a, &st); err != nil {
			old.Close()
			return err
		}
		if !seen[a] {
			if st == ItemCreated {
				goneCreated = append(goneCreated, a)
			} else {
				gone = append(gone, a)
			}
		}
	}
	old.Close()
	for _, a := range gone {
		if _, err := tx.Exec(`DELETE FROM migration_mailboxes WHERE job_id = ? AND address = ?`, jobID, a); err != nil {
			return err
		}
	}
	for _, a := range goneCreated {
		if _, err := tx.Exec(`UPDATE migration_mailboxes SET on_cpanel = 0 WHERE job_id = ? AND address = ?`, jobID, a); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// UpdateMailbox stores the CP4 side of a mailbox row and its status.
func (s *Store) UpdateMailbox(m MailboxRow) error {
	_, err := s.db.Exec(`UPDATE migration_mailboxes SET cp4_mailgroup_id = ?, cp4_mailbox_id = ?, cp4_username = ?, cp4_quota_mb = ?,
			cp4_status = ?, status = ?, note = ?, mail_server = IF(? = '', mail_server, ?) WHERE job_id = ? AND address = ?`,
		m.CP4MailgroupID, m.CP4MailboxID, clip(m.CP4Username, 64), m.CP4QuotaMB, clip(m.CP4Status, 32), m.Status, nullStr(m.Note),
		m.MailServer, clip(m.MailServer, 255), m.JobID, m.Address)
	return err
}

// MailForwarders lists an account's forwarder rows.
func (s *Store) MailForwarders(jobID int) ([]ForwarderRow, error) {
	rows, err := s.db.Query(`SELECT job_id, address, destinations, keep_copy, on_cpanel, cp4_mailgroup_id, status, COALESCE(note, '')
		FROM migration_mail_forwarders WHERE job_id = ? ORDER BY address`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ForwarderRow{}
	for rows.Next() {
		var f ForwarderRow
		var dest string
		if err := rows.Scan(&f.JobID, &f.Address, &dest, &f.KeepCopy, &f.OnCPanel, &f.CP4MailgroupID, &f.Status, &f.Note); err != nil {
			return nil, err
		}
		f.Destinations = strings.Split(dest, ",")
		out = append(out, f)
	}
	return out, rows.Err()
}

// SyncForwarders is SyncMailboxes for forwarders.
func (s *Store) SyncForwarders(jobID int, now []ForwarderRow) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	seen := map[string]bool{}
	for _, f := range now {
		seen[f.Address] = true
		if _, err := tx.Exec(`INSERT INTO migration_mail_forwarders (job_id, address, destinations, keep_copy, on_cpanel)
			VALUES (?, ?, ?, ?, 1)
			ON DUPLICATE KEY UPDATE destinations = VALUES(destinations), keep_copy = VALUES(keep_copy), on_cpanel = 1`,
			jobID, f.Address, strings.Join(f.Destinations, ","), f.KeepCopy); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE migration_mail_forwarders SET on_cpanel = 0 WHERE job_id = ?`+notIn("address", len(seen)), append([]any{jobID}, keys(seen)...)...); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM migration_mail_forwarders WHERE job_id = ? AND on_cpanel = 0 AND status <> 'created'`, jobID); err != nil {
		return err
	}
	return tx.Commit()
}

func notIn(col string, n int) string {
	if n == 0 {
		return ""
	}
	return " AND " + col + " NOT IN (?" + strings.Repeat(", ?", n-1) + ")"
}

func keys(m map[string]bool) []any {
	out := make([]any, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// UpdateForwarder stores the CP4 side of a forwarder row and its status.
func (s *Store) UpdateForwarder(f ForwarderRow) error {
	_, err := s.db.Exec(`UPDATE migration_mail_forwarders SET cp4_mailgroup_id = ?, status = ?, note = ? WHERE job_id = ? AND address = ?`,
		f.CP4MailgroupID, f.Status, nullStr(f.Note), f.JobID, f.Address)
	return err
}

// HashFileEntry is a mailbox that belongs in its server's hash file: it was
// created in CP4 and still exists on cPanel.
type HashFileEntry struct {
	CPanelUser string
	Address    string
	Domain     string
}

// HashFileEntries lists the mailboxes of a server's accounts that are in
// CP4 and still on cPanel.
func (s *Store) HashFileEntries(server string) ([]HashFileEntry, error) {
	rows, err := s.db.Query(`SELECT j.cpanel_user, b.address, b.domain FROM migration_mailboxes b
		JOIN migration_jobs j ON j.id = b.job_id
		WHERE j.source_server = ? AND b.status = 'created' AND b.on_cpanel = 1 ORDER BY b.address`, server)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HashFileEntry
	for rows.Next() {
		var e HashFileEntry
		if err := rows.Scan(&e.CPanelUser, &e.Address, &e.Domain); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// HashFile is how a server's hash file was last written. It holds counts
// only, never a hash.
type HashFile struct {
	// At is when the file's content last changed; CheckedAt when it was
	// last compared with cPanel (the file is only rewritten when it differs,
	// so a confirmation that it is loaded stays valid).
	At        time.Time `json:"at"`
	CheckedAt time.Time `json:"checkedAt"`
	Count     int       `json:"count"` // lines in the file
	// Left out: mailboxes in CP4 without a usable hash on cPanel (locked,
	// empty, or no shadow file).
	LeftOut int    `json:"leftOut"`
	Error   string `json:"error,omitempty"`
}

func hashFileKey(server string) string { return "mail_hashes:" + server }

// SetHashFile records how a server's hash file was written.
func (s *Store) SetHashFile(server string, h HashFile) error {
	if r := []rune(h.Error); len(r) > 80 {
		h.Error = string(r[:80]) + "…"
	}
	h.At = h.At.UTC().Truncate(time.Second)
	h.CheckedAt = h.CheckedAt.UTC().Truncate(time.Second)
	b, err := json.Marshal(h)
	if err != nil {
		return err
	}
	return s.SetSetting(hashFileKey(server), string(b))
}

// HashFileOf returns how a server's hash file was last written; ok is
// false when it never was.
func (s *Store) HashFileOf(server string) (h HashFile, ok bool, err error) {
	v, ok, err := s.Setting(hashFileKey(server))
	if err != nil || !ok {
		return h, false, err
	}
	if json.Unmarshal([]byte(v), &h) != nil {
		return h, false, nil
	}
	return h, true, nil
}

// SetMailOrg records the CP4 organisation an operator chose for an
// account's mail (0 resets it to the hosting client's).
func (s *Store) SetMailOrg(jobID, org int) error {
	_, err := s.db.Exec(`INSERT INTO migration_mail_jobs (job_id, mail_org) VALUES (?, ?)
		ON DUPLICATE KEY UPDATE mail_org = VALUES(mail_org)`, jobID, org)
	return err
}
