package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// The mail move: when an account's mail is planned to move, the switch of
// each mail domain to CP4, and the catch-up copies after it (see
// worker/mailswitch.go). It lives on migration_mail_jobs (the columns
// added in Open) and, per mail domain, in migration_mail_switch.

// Mail move phases (migration_mail_jobs.phase; "" is not planned).
const (
	MovePlanned    = "PLANNED"     // announced; waits for its date
	MoveWaiting    = "WAITING"     // the date has come; a precondition is not met (phase_note says which)
	MoveWaitingDNS = "WAITING_DNS" // the customer changes the records; the MX watch looks
	MoveCatchingUp = "CATCHING_UP" // switched; catch-up copies run
	MoveMoved      = "MOVED"       // done
	MoveRolledBack = "ROLLED_BACK" // reverted to cPanel: the switched domains' mail is copied back (MailSwitch.Back…)
	MoveStopped    = "STOPPED"     // an operator stopped it before any domain switched; it can be planned again
)

const mailSwitchSchema = `CREATE TABLE IF NOT EXISTS migration_mail_switch (
	job_id           INT UNSIGNED NOT NULL,
	domain           VARCHAR(255) NOT NULL,
	xenius_dns       TINYINT(1)   NOT NULL DEFAULT 0,
	nameservers      VARCHAR(255) NOT NULL DEFAULT '',
	cp4_records_json MEDIUMTEXT   NULL,
	snapshot_json    MEDIUMTEXT   NULL,
	routing_before   VARCHAR(16)  NOT NULL DEFAULT '',
	switched_at      DATETIME     NULL,
	mx_seen_at       DATETIME     NULL,
	undone_at        DATETIME     NULL,
	catchups_done    INT          NOT NULL DEFAULT 0,
	copied_before    DATETIME     NULL,
	note             TEXT         NULL,
	routed_at        DATETIME     NULL,
	stopped_at       DATETIME     NULL,
	moved_mail_at    DATETIME     NULL,
	mx_state         VARCHAR(16)  NOT NULL DEFAULT '',
	mx_checked_at    DATETIME     NULL,
	ns_checked_at    DATETIME     NULL,
	spf_mail_at      DATETIME     NULL,
	proxy_at         DATETIME     NULL,
	proxy_note       VARCHAR(500) NOT NULL DEFAULT '',
	back_copies      INT          NOT NULL DEFAULT 0,
	back_copy_at     DATETIME     NULL,
	back_note        VARCHAR(500) NOT NULL DEFAULT '',
	mx_back_at       DATETIME     NULL,
	PRIMARY KEY (job_id, domain)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`

// MailMove is the move part of an account's mail migration.
type MailMove struct {
	PlannedAt    *time.Time `json:"plannedAt"`
	Phase        string     `json:"phase"`
	PhaseNote    string     `json:"phaseNote"`
	AnnouncedAt  *time.Time `json:"announcedAt"`
	AnnounceTo   string     `json:"announceTo"`
	LastCopyAt   *time.Time `json:"lastCopyAt"`
	SwitchedAt   *time.Time `json:"switchedAt"`
	CatchUpsDone int        `json:"catchUpsDone"`
	CatchUpNote  string     `json:"catchUpNote"`
	ActionMailAt *time.Time `json:"actionMailAt"`
	ReminderAt   *time.Time `json:"reminderAt"`
	MovedMailAt  *time.Time `json:"movedMailAt"`
	TicketID     int        `json:"ticketId"`
	TicketNumber string     `json:"ticketNumber"`
	// Reminders counts the reminders of the records sent (by the schedule
	// or an operator); ReminderAt is the last one.
	Reminders int `json:"reminders"`
	// Alert is what an operator should look at now (one line per cause),
	// worked out again on every round of the schedule; "" when all is well.
	Alert string `json:"alert"`
}

