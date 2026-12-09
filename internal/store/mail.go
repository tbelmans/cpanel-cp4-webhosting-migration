package store

import (
	"database/sql"
	"encoding/json"
	"time"
)

// The mailbox scan: what the cPanel servers say about the mailboxes of the
// accounts in the job list. It is read from the servers on request and kept
// here, so the dashboard does not log in on six servers for every view.

// MailDomainRow is the mailboxes of one domain of an account.
type MailDomainRow struct {
	Server     string `json:"server"`
	CPanelUser string `json:"cpanelUser"`
	Domain     string `json:"domain"`
	Mailboxes  int    `json:"mailboxes"`
	Suspended  int    `json:"suspended"` // of them: login suspended
	Unlimited  int    `json:"unlimited"` // of them: without a quota
	QuotaBytes int64  `json:"quotaBytes"`
	UsedBytes  int64  `json:"usedBytes"`
	// MXHere: the domain's MX points at this server, so its mail really is
	// delivered here. A domain whose mail goes elsewhere is kept for the
	// record but is not part of the list or the totals.
	MXHere bool `json:"mxHere"`
	// MX is where the domain's mail goes, for a person to read.
	MX        string    `json:"mx"`
	ScannedAt time.Time `json:"scannedAt"`
	// The hosting account the domain belongs to, when it is in the job list.
	JobID     int    `json:"jobId"`
	JobDomain string `json:"jobDomain"`
	JobStatus string `json:"jobStatus"`
}

// MailServerSummary is one server's totals from its last scan.
type MailServerSummary struct {
	Server     string `json:"server"`
	Accounts   int    `json:"accounts"` // accounts with at least one mailbox
	Domains    int    `json:"domains"`
	Mailboxes  int    `json:"mailboxes"`
	Suspended  int    `json:"suspended"`
	Unlimited  int    `json:"unlimited"`
	QuotaBytes int64  `json:"quotaBytes"`
	UsedBytes  int64  `json:"usedBytes"`
	// Left out of all of the above: domains with mailboxes here whose MX
	// points elsewhere, and their mailboxes.
	ElsewhereDomains   int `json:"elsewhereDomains"`
	ElsewhereMailboxes int `json:"elsewhereMailboxes"`
	// Moved: accounts whose mail domains have switched to CP4 (catching up
	// or done) and their mailboxes in CP4. CatchingUp of them still get
	// catch-up copies.
	MovedAccounts  int `json:"movedAccounts"`
	MovedMailboxes int `json:"movedMailboxes"`
	CatchingUp     int `json:"catchingUp"`
}

// MailScan is how a server's last scan went.
type MailScan struct {
	At      time.Time `json:"at"`
	Checked int       `json:"checked"` // accounts asked for
	Failed  int       `json:"failed"`  // accounts the server gave no answer for
	Error   string    `json:"error,omitempty"`
}

// The mail is migrated apart from the website: an account an operator
// took off the website list can still have mailboxes. Left out of the mail
// views are accounts no longer active on the legacy platform, and accounts
// whose hosting package is excluded from the migration (DNS Only).
const mailSkipped = `('` + ReasonInactive + `', '` + ReasonExcluded + `')`

// mailListed is the condition on migration_jobs for an account whose mail
// is looked at; jobListed is the same for the alias j.
const (
	mailListed = `(removed_at IS NULL OR removed_reason NOT IN ` + mailSkipped + `)`
	jobListed  = `(j.removed_at IS NULL OR j.removed_reason NOT IN ` + mailSkipped + `)`
)

