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
	MoveRolledBack = "ROLLED_BACK" // the switch was undone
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
}

// MailSwitch is the switch of one mail domain.
type MailSwitch struct {
	JobID       int      `json:"jobId"`
	Domain      string   `json:"domain"`
	XeniusDNS   bool     `json:"xeniusDns"`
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
	var note, catchNote sql.NullString
	err := s.db.QueryRow(`SELECT planned_at, phase, phase_note, announced_at, announce_to, last_copy_at, switched_at, catchups_done, catchup_note,
			action_mail_at, reminder_at, moved_mail_at, ticket_id, ticket_number
		FROM migration_mail_jobs WHERE job_id = ?`, jobID).Scan(&planned, &m.Phase, &note, &announced, &m.AnnounceTo, &lastCopy, &switched,
		&m.CatchUpsDone, &catchNote, &action, &reminder, &moved, &m.TicketID, &m.TicketNumber)
	if errors.Is(err, sql.ErrNoRows) {
		return m, nil
	}
	if err != nil {
		return m, err
	}
	m.PhaseNote, m.CatchUpNote = note.String, catchNote.String
	m.PlannedAt, m.AnnouncedAt, m.LastCopyAt, m.SwitchedAt = timePtr(planned), timePtr(announced), timePtr(lastCopy), timePtr(switched)
	m.ActionMailAt, m.ReminderAt, m.MovedMailAt = timePtr(action), timePtr(reminder), timePtr(moved)
	return m, nil
}

// PlanMailMove sets an account's move date. An account that is switched
// or moved already is left alone; ok reports whether it was planned.
func (s *Store) PlanMailMove(jobID int, at time.Time) (ok bool, err error) {
	res, err := s.db.Exec(`INSERT INTO migration_mail_jobs (job_id, planned_at, phase) VALUES (?, ?, 'PLANNED')
		ON DUPLICATE KEY UPDATE
			planned_at = IF(phase IN ('', 'PLANNED', 'WAITING', 'ROLLED_BACK'), VALUES(planned_at), planned_at),
			phase_note = IF(phase IN ('', 'PLANNED', 'WAITING', 'ROLLED_BACK'), NULL, phase_note),
			phase = IF(phase IN ('', 'PLANNED', 'WAITING', 'ROLLED_BACK'), 'PLANNED', phase)`, jobID, at.UTC())
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return false, nil
	}
	m, err := s.GetMailMove(jobID)
	return err == nil && m.Phase == MovePlanned, err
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

// ResetMailMove clears the switch after an undo: the account can be
// planned again.
func (s *Store) ResetMailMove(jobID int) error {
	_, err := s.db.Exec(`UPDATE migration_mail_jobs SET phase = 'ROLLED_BACK', switched_at = NULL, catchups_done = 0, catchup_note = NULL,
		action_mail_at = NULL, reminder_at = NULL, moved_mail_at = NULL WHERE job_id = ?`, jobID)
	return err
}

// MailSwitches lists an account's mail domains with their switch.
func (s *Store) MailSwitches(jobID int) ([]MailSwitch, error) {
	rows, err := s.db.Query(`SELECT job_id, domain, xenius_dns, nameservers, COALESCE(cp4_records_json, ''), COALESCE(snapshot_json, ''),
			routing_before, switched_at, mx_seen_at, undone_at, catchups_done, copied_before, COALESCE(note, '')
		FROM migration_mail_switch WHERE job_id = ? ORDER BY domain`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MailSwitch{}
	for rows.Next() {
		var m MailSwitch
		var ns, rec, snap string
		var sw, seen, undone, before sql.NullTime
		if err := rows.Scan(&m.JobID, &m.Domain, &m.XeniusDNS, &ns, &rec, &snap, &m.RoutingBefore, &sw, &seen, &undone, &m.CatchUps, &before, &m.Note); err != nil {
			return nil, err
		}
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
			switched_at, mx_seen_at, undone_at, catchups_done, copied_before, note)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON DUPLICATE KEY UPDATE xenius_dns = VALUES(xenius_dns), nameservers = VALUES(nameservers),
			cp4_records_json = COALESCE(VALUES(cp4_records_json), cp4_records_json), snapshot_json = VALUES(snapshot_json),
			routing_before = VALUES(routing_before), switched_at = VALUES(switched_at), mx_seen_at = VALUES(mx_seen_at),
			undone_at = VALUES(undone_at), catchups_done = VALUES(catchups_done), copied_before = VALUES(copied_before), note = VALUES(note)`,
		m.JobID, clip(m.Domain, 255), m.XeniusDNS, clip(strings.Join(m.Nameservers, ","), 255), rec, snap, m.RoutingBefore,
		nullTime(m.SwitchedAt), nullTime(m.MXSeenAt), nullTime(m.UndoneAt), m.CatchUps, nullTime(m.CopiedBefore), nullStr(m.Note))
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