// MailSwitch is the switch of one mail domain.
type MailSwitch struct {
	JobID     int    `json:"jobId"`
	Domain    string `json:"domain"`
	XeniusDNS bool   `json:"xeniusDns"`
	// CPanelDNS: the domain's nameservers are the cPanel servers' DNS
	// cluster (migration.cpanel_nameservers), fed by the zone on the
	// account's cPanel server. The switch then edits that zone instead of
	// the CP4 one (XeniusDNS is set too: Xenius switches it).
	CPanelDNS   bool     `json:"cpanelDns"`
	Nameservers []string `json:"nameservers"`
	// CP4Records are the mail records CP4 published for the domain when it
	// was linked to its mailgroup (and that were put back then): what the
	// switch sets, DKIM included. JSON of cp4.Record values.
	CP4Records json.RawMessage `json:"-"`
	// Snapshot is the domain's mail records before the switch (JSON), for
	// Undo; RoutingBefore is cPanel's routing of the domain before it.
	Snapshot      json.RawMessage `json:"-"`
	RoutingBefore string          `json:"routingBefore"`
	SwitchedAt    *time.Time      `json:"switchedAt"`
	MXSeenAt      *time.Time      `json:"mxSeenAt"`
	UndoneAt      *time.Time      `json:"undoneAt"`
	// CatchUps counts the catch-up copies run since the switch.
	CatchUps int `json:"catchUps"`
	// CopiedBefore is the start of the last mirror copy before the switch:
	// the catch-ups take what arrived on cPanel after it.
	CopiedBefore *time.Time `json:"copiedBefore"`
	Note         string     `json:"note"`
	// RoutedAt is when cPanel was set to deliver the domain's mail to its
	// MX; nil while that has to be tried again.
	RoutedAt *time.Time `json:"routedAt"`
	// StoppedAt is when an operator stopped waiting for the customer to
	// change the domain's records: its mail stays on cPanel.
	StoppedAt *time.Time `json:"stoppedAt"`
	// MovedMailAt is when the customer got the new settings for this domain.
	MovedMailAt *time.Time `json:"movedMailAt"`
	// MXState is what the last look at the domain's MX found (worker
	// mxState), at MXCheckedAt.
	MXState     string     `json:"mxState"`
	MXCheckedAt *time.Time `json:"mxCheckedAt"`
	// NSCheckedAt is the last look at a waiting domain's nameservers.
	NSCheckedAt *time.Time `json:"nsCheckedAt"`
	// SPFMailAt is when the customer was asked again for the SPF record.
	SPFMailAt *time.Time `json:"spfMailAt"`
	// ProxyAt is when mail.<domain> was put on the mail proxy (nil while
	// that is still to be done), ProxyNote what the last try found.
	ProxyAt   *time.Time `json:"proxyAt"`
	ProxyNote string     `json:"proxyNote"`
	// After a revert to cPanel (UndoneAt, no SwitchedAt), the mail that
	// arrived on the mail server since the switch is copied back to cPanel:
	// every hour until MXBackAt (the MX points at cPanel again; at once for
	// a domain on Xenius DNS), then BackCopies counts the copies on the
	// catch-up schedule. BackCopyAt is the last one, BackNote its result.
	BackCopies int        `json:"backCopies"`
	BackCopyAt *time.Time `json:"backCopyAt"`
	BackNote   string     `json:"backNote"`
	MXBackAt   *time.Time `json:"mxBackAt"`
}

func nullTime(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return t.UTC()
}

func timePtr(n sql.NullTime) *time.Time {
	if !n.Valid {
		return nil
	}
	t := n.Time
	return &t
}