// CPanelUsers are the cPanel users of the accounts on a server whose mail
// is looked at: the job list, and accounts an operator took off it (see
// mailListed).
func (s *Store) CPanelUsers(server string) ([]string, error) {
	rows, err := s.db.Query(`SELECT DISTINCT cpanel_user FROM migration_jobs
		WHERE `+mailListed+` AND source_server = ? AND cpanel_user <> '' ORDER BY cpanel_user`, server)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// ReplaceMailDomains stores a server's scan in place of its previous one.
func (s *Store) ReplaceMailDomains(server string, rows []MailDomainRow, at time.Time) error {
	return s.replaceRows(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM migration_mail_domains WHERE source_server = ?`, server); err != nil {
			return err
		}
		for _, r := range rows {
			if _, err := tx.Exec(`INSERT INTO migration_mail_domains
				(source_server, cpanel_user, domain, mailboxes, suspended, unlimited, quota_bytes, used_bytes, mx_here, mx, scanned_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				server, r.CPanelUser, r.Domain, r.Mailboxes, r.Suspended, r.Unlimited, r.QuotaBytes, r.UsedBytes, r.MXHere, clip(r.MX, 255), at); err != nil {
				return err
			}
		}
		return nil
	})
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// MailDomains lists a server's mail domains from its last scan, with the
// hosting account each belongs to. Domains whose MX points elsewhere are in
// it too (MXHere false).
func (s *Store) MailDomains(server string) ([]MailDomainRow, error) {
	rows, err := s.db.Query(`SELECT m.source_server, m.cpanel_user, m.domain, m.mailboxes, m.suspended, m.unlimited,
			m.quota_bytes, m.used_bytes, m.mx_here, m.mx, m.scanned_at, COALESCE(j.id, 0), COALESCE(j.domain, ''), COALESCE(j.status, '')
		FROM migration_mail_domains m
		LEFT JOIN migration_jobs j ON j.source_server = m.source_server AND j.cpanel_user = m.cpanel_user
			AND `+jobListed+`
		WHERE m.source_server = ? ORDER BY m.domain`, server)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MailDomainRow{}
	for rows.Next() {
		var r MailDomainRow
		if err := rows.Scan(&r.Server, &r.CPanelUser, &r.Domain, &r.Mailboxes, &r.Suspended, &r.Unlimited,
			&r.QuotaBytes, &r.UsedBytes, &r.MXHere, &r.MX, &r.ScannedAt, &r.JobID, &r.JobDomain, &r.JobStatus); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// MailSummaries are the totals per server.
func (s *Store) MailSummaries() (map[string]MailServerSummary, error) {
	rows, err := s.db.Query(`SELECT source_server,
			COUNT(DISTINCT IF(mx_here, cpanel_user, NULL)), COALESCE(SUM(mx_here), 0), COALESCE(SUM(IF(mx_here, mailboxes, 0)), 0),
			COALESCE(SUM(IF(mx_here, suspended, 0)), 0), COALESCE(SUM(IF(mx_here, unlimited, 0)), 0),
			COALESCE(SUM(IF(mx_here, quota_bytes, 0)), 0), COALESCE(SUM(IF(mx_here, used_bytes, 0)), 0),
			COALESCE(SUM(NOT mx_here), 0), COALESCE(SUM(IF(mx_here, 0, mailboxes)), 0)
		FROM migration_mail_domains GROUP BY source_server`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]MailServerSummary{}
	for rows.Next() {
		var v MailServerSummary
		if err := rows.Scan(&v.Server, &v.Accounts, &v.Domains, &v.Mailboxes, &v.Suspended, &v.Unlimited, &v.QuotaBytes, &v.UsedBytes,
			&v.ElsewhereDomains, &v.ElsewhereMailboxes); err != nil {
			return nil, err
		}
		out[v.Server] = v
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	moved, err := s.db.Query(`SELECT j.source_server, COUNT(*), COALESCE(SUM(mj.phase = ?), 0), COALESCE(SUM(b.n), 0)
		FROM migration_mail_jobs mj
		JOIN migration_jobs j ON j.id = mj.job_id
		LEFT JOIN (SELECT job_id, COUNT(*) AS n FROM migration_mailboxes WHERE status = ? GROUP BY job_id) b ON b.job_id = mj.job_id
		WHERE mj.phase IN (?, ?) AND `+jobListed+`
		GROUP BY j.source_server`, MoveCatchingUp, ItemCreated, MoveCatchingUp, MoveMoved)
	if err != nil {
		return nil, err
	}
	defer moved.Close()
	for moved.Next() {
		var server string
		var accounts, catching, boxes int
		if err := moved.Scan(&server, &accounts, &catching, &boxes); err != nil {
			return nil, err
		}
		v := out[server]
		v.Server, v.MovedAccounts, v.CatchingUp, v.MovedMailboxes = server, accounts, catching, boxes
		out[server] = v
	}
	return out, moved.Err()
}

func mailScanKey(server string) string { return "mail_scan:" + server }

// SetMailScan records how a server's scan went.
func (s *Store) SetMailScan(server string, m MailScan) error {
	// The settings table holds 255 characters.
	if r := []rune(m.Error); len(r) > 120 {
		m.Error = string(r[:120]) + "…"
	}
	m.At = m.At.UTC().Truncate(time.Second)
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return s.SetSetting(mailScanKey(server), string(b))
}

// MailScanOf returns a server's last scan; ok is false when it never ran.
func (s *Store) MailScanOf(server string) (m MailScan, ok bool, err error) {
	v, ok, err := s.Setting(mailScanKey(server))
	if err != nil || !ok {
		return m, false, err
	}
	if json.Unmarshal([]byte(v), &m) != nil {
		return m, false, nil
	}
	return m, true, nil
}
