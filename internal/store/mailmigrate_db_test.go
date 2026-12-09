package store

import (
	"database/sql"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"github.com/xenius/cpanel-migration/internal/config"
)

// TestMailMigrationSQL runs the mail migration's queries against a real
// database. It skips unless STORE_TEST_CONFIG names a config file; it uses
// the section STORE_TEST_DB names (default "staging"), never the production
// one, and removes the rows it adds.
//
//	STORE_TEST_CONFIG=../../config.json go test ./internal/store -run MailMigrationSQL -v
func TestMailMigrationSQL(t *testing.T) {
	path := os.Getenv("STORE_TEST_CONFIG")
	if path == "" {
		t.Skip("STORE_TEST_CONFIG not set")
	}
	section := os.Getenv("STORE_TEST_DB")
	if section == "" {
		section = "staging"
	}
	if section == "db" {
		t.Fatal("refusing to run against the production database section")
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.UseDB(section); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("mysql", cfg.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st, err := Open(db)
	if err != nil {
		t.Fatal(err)
	}

	const hosting, server, user = 990000001, "zz-test", "zztestmail"
	cleanup := func() {
		var id int
		_ = db.QueryRow(`SELECT id FROM migration_jobs WHERE hosting_id = ?`, hosting).Scan(&id)
		for _, q := range []string{`DELETE FROM migration_mail_jobs WHERE job_id = ?`, `DELETE FROM migration_mailboxes WHERE job_id = ?`,
			`DELETE FROM migration_mail_forwarders WHERE job_id = ?`, `DELETE FROM migration_job_events WHERE job_id = ?`,
			`DELETE FROM migration_mail_switch WHERE job_id = ?`} {
			_, _ = db.Exec(q, id)
		}
		_, _ = db.Exec(`DELETE FROM migration_jobs WHERE hosting_id = ?`, hosting)
		_, _ = db.Exec(`DELETE FROM migration_mail_domains WHERE source_server = ?`, server)
		_, _ = db.Exec(`DELETE FROM migration_settings WHERE name = ?`, hashFileKey(server))
	}
	cleanup()
	defer cleanup()

	if _, _, err := st.Upsert(Discovered{HostingID: hosting, Domain: "zz-test.be", ClientID: 1, CPanelUser: user, SourceServer: server, CP4OrganisationID: 3088}); err != nil {
		t.Fatal(err)
	}
	var jobID int
	if err := db.QueryRow(`SELECT id FROM migration_jobs WHERE hosting_id = ?`, hosting).Scan(&jobID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE migration_jobs SET cp4_project_id = 22901, status = 'DNS_UPDATED' WHERE id = ?`, jobID); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := st.CountDNSReminder(jobID, now); err != nil {
		t.Fatal(err)
	}
	if j, err := st.Get(jobID); err != nil || j.DNSReminders != 1 || j.DNSReminderAt == nil || j.DNSReminderAt.Sub(now).Abs() > 2*time.Second {
		t.Errorf("after CountDNSReminder = %+v, %v", j, err)
	}
	if err := st.ReplaceMailDomains(server, []MailDomainRow{
		{CPanelUser: user, Domain: "zz-test.be", Mailboxes: 2, UsedBytes: 100, MXHere: true},
		{CPanelUser: user, Domain: "zz-elsewhere.be", Mailboxes: 5, MXHere: false},
	}, now); err != nil {
		t.Fatal(err)
	}

	if d, err := st.AccountMailDomains(server, user); err != nil || strings.Join(d, ",") != "zz-test.be" {
		t.Fatalf("AccountMailDomains = %v, %v", d, err)
	}
	if m, err := st.GetMailJob(jobID); err != nil || m.Status != MailPending {
		t.Fatalf("GetMailJob before = %+v, %v", m, err)
	}
	for i := 0; i < 2; i++ { // the second time it is queued already
		n, err := st.QueueMail([]int{jobID})
		if err != nil || n != 1-i {
			t.Fatalf("QueueMail #%d = %d, %v", i+1, n, err)
		}
	}
	if id, err := st.ClaimMail(); err != nil || id != jobID {
		t.Fatalf("ClaimMail = %d, %v", id, err)
	}
	if n, err := st.RequeueMailInterrupted(); err != nil || n < 1 {
		t.Fatalf("RequeueMailInterrupted = %d, %v", n, err)
	}
	if id, err := st.ClaimMail(); err != nil || id != jobID {
		t.Fatalf("ClaimMail again = %d, %v", id, err)
	}

	boxes := []MailboxRow{
		{Address: "info@zz-test.be", Domain: "zz-test.be", UsedBytes: 50, HashKind: "sha512", Autoresponder: true},
		{Address: "old@zz-test.be", Domain: "zz-test.be", HashKind: "md5"},
	}
	if err := st.SyncMailboxes(jobID, boxes); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateMailbox(MailboxRow{JobID: jobID, Address: "info@zz-test.be", CP4MailgroupID: 77, CP4MailboxID: 901, CP4Username: "mb901", CP4QuotaMB: 2048, CP4Status: "ok", Status: ItemCreated}); err != nil {
		t.Fatal(err)
	}
	// old@ left cPanel and never reached CP4: gone; info@ is in CP4: kept, marked.
	if err := st.SyncMailboxes(jobID, nil); err != nil {
		t.Fatal(err)
	}
	got, err := st.Mailboxes(jobID)
	if err != nil || len(got) != 1 || got[0].Address != "info@zz-test.be" || got[0].OnCPanel || got[0].CP4Username != "mb901" || !got[0].Autoresponder {
		t.Fatalf("Mailboxes = %+v, %v", got, err)
	}
	if err := st.SyncMailboxes(jobID, boxes[:1]); err != nil {
		t.Fatal(err)
	}

	if err := st.SyncForwarders(jobID, []ForwarderRow{{Address: "sales@zz-test.be", Destinations: []string{"a@x.be", "b@y.be"}}, {Address: "tmp@zz-test.be", Destinations: []string{"c@z.be"}}}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateForwarder(ForwarderRow{JobID: jobID, Address: "sales@zz-test.be", CP4MailgroupID: 77, Status: ItemCreated}); err != nil {
		t.Fatal(err)
	}
	if err := st.SyncForwarders(jobID, []ForwarderRow{{Address: "new@zz-test.be", Destinations: []string{"d@z.be"}}}); err != nil {
		t.Fatal(err)
	}
	fws, err := st.MailForwarders(jobID)
	if err != nil || len(fws) != 2 || fws[0].Address != "new@zz-test.be" || !fws[0].OnCPanel || fws[1].Address != "sales@zz-test.be" || fws[1].OnCPanel || strings.Join(fws[1].Destinations, ",") != "a@x.be,b@y.be" {
		t.Fatalf("MailForwarders = %+v, %v", fws, err)
	}

	if err := st.FinishMail(jobID, MailProvisioned, "", &MailReport{At: now, NeedsPerson: []string{"x"}, DNSChanges: []string{"y"}}); err != nil {
		t.Fatal(err)
	}
	if err := st.FinishMail(jobID, MailFailed, "boom", nil); err != nil { // keeps the report
		t.Fatal(err)
	}
	m, err := st.GetMailJob(jobID)
	if err != nil || m.Status != MailFailed || m.Error != "boom" || m.Report == nil || m.Report.NeedsPerson[0] != "x" || m.FinishedAt == nil || m.QueuedAt == nil {
		t.Fatalf("GetMailJob after = %+v, %v", m, err)
	}

	accts, err := st.MailAccounts(server)
	if err != nil || len(accts) != 1 {
		t.Fatalf("MailAccounts = %+v, %v", accts, err)
	}
	a := accts[0]
	if a.JobID != jobID || !a.HasProject || !a.HasOrg || a.RemovedReason != "" || strings.Join(a.MailDomains, ",") != "zz-test.be" || a.Mailboxes != 2 || a.MailStatus != MailFailed || a.Created != 1 || a.Failed != 0 {
		t.Errorf("MailAccounts row = %+v", a)
	}

	// Taken off the website list by an operator: its mail still counts.
	// No longer active, or a DNS Only package (excluded): it does not.
	if _, err := db.Exec(`UPDATE migration_jobs SET removed_at = UTC_TIMESTAMP(), removed_reason = ? WHERE id = ?`, ReasonOperator, jobID); err != nil {
		t.Fatal(err)
	}
	if accts, err := st.MailAccounts(server); err != nil || len(accts) != 1 || accts[0].RemovedReason != ReasonOperator {
		t.Errorf("MailAccounts of an account removed by an operator = %+v, %v", accts, err)
	}
	if users, err := st.CPanelUsers(server); err != nil || strings.Join(users, ",") != user {
		t.Errorf("CPanelUsers with an account removed by an operator = %v, %v", users, err)
	}
	if rows, err := st.MailDomains(server); err != nil || len(rows) != 2 || rows[1].JobID != jobID {
		t.Errorf("MailDomains with an account removed by an operator = %+v, %v", rows, err)
	}
	for _, reason := range []string{ReasonInactive, ReasonExcluded} {
		if _, err := db.Exec(`UPDATE migration_jobs SET removed_reason = ? WHERE id = ?`, reason, jobID); err != nil {
			t.Fatal(err)
		}
		if accts, err := st.MailAccounts(server); err != nil || len(accts) != 0 {
			t.Errorf("MailAccounts (%s) = %+v, %v", reason, accts, err)
		}
		if users, err := st.CPanelUsers(server); err != nil || len(users) != 0 {
			t.Errorf("CPanelUsers (%s) = %v, %v", reason, users, err)
		}
		if rows, err := st.MailDomains(server); err != nil || len(rows) != 2 || rows[1].JobID != 0 {
			t.Errorf("MailDomains (%s) still links the account: %+v, %v", reason, rows, err)
		}
	}
	if err := st.WaitMail(jobID, "waits"); err != nil {
		t.Fatal(err)
	}
	if m, err := st.GetMailJob(jobID); err != nil || m.Status != MailQueued || m.Error != "waits" {
		t.Errorf("after WaitMail = %+v, %v", m, err)
	}
	if _, err := db.Exec(`UPDATE migration_jobs SET removed_at = NULL, removed_reason = '' WHERE id = ?`, jobID); err != nil {
		t.Fatal(err)
	}

	// Moved: counted per server once the mail has switched, with the
	// mailboxes in CP4 (info@ only).
	if sums, err := st.MailSummaries(); err != nil || sums[server].MovedAccounts != 0 {
		t.Errorf("MailSummaries before the switch = %+v, %v", sums[server], err)
	}
	for _, c := range []struct {
		phase    string
		catching int
	}{{MoveCatchingUp, 1}, {MoveMoved, 0}} {
		if _, err := db.Exec(`UPDATE migration_mail_jobs SET phase = ? WHERE job_id = ?`, c.phase, jobID); err != nil {
			t.Fatal(err)
		}
		sums, err := st.MailSummaries()
		if v := sums[server]; err != nil || v.MovedAccounts != 1 || v.MovedMailboxes != 1 || v.CatchingUp != c.catching || v.Mailboxes != 2 {
			t.Errorf("MailSummaries (%s) = %+v, %v", c.phase, v, err)
		}
	}
	if _, err := db.Exec(`UPDATE migration_mail_jobs SET phase = '' WHERE job_id = ?`, jobID); err != nil {
		t.Fatal(err)
	}

	// The copy: queue, claim, a restart, the result per mailbox and account.
	for i := 0; i < 2; i++ {
		if n, err := st.QueueCopy([]int{jobID}); err != nil || n != 1-i {
			t.Fatalf("QueueCopy #%d = %d, %v", i+1, n, err)
		}
	}
	if id, err := st.ClaimCopy(); err != nil || id != jobID {
		t.Fatalf("ClaimCopy = %d, %v", id, err)
	}
	if n, err := st.RequeueCopyInterrupted(); err != nil || n < 1 {
		t.Fatalf("RequeueCopyInterrupted = %d, %v", n, err)
	}
	if id, err := st.ClaimCopy(); err != nil || id != jobID {
		t.Fatalf("ClaimCopy again = %d, %v", id, err)
	}
	copied := now.UTC().Truncate(time.Second)
	if err := st.UpdateMailboxCopy(MailboxRow{JobID: jobID, Address: "info@zz-test.be", MailServer: "mail-box1.test.be", CopyStatus: CopyDiffers,
		CopyNote: "INBOX: 3 on cPanel, 2 on the mail server", SrcMessages: 3, DstMessages: 2, SrcBytes: 300, DstBytes: 200, CopiedAt: &copied}); err != nil {
		t.Fatal(err)
	}
	if err := st.FinishCopy(jobID, CopyDiffers, "1 of 1 differs"); err != nil {
		t.Fatal(err)
	}
	if got, err := st.Mailboxes(jobID); err != nil || len(got) != 1 || got[0].CopyStatus != CopyDiffers || got[0].DstMessages != 2 || got[0].MailServer != "mail-box1.test.be" || got[0].CopiedAt == nil {
		t.Fatalf("Mailboxes after the copy = %+v, %v", got, err)
	}
	if m, err := st.GetMailJob(jobID); err != nil || m.CopyStatus != CopyDiffers || m.CopyError != "1 of 1 differs" || m.CopyFinishedAt == nil || m.CopyQueuedAt == nil {
		t.Fatalf("GetMailJob after the copy = %+v, %v", m, err)
	}
	if accts, err := st.MailAccounts(server); err != nil || len(accts) != 1 || accts[0].CopyStatus != CopyDiffers {
		t.Fatalf("MailAccounts after the copy = %+v, %v", accts, err)
	}

	// The connection checks: the pair comes from the mailbox's mail server.
	if err := st.UpdateMailbox(MailboxRow{JobID: jobID, Address: "info@zz-test.be", CP4MailgroupID: 77, CP4MailboxID: 901, CP4Username: "mb901",
		CP4Status: "ok", Status: ItemCreated, MailServer: "mail-box1.test.be"}); err != nil {
		t.Fatal(err)
	}
	if pairs, err := st.MailSSHPairs(server); err != nil || len(pairs) != 1 || pairs[0].MailHost != "mail-box1.test.be" || pairs[0].Mailboxes != 1 || !pairs[0].CheckedAt.IsZero() {
		t.Fatalf("MailSSHPairs before a check = %+v, %v", pairs, err)
	}
	if err := st.SetMailSSH(MailSSH{Server: server, MailHost: "mail-box1.test.be", Problem: "denied", Message: "add the SSH key", CheckedAt: now}); err != nil {
		t.Fatal(err)
	}
	if pairs, err := st.MailSSHPairs(""); err != nil {
		t.Fatal(err)
	} else {
		found := false
		for _, p := range pairs {
			if p.Server == server {
				found = p.MailHost == "mail-box1.test.be" && !p.OK && p.Problem == "denied" && p.Message == "add the SSH key" && !p.CheckedAt.IsZero()
			}
		}
		if !found {
			t.Fatalf("MailSSHPairs after a check = %+v", pairs)
		}
	}
	if c, ok, err := st.MailSSHOf(server, "mail-box1.test.be"); err != nil || !ok || c.Problem != "denied" {
		t.Fatalf("MailSSHOf = %+v, %v, %v", c, ok, err)
	}
	_, _ = db.Exec(`DELETE FROM migration_mail_ssh WHERE source_server = ?`, server)

	if err := st.SetMailOrg(jobID, 2330); err != nil {
		t.Fatal(err)
	}
	if m, err := st.GetMailJob(jobID); err != nil || m.MailOrg != 2330 {
		t.Fatalf("mail org = %+v, %v", m, err)
	}
	_ = st.SetMailOrg(jobID, 0)

	// The move: plan, phase, the switch per domain, the hash file confirmation.
	at := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	if ok, err := st.PlanMailMove(jobID, at); err != nil || !ok {
		t.Fatalf("PlanMailMove = %v, %v", ok, err)
	}
	if ids, err := st.MailMovesIn(MovePlanned); err != nil || !containsInt(ids, jobID) {
		t.Fatalf("MailMovesIn = %v, %v", ids, err)
	}
	if err := st.SetAnnounced(jobID, "klant@example.be", at.Add(-120*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := st.SetCP4MailRecords(jobID, "zz-test.be", []byte(`[{"type":"TXT","name":"level27-cp4._domainkey","content":"k"}]`)); err != nil {
		t.Fatal(err)
	}
	sw := MailSwitch{JobID: jobID, Domain: "zz-test.be", XeniusDNS: true, Nameservers: []string{"ns1.xenius.be", "ns2.xenius.be"}}
	if err := st.SaveMailSwitch(sw); err != nil { // keeps the CP4 records it does not carry
		t.Fatal(err)
	}
	switched := at.Add(time.Hour)
	sw.Snapshot, sw.RoutingBefore, sw.SwitchedAt, sw.CatchUps, sw.CopiedBefore = []byte(`[{"type":"MX","content":"mail.zz-test.be."}]`), "auto", &switched, 2, &at
	if err := st.SaveMailSwitch(sw); err != nil {
		t.Fatal(err)
	}
	sws, err := st.MailSwitches(jobID)
	if err != nil || len(sws) != 1 || len(sws[0].CP4Records) == 0 || string(sws[0].Snapshot) == "" || sws[0].RoutingBefore != "auto" ||
		sws[0].SwitchedAt == nil || sws[0].CatchUps != 2 || sws[0].CopiedBefore == nil || !sws[0].CopiedBefore.Equal(at) || strings.Join(sws[0].Nameservers, " ") != "ns1.xenius.be ns2.xenius.be" {
		t.Fatalf("MailSwitches = %+v, %v", sws, err)
	}
	if err := st.MarkMailMove(jobID, "switched_at", switched); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkMailMove(jobID, "phase; DROP TABLE x", switched); err == nil {
		t.Fatal("MarkMailMove took a column it does not know")
	}
	if err := st.SetMailPhase(jobID, MoveCatchingUp, ""); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.PlanMailMove(jobID, at); err != nil || ok {
		t.Fatalf("a switched account was planned again: %v, %v", ok, err)
	}
	if err := st.SetCatchUps(jobID, 2, "catch-up 2 of 5"); err != nil {
		t.Fatal(err)
	}
	mv, err := st.GetMailMove(jobID)
	if err != nil || mv.Phase != MoveCatchingUp || mv.PlannedAt == nil || mv.AnnounceTo != "klant@example.be" || mv.SwitchedAt == nil || mv.CatchUpsDone != 2 {
		t.Fatalf("GetMailMove = %+v, %v", mv, err)
	}
	if err := st.ResetMailMove(jobID); err != nil {
		t.Fatal(err)
	}
	if mv, _ := st.GetMailMove(jobID); mv.Phase != MoveRolledBack || mv.SwitchedAt != nil {
		t.Fatalf("after ResetMailMove = %+v", mv)
	}
	if accts, err := st.MailAccounts(server); err != nil || len(accts) != 1 || accts[0].Phase != MoveRolledBack || accts[0].PlannedAt == nil {
		t.Fatalf("MailAccounts with a move = %+v, %v", accts, err)
	}
	loadedAt := now.UTC().Truncate(time.Second)
	if err := st.SetHashLoaded(server, loadedAt); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := st.HashLoaded(server); err != nil || !ok || !got.Equal(loadedAt) {
		t.Fatalf("HashLoaded = %v, %v, %v", got, ok, err)
	}
	// Waiting for a customer's DNS: the watch's columns, reminders, the
	// alert, stopping and planning again.
	sws, _ = st.MailSwitches(jobID)
	sw = sws[0]
	seen := switched.Add(time.Minute)
	sw.RoutedAt, sw.MovedMailAt, sw.MXState, sw.MXCheckedAt, sw.NSCheckedAt, sw.SPFMailAt = &seen, &seen, "cp4+cpanel", &seen, &seen, &seen
	sw.ProxyAt, sw.ProxyNote = &seen, "created"
	if err := st.SaveMailSwitch(sw); err != nil {
		t.Fatal(err)
	}
	own := MailSwitch{JobID: jobID, Domain: "zz-own.be", Nameservers: []string{"ns1.other.be"}, MXState: "cpanel", MXCheckedAt: &seen}
	if err := st.SaveMailSwitch(own); err != nil {
		t.Fatal(err)
	}
	byDomain := func() map[string]MailSwitch {
		sws, err := st.MailSwitches(jobID)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]MailSwitch{}
		for _, s := range sws {
			m[s.Domain] = s
		}
		return m
	}
	swm := byDomain()
	if x, o := swm["zz-test.be"], swm["zz-own.be"]; len(swm) != 2 || x.RoutedAt == nil || x.MovedMailAt == nil || x.MXState != "cp4+cpanel" || x.NSCheckedAt == nil ||
		x.SPFMailAt == nil || !x.MXCheckedAt.Equal(seen) || x.ProxyAt == nil || x.ProxyNote != "created" || o.SwitchedAt != nil || o.StoppedAt != nil || o.MXState != "cpanel" {
		t.Fatalf("MailSwitches with the watch's columns = %+v", swm)
	}
	if err := st.SetMailPhase(jobID, MoveWaitingDNS, ""); err != nil {
		t.Fatal(err)
	}
	_ = st.MarkMailMove(jobID, "action_mail_at", switched)
	_ = st.CountReminder(jobID, switched.Add(72*time.Hour))
	_ = st.CountReminder(jobID, switched.Add(168*time.Hour))
	_ = st.SetMailAlert(jobID, "overdue: zz-own.be\nsecond line")
	if mv, err := st.GetMailMove(jobID); err != nil || mv.Reminders != 2 || mv.ReminderAt == nil || !mv.ReminderAt.Equal(switched.Add(168*time.Hour)) || mv.Alert != "overdue: zz-own.be\nsecond line" {
		t.Fatalf("reminders and alert = %+v, %v", mv, err)
	}
	if accts, err := st.MailAccounts(server); err != nil || len(accts) != 1 || accts[0].ActionMailAt == nil || accts[0].Reminders != 2 || accts[0].Alert == "" {
		t.Fatalf("MailAccounts while waiting = %+v, %v", accts, err)
	}
	// One domain switched: stopping leaves the move going for it.
	if stopped, err := st.StopWaiting(jobID, now); err != nil || len(stopped) != 1 || stopped[0] != "zz-own.be" {
		t.Fatalf("StopWaiting = %v, %v", stopped, err)
	}
	if mv, _ := st.GetMailMove(jobID); mv.Phase != MoveWaitingDNS {
		t.Fatalf("with a switched domain the move goes on: %+v", mv)
	}
	if swm := byDomain(); swm["zz-own.be"].StoppedAt == nil || swm["zz-test.be"].StoppedAt != nil {
		t.Fatalf("only the waiting domain stops: %+v", swm)
	}
	// A partly moved account with a stopped domain can be planned again: the
	// stopped domain waits again and its reminders start over.
	_ = st.SetMailPhase(jobID, MoveCatchingUp, "")
	if ok, err := st.PlanMailMove(jobID, at.Add(48*time.Hour)); err != nil || !ok {
		t.Fatalf("PlanMailMove after a stop = %v, %v", ok, err)
	}
	if mv, _ := st.GetMailMove(jobID); mv.Phase != MovePlanned || mv.Reminders != 0 || mv.ActionMailAt != nil || mv.Alert != "" {
		t.Fatalf("planned again = %+v", mv)
	}
	if swm := byDomain(); swm["zz-own.be"].StoppedAt != nil || swm["zz-test.be"].SwitchedAt == nil {
		t.Fatalf("after planning again = %+v", swm)
	}
	// Nothing switched: stopping stops the move.
	unswitch := byDomain()["zz-test.be"]
	unswitch.SwitchedAt = nil
	_ = st.SaveMailSwitch(unswitch)
	_ = st.SetMailPhase(jobID, MoveWaitingDNS, "")
	if stopped, err := st.StopWaiting(jobID, now); err != nil || len(stopped) != 2 {
		t.Fatalf("StopWaiting without a switch = %v, %v", stopped, err)
	}
	if mv, _ := st.GetMailMove(jobID); mv.Phase != MoveStopped {
		t.Fatalf("nothing switched: the move is stopped, got %+v", mv)
	}
	if ok, err := st.PlanMailMove(jobID, at.Add(72*time.Hour)); err != nil || !ok {
		t.Fatalf("a stopped move can be planned again: %v, %v", ok, err)
	}
	// A revert to cPanel: the copy back's columns, ROLLED_BACK, and planning
	// again clears them.
	rev := byDomain()["zz-test.be"]
	rev.UndoneAt, rev.BackCopies, rev.BackCopyAt, rev.BackNote, rev.MXBackAt = &seen, 3, &seen, "12 message(s) copied back to cPanel", &seen
	if err := st.SaveMailSwitch(rev); err != nil {
		t.Fatal(err)
	}
	if x := byDomain()["zz-test.be"]; x.UndoneAt == nil || x.BackCopies != 3 || x.BackCopyAt == nil || !x.BackCopyAt.Equal(seen) || x.BackNote != rev.BackNote || x.MXBackAt == nil {
		t.Fatalf("copy back columns = %+v", x)
	}
	if err := st.ResetMailMove(jobID); err != nil {
		t.Fatal(err)
	}
	if ids, err := st.MailMovesIn(MoveRolledBack); err != nil || !slices.Contains(ids, jobID) {
		t.Fatalf("MailMovesIn(ROLLED_BACK) = %v, %v", ids, err)
	}
	if ok, err := st.PlanMailMove(jobID, at.Add(96*time.Hour)); err != nil || !ok {
		t.Fatalf("a reverted move can be planned again: %v, %v", ok, err)
	}
	if x := byDomain()["zz-test.be"]; x.UndoneAt != nil || x.BackCopies != 0 || x.BackCopyAt != nil || x.BackNote != "" || x.MXBackAt != nil {
		t.Fatalf("planned again after a revert = %+v", x)
	}
	_, _ = db.Exec(`DELETE FROM migration_mail_switch WHERE job_id = ?`, jobID)
	_, _ = db.Exec(`DELETE FROM migration_settings WHERE name = ?`, hashLoadedKey(server))

	entries, err := st.HashFileEntries(server)
	if err != nil || len(entries) != 1 || entries[0].Address != "info@zz-test.be" || entries[0].CPanelUser != user {
		t.Fatalf("HashFileEntries = %+v, %v", entries, err)
	}
	if err := st.SetHashFile(server, HashFile{At: now, Count: 1, LeftOut: 2, Error: strings.Repeat("é", 200)}); err != nil {
		t.Fatal(err)
	}
	if h, ok, err := st.HashFileOf(server); err != nil || !ok || h.Count != 1 || h.LeftOut != 2 {
		t.Fatalf("HashFileOf = %+v, %v, %v", h, ok, err)
	}

	// A mailbox whose Maildir is gone on cPanel is not copied again.
	if err := st.SetMailboxGone(jobID, "info@zz-test.be", "gone"); err != nil {
		t.Fatal(err)
	}
	if boxes, err := st.Mailboxes(jobID); err != nil || boxes[0].OnCPanel || boxes[0].CopyNote != "gone" {
		t.Fatalf("after SetMailboxGone = %+v, %v", boxes, err)
	}
}

func containsInt(l []int, v int) bool {
	for _, x := range l {
		if x == v {
			return true
		}
	}
	return false
}