// GetMailMove reads an account's move.
func (s *Store) GetMailMove(jobID int) (MailMove, error) {
	var m MailMove
	var planned, announced, lastCopy, switched, action, reminder, moved sql.NullTime
	var note, catchNote, alert sql.NullString
	err := s.db.QueryRow(`SELECT planned_at, phase, phase_note, announced_at, announce_to, last_copy_at, switched_at, catchups_done, catchup_note,
			action_mail_at, reminder_at, moved_mail_at, ticket_id, ticket_number, reminders, alert
		FROM migration_mail_jobs WHERE job_id = ?`, jobID).Scan(&planned, &m.Phase, &note, &announced, &m.AnnounceTo, &lastCopy, &switched,
		&m.CatchUpsDone, &catchNote, &action, &reminder, &moved, &m.TicketID, &m.TicketNumber, &m.Reminders, &alert)
	if errors.Is(err, sql.ErrNoRows) {
		return m, nil
	}
	if err != nil {
		return m, err
	}
	m.PhaseNote, m.CatchUpNote, m.Alert = note.String, catchNote.String, alert.String
	m.PlannedAt, m.AnnouncedAt, m.LastCopyAt, m.SwitchedAt = timePtr(planned), timePtr(announced), timePtr(lastCopy), timePtr(switched)
	m.ActionMailAt, m.ReminderAt, m.MovedMailAt = timePtr(action), timePtr(reminder), timePtr(moved)
	return m, nil
}

// PlanMailMove sets an account's move date. An account that is switched
// or moved already is left alone, unless an operator stopped waiting for
// some of its domains: those are planned again. ok reports whether it was
// planned.
func (s *Store) PlanMailMove(jobID int, at time.Time) (ok bool, err error) {
	m, err := s.GetMailMove(jobID)
	if err != nil {
		return false, err
	}
	var stopped int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM migration_mail_switch WHERE job_id = ? AND stopped_at IS NOT NULL AND switched_at IS NULL`, jobID).Scan(&stopped); err != nil {
		return false, err
	}
	switch {
	case m.Phase == "", m.Phase == MovePlanned, m.Phase == MoveWaiting, m.Phase == MoveRolledBack, m.Phase == MoveStopped:
	case stopped > 0 && (m.Phase == MoveMoved || m.Phase == MoveCatchingUp):
	default:
		return false, nil
	}
	again := m.Phase == MoveStopped || m.Phase == MoveRolledBack || stopped > 0
	if _, err := s.db.Exec(`INSERT INTO migration_mail_jobs (job_id, planned_at, phase) VALUES (?, ?, 'PLANNED')
		ON DUPLICATE KEY UPDATE planned_at = VALUES(planned_at), phase_note = NULL, phase = 'PLANNED', alert = NULL`, jobID, at.UTC()); err != nil {
		return false, err
	}
	if again {
		// The domains waited for before get the records (and reminders)
		// again from the new date.
		if _, err := s.db.Exec(`UPDATE migration_mail_jobs SET action_mail_at = NULL, reminder_at = NULL, reminders = 0 WHERE job_id = ?`, jobID); err != nil {
			return false, err
		}
		if _, err := s.db.Exec(`UPDATE migration_mail_switch SET stopped_at = NULL, mx_state = '', spf_mail_at = NULL,
			undone_at = NULL, back_copies = 0, back_copy_at = NULL, back_note = '', mx_back_at = NULL WHERE job_id = ? AND switched_at IS NULL`, jobID); err != nil {
			return false, err
		}
	}
	return true, nil
}

// StopWaiting stops a move for the domains not switched yet: an operator's
// decision when a customer does not change their records (or the move
// should not happen). Their mail stays on cPanel. With no domain switched
// the move is STOPPED; otherwise the switched ones go on. It returns the
// domains stopped.
func (s *Store) StopWaiting(jobID int, at time.Time) ([]string, error) {
	sws, err := s.MailSwitches(jobID)
	if err != nil {
		return nil, err
	}
	var stopped []string
	switched := 0
	for _, sw := range sws {
		switch {
		case sw.SwitchedAt != nil:
			switched++
		case sw.StoppedAt == nil:
			stopped = append(stopped, sw.Domain)
		}
	}
	if _, err := s.db.Exec(`UPDATE migration_mail_switch SET stopped_at = ? WHERE job_id = ? AND switched_at IS NULL AND stopped_at IS NULL`, at.UTC(), jobID); err != nil {
		return nil, err
	}
	if switched == 0 {
		if _, err := s.db.Exec(`UPDATE migration_mail_jobs SET phase = 'STOPPED', phase_note = NULL, alert = NULL WHERE job_id = ?`, jobID); err != nil {
			return nil, err
		}
	}
	return stopped, nil
}

// CountReminder records one more reminder of the records, sent at at.
func (s *Store) CountReminder(jobID int, at time.Time) error {
	_, err := s.db.Exec(`UPDATE migration_mail_jobs SET reminders = reminders + 1, reminder_at = ? WHERE job_id = ?`, at.UTC(), jobID)
	return err
}

// SetMailAlert stores what an operator should look at ("" for nothing).
func (s *Store) SetMailAlert(jobID int, alert string) error {
	_, err := s.db.Exec(`UPDATE migration_mail_jobs SET alert = ? WHERE job_id = ?`, nullStr(clip(alert, 2000)), jobID)
	return err
}

// SetMailPhase changes an account's phase, with why (or "").
func (s *Store) SetMailPhase(jobID int, phase, note string) error {
	_, err := s.db.Exec(`UPDATE migration_mail_jobs SET phase = ?, phase_note = ? WHERE job_id = ?`, phase, nullStr(note), jobID)
	return err
}

// MailMovesIn lists the accounts in these phases.
func (s *Store) MailMovesIn(phases ...string) ([]int, error) {
	if len(phases) == 0 {
		return nil, nil
	}
	args := make([]any, len(phases))
	for i, p := range phases {
		args[i] = p
	}
	rows, err := s.db.Query(`SELECT job_id FROM migration_mail_jobs WHERE phase IN (?`+strings.Repeat(", ?", len(phases)-1)+`) ORDER BY planned_at, job_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// mailMoveTimes are the time columns MarkMailMove may set.
var mailMoveTimes = map[string]bool{"announced_at": true, "last_copy_at": true, "switched_at": true, "action_mail_at": true, "reminder_at": true, "moved_mail_at": true}

// MarkMailMove sets one of the move's times (announced_at, last_copy_at,
// switched_at, action_mail_at, reminder_at, moved_mail_at).
func (s *Store) MarkMailMove(jobID int, column string, at time.Time) error {
	if !mailMoveTimes[column] {
		return errors.New("not a mail move time: " + column)
	}
	_, err := s.db.Exec(`INSERT INTO migration_mail_jobs (job_id, `+column+`) VALUES (?, ?)
		ON DUPLICATE KEY UPDATE `+column+` = VALUES(`+column+`)`, jobID, at.UTC())
	return err
}

// SetAnnounced records where the announcement went.
func (s *Store) SetAnnounced(jobID int, to string, at time.Time) error {
	_, err := s.db.Exec(`UPDATE migration_mail_jobs SET announced_at = ?, announce_to = ? WHERE job_id = ?`, at.UTC(), clip(to, 255), jobID)
	return err
}

// SetCatchUps records how many catch-up copies ran, and the last one's result.
func (s *Store) SetCatchUps(jobID, done int, note string) error {
	_, err := s.db.Exec(`UPDATE migration_mail_jobs SET catchups_done = ?, catchup_note = ? WHERE job_id = ?`, done, nullStr(note), jobID)
	return err
}

// SetMailTicket records the help desk ticket of the move.
func (s *Store) SetMailTicket(jobID, id int, number string) error {
	_, err := s.db.Exec(`UPDATE migration_mail_jobs SET ticket_id = ?, ticket_number = ? WHERE job_id = ?`, id, clip(number, 32), jobID)
	return err
}

// ResetMailMove puts an account's move in ROLLED_BACK after a revert to
// cPanel: it can be planned again once its mail is copied back.
func (s *Store) ResetMailMove(jobID int) error {
	_, err := s.db.Exec(`UPDATE migration_mail_jobs SET phase = 'ROLLED_BACK', switched_at = NULL, catchups_done = 0, catchup_note = NULL,
		action_mail_at = NULL, reminder_at = NULL, reminders = 0, moved_mail_at = NULL, alert = NULL WHERE job_id = ?`, jobID)
	return err
}

// MailSwitches lists an account's mail domains with their switch.
func (s *Store) MailSwitches(jobID int) ([]MailSwitch, error) {
	rows, err := s.db.Query(`SELECT job_id, domain, xenius_dns, nameservers, COALESCE(cp4_records_json, ''), COALESCE(snapshot_json, ''),
			routing_before, switched_at, mx_seen_at, undone_at, catchups_done, copied_before, COALESCE(note, ''),
			routed_at, stopped_at, moved_mail_at, mx_state, mx_checked_at, ns_checked_at, spf_mail_at, proxy_at, proxy_note,
			back_copies, back_copy_at, back_note, mx_back_at, cpanel_dns
		FROM migration_mail_switch WHERE job_id = ? ORDER BY domain`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MailSwitch{}
	for rows.Next() {
		var m MailSwitch
		var ns, rec, snap string
		var sw, seen, undone, before, routed, stopped, moved, mxAt, nsAt, spfAt, proxyAt, backAt, mxBack sql.NullTime
		if err := rows.Scan(&m.JobID, &m.Domain, &m.XeniusDNS, &ns, &rec, &snap, &m.RoutingBefore, &sw, &seen, &undone, &m.CatchUps, &before, &m.Note,
			&routed, &stopped, &moved, &m.MXState, &mxAt, &nsAt, &spfAt, &proxyAt, &m.ProxyNote,
			&m.BackCopies, &backAt, &m.BackNote, &mxBack, &m.CPanelDNS); err != nil {
			return nil, err
		}
		m.ProxyAt, m.BackCopyAt, m.MXBackAt = timePtr(proxyAt), timePtr(backAt), timePtr(mxBack)
		m.RoutedAt, m.StoppedAt, m.MovedMailAt = timePtr(routed), timePtr(stopped), timePtr(moved)
		m.MXCheckedAt, m.NSCheckedAt, m.SPFMailAt = timePtr(mxAt), timePtr(nsAt), timePtr(spfAt)
		m.Nameservers = splitList(ns)
		if rec != "" {
			m.CP4Records = json.RawMessage(rec)
		}
		if snap != "" {
			m.Snapshot = json.RawMessage(snap)
		}
		m.SwitchedAt, m.MXSeenAt, m.UndoneAt, m.CopiedBefore = timePtr(sw), timePtr(seen), timePtr(undone), timePtr(before)
		out = append(out, m)
	}
	return out, rows.Err()
}

// SwitchesNotRouted are the Xenius-DNS domains switched since since whose
// cPanel routing is not set to remote yet: the worker sets it once the
// Xenius nameservers serve the new MX, so these are the switches CP4 may
// not have published yet. Stopped and undone ones are left out.
func (s *Store) SwitchesNotRouted(since time.Time) ([]MailSwitch, error) {
	rows, err := s.db.Query(`SELECT job_id, domain, nameservers, switched_at FROM migration_mail_switch
		WHERE xenius_dns = 1 AND switched_at IS NOT NULL AND switched_at >= ? AND routed_at IS NULL
			AND stopped_at IS NULL AND undone_at IS NULL
		ORDER BY switched_at`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MailSwitch{}
	for rows.Next() {
		var m MailSwitch
		var ns string
		var sw sql.NullTime
		if err := rows.Scan(&m.JobID, &m.Domain, &ns, &sw); err != nil {
			return nil, err
		}
		m.XeniusDNS, m.SwitchedAt, m.Nameservers = true, timePtr(sw), splitList(ns)
		out = append(out, m)
	}
	return out, rows.Err()
}

// LastXeniusSwitch is when a Xenius-DNS domain was last switched, or nil.
func (s *Store) LastXeniusSwitch() (*time.Time, error) {
	var t sql.NullTime
	err := s.db.QueryRow(`SELECT MAX(switched_at) FROM migration_mail_switch WHERE xenius_dns = 1`).Scan(&t)
	if err != nil {
		return nil, err
	}
	return timePtr(t), nil
}

func splitList(s string) []string {
	out := []string{}
	for _, p := range strings.Split(s, ",") {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// SaveMailSwitch stores a domain's switch (all of it).
func (s *Store) SaveMailSwitch(m MailSwitch) error {
	var rec, snap any
	if len(m.CP4Records) > 0 {
		rec = string(m.CP4Records)
	}
	if len(m.Snapshot) > 0 {
		snap = string(m.Snapshot)
	}
	_, err := s.db.Exec(`INSERT INTO migration_mail_switch (job_id, domain, xenius_dns, nameservers, cp4_records_json, snapshot_json, routing_before,
			switched_at, mx_seen_at, undone_at, catchups_done, copied_before, note,
			routed_at, stopped_at, moved_mail_at, mx_state, mx_checked_at, ns_checked_at, spf_mail_at, proxy_at, proxy_note,
			back_copies, back_copy_at, back_note, mx_back_at, cpanel_dns)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON DUPLICATE KEY UPDATE xenius_dns = VALUES(xenius_dns), nameservers = VALUES(nameservers),
			cp4_records_json = COALESCE(VALUES(cp4_records_json), cp4_records_json), snapshot_json = VALUES(snapshot_json),
			routing_before = VALUES(routing_before), switched_at = VALUES(switched_at), mx_seen_at = VALUES(mx_seen_at),
			undone_at = VALUES(undone_at), catchups_done = VALUES(catchups_done), copied_before = VALUES(copied_before), note = VALUES(note),
			routed_at = VALUES(routed_at), stopped_at = VALUES(stopped_at), moved_mail_at = VALUES(moved_mail_at), mx_state = VALUES(mx_state),
			mx_checked_at = VALUES(mx_checked_at), ns_checked_at = VALUES(ns_checked_at), spf_mail_at = VALUES(spf_mail_at),
			proxy_at = VALUES(proxy_at), proxy_note = VALUES(proxy_note),
			back_copies = VALUES(back_copies), back_copy_at = VALUES(back_copy_at), back_note = VALUES(back_note), mx_back_at = VALUES(mx_back_at),
			cpanel_dns = VALUES(cpanel_dns)`,
		m.JobID, clip(m.Domain, 255), m.XeniusDNS, clip(strings.Join(m.Nameservers, ","), 255), rec, snap, m.RoutingBefore,
		nullTime(m.SwitchedAt), nullTime(m.MXSeenAt), nullTime(m.UndoneAt), m.CatchUps, nullTime(m.CopiedBefore), nullStr(m.Note),
		nullTime(m.RoutedAt), nullTime(m.StoppedAt), nullTime(m.MovedMailAt), clip(m.MXState, 16), nullTime(m.MXCheckedAt), nullTime(m.NSCheckedAt), nullTime(m.SPFMailAt),
		nullTime(m.ProxyAt), clip(m.ProxyNote, 500),
		m.BackCopies, nullTime(m.BackCopyAt), clip(m.BackNote, 500), nullTime(m.MXBackAt), m.CPanelDNS)
	return err
}

// SetCP4MailRecords keeps the mail records CP4 published for a domain
// when it was linked (JSON), for the switch.
func (s *Store) SetCP4MailRecords(jobID int, domain string, records json.RawMessage) error {
	_, err := s.db.Exec(`INSERT INTO migration_mail_switch (job_id, domain, cp4_records_json) VALUES (?, ?, ?)
		ON DUPLICATE KEY UPDATE cp4_records_json = VALUES(cp4_records_json)`, jobID, clip(domain, 255), string(records))
	return err
}

func hashLoadedKey(server string) string { return "mail_hashes_loaded:" + server }

// SetHashLoaded records that the operator confirmed the server's hash file
// is loaded on the mail server.
func (s *Store) SetHashLoaded(server string, at time.Time) error {
	return s.SetSetting(hashLoadedKey(server), at.UTC().Format(time.RFC3339))
}

// HashLoaded is when the server's hash file was last confirmed loaded.
func (s *Store) HashLoaded(server string) (time.Time, bool, error) {
	v, ok, err := s.Setting(hashLoadedKey(server))
	if err != nil || !ok {
		return time.Time{}, false, err
	}
	t, err := time.Parse(time.RFC3339, v)
	return t, err == nil, nil
}
