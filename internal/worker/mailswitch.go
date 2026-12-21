package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/xenius/cpanel-migration/internal/config"
	"github.com/xenius/cpanel-migration/internal/cp4"
	"github.com/xenius/cpanel-migration/internal/dnscheck"
	"github.com/xenius/cpanel-migration/internal/mail"
	"github.com/xenius/cpanel-migration/internal/remote"
	"github.com/xenius/cpanel-migration/internal/source"
	"github.com/xenius/cpanel-migration/internal/store"
	"github.com/xenius/cpanel-migration/internal/supportpal"
)

// The mail move: on the date an operator planned (and announced to the
// customer), an account's mail domains switch to CP4.
//
//   - The day before, the cPanel server's hash file is written; an operator
//     confirms it is loaded on the mail server (customers keep their
//     passwords only then).
//   - On the date: a last mirror copy, then per mail domain:
//   - Xenius nameservers: cpmigrate sets the mail records in CP4 (MX, SPF,
//     autodiscover, DKIM, mail host names), after a snapshot for Undo;
//   - other nameservers: the customer gets the records to set ("action
//     needed", with a help desk ticket, reminders after 3, 7 and 14 days,
//     an operator alert after 21), and the MX watch notices when they did
//     (mailwatch.go).
//   - At each domain's switch cPanel stops delivering its mail locally, and
//     catch-up copies take over what still arrives on cPanel: right away,
//     after 1 h, 6 h, 24 h and 72 h. A switched domain is never mirrored
//     again (that would delete mail delivered to the new server).
//   - Once a domain switched and was caught up once, the customer gets the
//     new settings for it ("moved"); after every domain's last catch-up the
//     move is done. An operator can stop waiting for a customer's records.
//
// Every step looks before it acts, so a tick can run again after a stop.

const (
	mailScheduleEvery = time.Minute
	finalCopyMaxAge   = 3 * time.Hour  // the last mirror before the switch
	hashFileLead      = 24 * time.Hour // the hash file is written this long before the date
	// mirrorWhileWaiting is how often the domains that wait for the
	// customer's DNS are mirrored.
	mirrorWhileWaiting = 24 * time.Hour
	// MinAnnounceDays is how many working days ahead a move must be
	// planned, unless the operator says it is short notice.
	MinAnnounceDays = 5
)

// catchUpAt are the catch-up copies after a domain's switch.
var catchUpAt = []time.Duration{0, time.Hour, 6 * time.Hour, 24 * time.Hour, 72 * time.Hour}

// RunMailSchedule runs the mail moves until ctx is done.
func (w *Worker) RunMailSchedule(ctx context.Context) {
	t := time.NewTicker(mailScheduleEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if w.DryRun() || w.Paused() {
			continue
		}
		w.mailScheduleTick(ctx)
	}
}

func (w *Worker) mailScheduleTick(ctx context.Context) {
	ids, err := w.st.MailMovesIn(store.MovePlanned, store.MoveWaiting, store.MoveWaitingDNS, store.MoveCatchingUp, store.MoveRolledBack)
	if err != nil {
		log.Printf("mail move: %v", err)
		return
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		job, err := w.st.Get(id)
		if err != nil {
			continue
		}
		w.stepMailMove(ctx, job, time.Now())
	}
}

// stepMailMove does what is due for one account.
func (w *Worker) stepMailMove(ctx context.Context, job *store.Job, now time.Time) {
	lg := &jobLog{st: w.st, job: job, step: store.StepMail}
	mv, err := w.st.GetMailMove(job.ID)
	if err != nil || mv.PlannedAt == nil {
		return
	}
	switch mv.Phase {
	case store.MovePlanned, store.MoveWaiting:
		if now.Before(mv.PlannedAt.Add(-hashFileLead)) {
			return
		}
		w.prepareHashFile(ctx, job, *mv.PlannedAt, lg)
		if now.Before(*mv.PlannedAt) {
			return
		}
		if webBusy[job.Status] {
			w.waitMove(job, mv, "the website migration of this account is in a step: the switch waits for it (both change the DNS zone)", lg)
			return
		}
		if why := w.moveBlocked(job, mv); why != "" {
			w.waitMove(job, mv, why, lg)
			return
		}
		if why := w.switchGate(ctx, now); why != "" {
			w.waitMove(job, mv, why, lg)
			return
		}
		w.startSwitch(ctx, job, mv, now, lg)
	case store.MoveWaitingDNS, store.MoveCatchingUp:
		w.followSwitch(ctx, job, mv, now, lg)
	case store.MoveRolledBack:
		w.followRevert(ctx, job, mv, now, lg)
	}
}

// waitMove puts the move in WAITING with why, once per reason.
func (w *Worker) waitMove(job *store.Job, mv store.MailMove, why string, lg mailLog) {
	if mv.Phase == store.MoveWaiting && mv.PhaseNote == why {
		return
	}
	if err := w.st.SetMailPhase(job.ID, store.MoveWaiting, why); err == nil {
		lg.Warn("mail move waits: %s", why)
	}
}

// prepareHashFile writes the cPanel server's hash file once, the day
// before the move, so it can be loaded on the mail server in time.
func (w *Worker) prepareHashFile(ctx context.Context, job *store.Job, planned time.Time, lg mailLog) {
	hf, ok, err := w.st.HashFileOf(job.SourceServer)
	checked := hf.CheckedAt
	if checked.IsZero() {
		checked = hf.At
	}
	if err != nil || (ok && hf.Error == "" && !checked.Before(planned.Add(-hashFileLead))) {
		return
	}
	if h, err := w.WriteHashFile(ctx, job.SourceServer); err != nil {
		lg.Warn("hash file of %s for the mail move: %v", job.SourceServer, err)
	} else if h.At.After(hf.At) {
		lg.Info("hash file of %s written for the mail move (%d mailboxes): have it loaded on the mail server, then confirm on the Mail page", job.SourceServer, h.Count)
	}
}

// moveBlocked says why the switch cannot start yet ("" when it can). It
// queues the last mirror copy when that is due.
func (w *Worker) moveBlocked(job *store.Job, mv store.MailMove) string {
	boxes, err := w.st.Mailboxes(job.ID)
	if err != nil {
		return err.Error()
	}
	created := 0
	for _, b := range boxes {
		if b.Status == store.ItemCreated && b.OnCPanel {
			created++
		}
	}
	if created == 0 {
		return "no mailbox of this account is in CP4 yet: create the mailboxes first"
	}
	mj, err := w.st.GetMailJob(job.ID)
	if err != nil {
		return err.Error()
	}
	// Part 1 again shortly before the switch: mailboxes added or removed on
	// cPanel since, changed forwarders. The last copy then includes them.
	switch {
	case mj.Status == store.MailQueued || mj.Status == store.MailProvisioning:
		return "the mailboxes are being checked again on cPanel before the switch"
	case mv.PlannedAt != nil && (mj.FinishedAt == nil || mj.FinishedAt.Before(mv.PlannedAt.Add(-hashFileLead))):
		if _, err := w.st.QueueMail([]int{job.ID}); err != nil {
			return "queue the check of the mailboxes: " + err.Error()
		}
		return "the mailboxes are checked again on cPanel before the switch (new or removed mailboxes, forwarders)"
	}
	switch {
	case mj.CopyStatus == store.CopyQueued || mj.CopyStatus == store.CopyRunning:
		return "the last copy before the switch is running"
	case mj.CopyStatus == store.CopyFailed:
		return "the last copy failed (" + clipMsg(mj.CopyError, 200) + "): fix it and copy again"
	case mv.LastCopyAt == nil || time.Since(*mv.LastCopyAt) > finalCopyMaxAge:
		if _, err := w.st.QueueCopy([]int{job.ID}); err != nil {
			return "queue the last copy: " + err.Error()
		}
		return "the last copy before the switch is queued"
	}
	hf, ok, err := w.st.HashFileOf(job.SourceServer)
	if err != nil {
		return err.Error()
	}
	if !ok || hf.Error != "" {
		return fmt.Sprintf("the hash file of %s is not written: write it on the Mail page", job.SourceServer)
	}
	loaded, ok, err := w.st.HashLoaded(job.SourceServer)
	if err != nil {
		return err.Error()
	}
	if !ok || loaded.Before(hf.At) {
		return fmt.Sprintf("confirm on the Mail page that the hash file of %s (written %s) is loaded on the mail server: without it the passwords do not work",
			job.SourceServer, hf.At.Local().Format("02/01 15:04"))
	}
	return ""
}

// startSwitch switches the account's Xenius-DNS domains and asks the
// customer to switch the others.
func (w *Worker) startSwitch(ctx context.Context, job *store.Job, mv store.MailMove, now time.Time, lg mailLog) {
	sws, err := w.mailSwitches(ctx, job)
	if err != nil {
		w.waitMove(job, mv, err.Error(), lg)
		return
	}
	src, ok := w.cpanelHost(job.SourceServer)
	if !ok {
		w.waitMove(job, mv, "the cPanel server "+job.SourceServer+" is not configured", lg)
		return
	}
	var own []store.MailSwitch
	for i := range sws {
		sw := &sws[i]
		if sw.SwitchedAt != nil {
			continue
		}
		if !sw.XeniusDNS {
			own = append(own, *sw)
			continue
		}
		if err := w.switchMailDNS(ctx, job, src, sw, lg); err != nil {
			sw.Note = err.Error()
			_ = w.st.SaveMailSwitch(*sw)
			w.waitMove(job, mv, fmt.Sprintf("the switch of %s failed: %v", sw.Domain, err), lg)
			return
		}
	}
	if len(own) > 0 && mv.ActionMailAt == nil {
		// A failure does not hold the move back: domains switched above need
		// their catch-ups. The mail is tried again every hour, with an alert.
		tryDue(fmt.Sprintf("%d:action", job.ID), now, retryMailEvery)
		if err := w.sendDNSAction(ctx, job, own, false, lg); err != nil {
			lg.Error("the mail with the records to set could not be sent: %v (tried again every hour)", err)
		}
	}
	_ = w.st.MarkMailMove(job.ID, "switched_at", now)
	phase := store.MoveCatchingUp
	if len(own) > 0 {
		phase = store.MoveWaitingDNS
	}
	_ = w.st.SetMailPhase(job.ID, phase, "")
	lg.Info("mail move started: %s", map[string]string{store.MoveCatchingUp: "every domain switched", store.MoveWaitingDNS: "waiting for the customer to change the records"}[phase])
	if fresh, err := w.st.GetMailMove(job.ID); err == nil {
		mv = fresh
	}
	w.followSwitch(ctx, job, mv, now, lg)
}

// mailSwitches are the account's mail domains with their switch, with
// their nameservers looked up again for the ones not switched.
func (w *Worker) mailSwitches(ctx context.Context, job *store.Job) ([]store.MailSwitch, error) {
	domains, err := w.st.AccountMailDomains(job.SourceServer, job.CPanelUser)
	if err != nil {
		return nil, err
	}
	have, err := w.st.MailSwitches(job.ID)
	if err != nil {
		return nil, err
	}
	byDomain := map[string]store.MailSwitch{}
	for _, s := range have {
		byDomain[s.Domain] = s
	}
	var out []store.MailSwitch
	for _, d := range domains {
		sw, ok := byDomain[d]
		if !ok {
			sw = store.MailSwitch{JobID: job.ID, Domain: d}
		}
		if sw.SwitchedAt == nil {
			r, err := dnscheck.Lookup(ctx, d, w.cfg.Migration.Resolvers, w.cfg.Migration.XeniusNameservers, w.cfg.Migration.XeniusNSMin)
			if err != nil {
				return nil, fmt.Errorf("nameservers of %s: %v", d, err)
			}
			sw.XeniusDNS, sw.Nameservers, sw.CPanelDNS = r.IsXenius, r.Nameservers, false
			if !sw.XeniusDNS && dnscheck.Classify(r.Nameservers, w.cfg.Migration.CPanelNameservers, w.cfg.Migration.XeniusNSMin).IsXenius {
				// On the cPanel servers' DNS cluster: its zone is on the
				// account's cPanel server, which Xenius edits too.
				sw.XeniusDNS, sw.CPanelDNS = true, true
			} else if sw.XeniusDNS {
				// Only a zone CP4 serves can be switched from here: one
				// added for its mail only, or a legacy zone, is the
				// customer's (or an operator's) to change.
				if zone, _, err := w.findZone(ctx, d); errors.Is(err, errNoZone) || (err == nil && !zone.HandledDNS) {
					sw.XeniusDNS = false
				} else if err != nil {
					return nil, fmt.Errorf("CP4 zone of %s: %v", d, err)
				}
			}
			if err := w.st.SaveMailSwitch(sw); err != nil {
				return nil, err
			}
		}
		out = append(out, sw)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no mail domain of this account has its MX on %s", job.SourceServer)
	}
	return out, nil
}

// followSwitch watches the customer's DNS, runs the catch-up copies, sends
// the reminders and the "moved" mails, keeps the operator's alert, and
// ends the move. Domains an operator stopped waiting for are left out.
func (w *Worker) followSwitch(ctx context.Context, job *store.Job, mv store.MailMove, now time.Time, lg mailLog) {
	sws, err := w.st.MailSwitches(job.ID)
	if err != nil {
		return
	}
	src, ok := w.cpanelHost(job.SourceServer)
	if !ok {
		return
	}
	cp4Addrs := w.newMXAddrs(ctx)
	cpAddrs := w.cpanelAddrs(ctx, src, job.SourceServer)
	var alerts []string
	var waiting []store.MailSwitch
	for i := range sws {
		sw := &sws[i]
		if sw.StoppedAt != nil || (sw.UndoneAt != nil && sw.SwitchedAt == nil) {
			// Stopped, or reverted to cPanel (an Undo does not switch again).
			continue
		}
		if sw.SwitchedAt == nil {
			if sw.XeniusDNS {
				// Switched by startSwitch; one left over (it failed there, or
				// its nameservers changed back) is tried again every hour.
				if tryDue(fmt.Sprintf("%d:switch:%s", job.ID, sw.Domain), now, retryMailEvery) {
					if err := w.switchMailDNS(ctx, job, src, sw, lg); err != nil {
						sw.Note = clipMsg(err.Error(), 300)
						_ = w.st.SaveMailSwitch(*sw)
					}
				}
				if sw.SwitchedAt == nil {
					alerts = append(alerts, fmt.Sprintf("%s is on Xenius DNS but its switch failed: %s (tried again every hour)", sw.Domain, sw.Note))
					continue
				}
			} else {
				w.checkNameservers(ctx, job, src, sw, now, lg)
			}
			if sw.SwitchedAt == nil {
				st := w.watchMX(ctx, sw, cp4Addrs, cpAddrs, now, lg)
				if !st.switched() {
					waiting = append(waiting, *sw)
					if st == mxShared {
						alerts = append(alerts, fmt.Sprintf("the MX of %s %s: mail goes partly to the old server. Ask the customer to remove the old MX record", sw.Domain, mxStateText[st]))
					}
					continue
				}
				lg.Info("the MX of %s %s: the customer changed the records", sw.Domain, mxStateText[st])
				t := now
				sw.SwitchedAt, sw.MXSeenAt, sw.CopiedBefore, sw.Note = &t, &t, mv.LastCopyAt, ""
				_ = w.st.SaveMailSwitch(*sw)
			}
		}
		if a := w.ensureRouted(ctx, job, src, sw, now, lg); a != "" {
			alerts = append(alerts, a)
		}
		if a := w.ensureProxy(ctx, job, sw, now, lg); a != "" {
			alerts = append(alerts, a)
		}
		if !sw.XeniusDNS {
			// The customer's MX stays theirs to change: watched until the
			// move is done.
			if sw.MXCheckedAt == nil || now.Sub(*sw.MXCheckedAt) >= mxWatchEvery {
				w.watchMX(ctx, sw, cp4Addrs, cpAddrs, now, lg)
			}
			switch st := mxState(sw.MXState); {
			case st == mxCP4Backup:
				alerts = append(alerts, fmt.Sprintf("the MX of %s still lists the old cPanel server as a backup: ask the customer to remove it", sw.Domain))
			case st != mxUnknown && !st.switched():
				alerts = append(alerts, fmt.Sprintf("the MX of %s %s since its switch: its mail may bounce. Ask the customer to set the records again, or undo the switch", sw.Domain, mxStateText[st]))
			}
			if a := w.checkSPF(ctx, job, sw, now, lg); a != "" {
				alerts = append(alerts, a)
			}
		}
		w.catchUpDomain(ctx, job, mv, sw, now, lg)
	}
	if len(waiting) > 0 {
		alerts = append(alerts, w.whileWaiting(ctx, job, mv, waiting, now, lg)...)
	}

	// The new settings, per group of domains switched and caught up once.
	moved, active, done := moveProgress(sws)
	if len(moved) > 0 && tryDue(fmt.Sprintf("%d:moved", job.ID), now, retryMailEvery) {
		if err := w.sendMoved(job, moved, lg); err != nil {
			lg.Warn("the mail with the new settings for %s was not sent: %v (tried again every hour)", strings.Join(moved, ", "), err)
		} else {
			t := now
			for i := range sws {
				if slices.Contains(moved, sws[i].Domain) {
					sws[i].MovedMailAt = &t
					_ = w.st.SaveMailSwitch(sws[i])
				}
			}
		}
	}
	if a := w.notInCP4(job, sws); a != "" {
		alerts = append(alerts, a)
	}
	w.storeAlerts(job, mv, alerts, lg)

	switch {
	case active > 0 && done == active:
		_ = w.st.SetMailPhase(job.ID, store.MoveMoved, "")
		lg.Info("mail move done: every domain switched and caught up")
	case len(waiting) == 0 && mv.Phase == store.MoveWaitingDNS:
		_ = w.st.SetMailPhase(job.ID, store.MoveCatchingUp, "")
	case len(waiting) > 0 && mv.Phase == store.MoveCatchingUp:
		_ = w.st.SetMailPhase(job.ID, store.MoveWaitingDNS, "")
	}
}

// catchUpDomain runs a domain's next catch-up copy when it is due.
func (w *Worker) catchUpDomain(ctx context.Context, job *store.Job, mv store.MailMove, sw *store.MailSwitch, now time.Time, lg mailLog) {
	if sw.CatchUps >= len(catchUpAt) || now.Before(sw.SwitchedAt.Add(catchUpAt[sw.CatchUps])) {
		return
	}
	since := sw.CopiedBefore
	if since == nil {
		since = mv.LastCopyAt
	}
	if since == nil {
		lg.Warn("catch-up of %s: no copy was made before the switch", sw.Domain)
		return
	}
	src, err := w.sourceHost(ctx, job, &jobLog{st: w.st, job: job, step: store.StepMail})
	if err != nil {
		lg.Warn("catch-up of %s: %v", sw.Domain, err)
		return
	}
	boxes, err := w.st.Mailboxes(job.ID)
	if err != nil {
		return
	}
	mt := w.cfg.Migration.MailTarget
	copied, failed := 0, 0
	for _, b := range boxes {
		if b.Domain != sw.Domain || b.Status != store.ItemCreated || b.CP4Username == "" {
			continue
		}
		host := b.MailServer
		if host == "" {
			if g, err := w.cp4.GetMailgroup(ctx, b.CP4MailgroupID); err == nil {
				host, _ = w.cp4.MailServerHost(ctx, g.MailboxSystem)
			}
		}
		c := source.MailCopy{
			User: job.CPanelUser, Domain: b.Domain, Local: b.Address[:strings.LastIndex(b.Address, "@")],
			MailServer: w.mailServer(host),
			Dest:       mt.MailboxPath(b.CP4Username), Owner: mt.Owner, BWLimitKBps: mt.BWLimitKBps,
		}
		cmd, err := source.MailCatchUpCommand(c, since.Unix())
		if err != nil {
			failed++
			continue
		}
		out, err := src.Run(ctx, cmd)
		if err != nil {
			failed++
			lg.Warn("catch-up of %s: %v", b.Address, err)
			continue
		}
		copied += source.ParseCatchUp(out)
	}
	sw.CatchUps++
	_ = w.st.SaveMailSwitch(*sw)
	note := fmt.Sprintf("catch-up %d of %d for %s: %d message(s) that still arrived on cPanel copied", sw.CatchUps, len(catchUpAt), sw.Domain, copied)
	if failed > 0 {
		note += fmt.Sprintf(", %d mailbox(es) failed (they are tried again at the next catch-up)", failed)
	}
	_ = w.st.SetCatchUps(job.ID, sw.CatchUps, note)
	lg.Info("%s", note)
	// The domain's mail now arrives on the mail server: its mailboxes get
	// their contacts, calendars and signatures (failed ones again at the
	// next catch-up).
	w.handOver(ctx, job, src, map[string]bool{sw.Domain: true}, lg)
}

// ---- the DNS switch ----------------------------------------------------------

// mailNames are the record names (relative to the zone) the switch owns,
// with the types it owns there; "" is the apex, where only MX and the SPF
// TXT are touched.
var mailHostNames = []string{"mail", "imap", "smtp", "pop", "pop3", "webmail", "autodiscover", "autoconfig"}

// switchOwns reports whether the switch manages a record: apex MX and SPF,
// the autodiscover SRV, DKIM and DMARC TXT, and every record on the mail
// host names.
func switchOwns(r cp4.Record) bool {
	name := strings.ToLower(r.Name)
	switch {
	case name == "" && r.Type == "MX":
		return true
	case name == "" && r.Type == "TXT" && source.IsSPF(r.Content):
		return true
	case name == "_autodiscover._tcp" && r.Type == "SRV":
		return true
	case r.Type == "TXT" && (strings.HasSuffix(name, "._domainkey") || name == "_dmarc"):
		return true
	}
	return slices.Contains(mailHostNames, name)
}

func dot(host string) string { return strings.TrimSuffix(host, ".") + "." }

// planMailRecords works out the switch of one zone: what to delete,
// update and create so that its mail goes to CP4. current is the zone now,
// published the mail records CP4 put in the zone when it was linked (their
// DKIM keys are kept), spf the merged SPF record, proxy the mail proxy
// mail. points at ("" without the proxy: then at cfg.ClientHost like
// imap., smtp. and pop.). Records the switch does not own are left alone,
// and so are a domain's own DKIM keys of other senders and an existing
// DMARC record.
func planMailRecords(cfg config.MailDNS, current, published []cp4.Record, spf, proxy string) (del, upd, add []cp4.Record) {
	want := []cp4.Record{}
	for _, mx := range cfg.MX {
		want = append(want, cp4.Record{Type: "MX", Content: dot(mx.Host), Priority: mx.Priority})
	}
	want = append(want,
		cp4.Record{Type: "SRV", Name: "_autodiscover._tcp", Content: "0 5 443 " + dot(cfg.Autodiscover)},
		cp4.Record{Type: "CNAME", Name: "autoconfig", Content: dot(cfg.Autodiscover)},
	)
	for _, n := range []string{"mail", "imap", "smtp", "pop", "pop3"} {
		target := cfg.ClientHost
		if n == "mail" && proxy != "" {
			target = proxy
		}
		want = append(want, cp4.Record{Type: "CNAME", Name: n, Content: dot(target)})
	}
	if h := webmailHost(cfg.WebmailURL); h != "" {
		want = append(want, cp4.Record{Type: "CNAME", Name: "webmail", Content: dot(h)})
	}
	hasDMARC := false
	for _, r := range current {
		if r.Type == "TXT" && strings.EqualFold(r.Name, "_dmarc") {
			hasDMARC = true
		}
	}
	for _, r := range published {
		name := strings.ToLower(r.Name)
		if r.Type == "TXT" && (strings.HasSuffix(name, "._domainkey") || (name == "_dmarc" && !hasDMARC)) {
			want = append(want, cp4.Record{Type: "TXT", Name: r.Name, Content: r.Content})
		}
	}

	// The SPF record is updated in place: the first one stays, others go.
	spfDone := false
	for _, r := range current {
		if !switchOwns(r) {
			continue
		}
		name := strings.ToLower(r.Name)
		switch {
		case name == "" && r.Type == "TXT":
			if !spfDone {
				spfDone = true
				if r.Content != spf && strings.Trim(r.Content, `"`) != spf {
					u := r
					u.Content = spf
					upd = append(upd, u)
				}
				continue
			}
			del = append(del, r)
			continue
		case r.Type == "TXT" && (strings.HasSuffix(name, "._domainkey") || name == "_dmarc"):
			// Another sender's DKIM key, or the customer's DMARC: kept,
			// unless CP4 has a record of the same name.
			if !slices.ContainsFunc(want, func(w cp4.Record) bool { return strings.EqualFold(w.Name, r.Name) && w.Type == "TXT" }) {
				continue
			}
		}
		if !slices.ContainsFunc(want, func(w cp4.Record) bool { return recordKey(w) == recordKey(r) }) {
			del = append(del, r)
		}
	}
	if !spfDone {
		add = append(add, cp4.Record{Type: "TXT", Content: spf})
	}
	for _, wr := range want {
		if !slices.ContainsFunc(current, func(r cp4.Record) bool { return recordKey(r) == recordKey(wr) }) {
			add = append(add, wr)
		}
	}
	return del, upd, add
}

func webmailHost(u string) string {
	u = strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
	if i := strings.IndexAny(u, "/:"); i >= 0 {
		u = u[:i]
	}
	return u
}

// switchMailDNS points a Xenius-DNS domain's mail at CP4: snapshot,
// records, cPanel's routing.
func (w *Worker) switchMailDNS(ctx context.Context, job *store.Job, src remote.Host, sw *store.MailSwitch, lg mailLog) error {
	zone, err := w.mailZoneOf(ctx, src, sw)
	if err != nil {
		return err
	}
	current, err := zone.records(ctx)
	if err != nil {
		return err
	}
	var snap []cp4.Record
	oldSPF := ""
	for _, r := range current {
		if switchOwns(r) {
			snap = append(snap, r)
			if r.Name == "" && r.Type == "TXT" && oldSPF == "" {
				oldSPF = strings.Trim(r.Content, `"`)
			}
		}
	}
	if len(sw.Snapshot) == 0 {
		b, _ := json.Marshal(snap)
		sw.Snapshot = b
		if err := w.st.SaveMailSwitch(*sw); err != nil {
			return fmt.Errorf("keep the snapshot: %w", err)
		}
	}
	ips, hosts := w.cpanelIdentity(ctx, src, job.SourceServer)
	merged := source.MergeSPF(oldSPF, ips, hosts, w.cfg.Migration.MailDNS.SPFInclude)
	if merged.Lookups > 10 {
		lg.Warn("the SPF record of %s needs %d DNS lookups (more than 10 is invalid): %s", sw.Domain, merged.Lookups, merged.Record)
	}
	var published []cp4.Record
	if len(sw.CP4Records) > 0 {
		_ = json.Unmarshal(sw.CP4Records, &published)
	}
	del, upd, add := planMailRecords(w.cfg.Migration.MailDNS, current, published, merged.Record, w.proxyHost())
	for _, r := range del {
		if err := zone.remove(ctx, r); err != nil {
			return fmt.Errorf("remove %s: %w", describeRecord(r), err)
		}
	}
	for _, r := range upd {
		if err := zone.update(ctx, r); err != nil {
			return fmt.Errorf("update %s: %w", describeRecord(r), err)
		}
	}
	for _, r := range add {
		if err := zone.create(ctx, r); err != nil {
			return fmt.Errorf("add %s: %w", describeRecord(r), err)
		}
	}
	where := "CP4 zone"
	if sw.CPanelDNS {
		where = "zone on " + job.SourceServer + " (cPanel DNS cluster)"
	}
	lg.Info("mail records of %s switched to CP4 in its %s: %d removed, %d changed, %d added (SPF: %s)", sw.Domain, where, len(del), len(upd), len(add), merged.Record)
	// cPanel's routing changes once the Xenius nameservers serve the new
	// MX (ensureRouted): until then mail still arrives on cPanel.
	t := time.Now()
	sw.SwitchedAt, sw.Note, sw.UndoneAt = &t, "", nil
	if mv, err := w.st.GetMailMove(job.ID); err == nil {
		sw.CopiedBefore = mv.LastCopyAt
	}
	return w.st.SaveMailSwitch(*sw)
}

// routeRemote makes cPanel deliver the domain's mail to its MX (also mail
// from other accounts on the server), and keeps the routing it had.
func (w *Worker) routeRemote(ctx context.Context, job *store.Job, src remote.Host, sw *store.MailSwitch, lg mailLog) error {
	if sw.RoutingBefore == "" {
		cmd, err := source.MailRoutingCommand(job.CPanelUser, sw.Domain)
		if err != nil {
			return err
		}
		out, err := src.Run(ctx, cmd)
		if err != nil {
			return fmt.Errorf("read cPanel's mail routing: %w", err)
		}
		before, err := source.ParseMailRouting(out)
		if err != nil {
			return fmt.Errorf("read cPanel's mail routing: %w", err)
		}
		if before == "" {
			before = "auto"
		}
		sw.RoutingBefore = before
		_ = w.st.SaveMailSwitch(*sw)
	}
	cmd, err := source.SetMailRoutingCommand(job.CPanelUser, sw.Domain, "remote")
	if err != nil {
		return err
	}
	out, err := src.Run(ctx, cmd)
	if err == nil {
		_, err = source.ParseMailRouting(out)
	}
	if err != nil {
		return fmt.Errorf("make cPanel deliver remotely: %w", err)
	}
	lg.Info("cPanel delivers mail for %s to its MX from now on (was %s)", sw.Domain, sw.RoutingBefore)
	return nil
}

// cpanelIdentity is the cPanel server's addresses and host names: what an
// SPF record names it by.
func (w *Worker) cpanelIdentity(ctx context.Context, src remote.Host, server string) (ips, hosts []string) {
	hosts = []string{src.Addr}
	if out, err := src.Run(ctx, `hostname -I 2>/dev/null; echo; hostname -f 2>/dev/null`); err == nil {
		parts := strings.SplitN(out, "\n", 2)
		ips = strings.Fields(parts[0])
		if len(parts) > 1 {
			hosts = append(hosts, strings.Fields(parts[1])...)
		}
	}
	ips = append(ips, resolve(ctx, src.Addr, w.cfg.Migration.Resolvers)...)
	return ips, hosts
}

// mailMXAddrs are the addresses of the configured MX hosts.
func (w *Worker) mailMXAddrs(ctx context.Context) []string {
	var out []string
	for _, mx := range w.cfg.Migration.MailDNS.MX {
		out = append(out, resolve(ctx, mx.Host, w.cfg.Migration.Resolvers)...)
	}
	return out
}

// restoreMailRecords makes the records the switch owns what they were in
// the snapshot.
func (w *Worker) restoreMailRecords(ctx context.Context, src remote.Host, sw *store.MailSwitch) error {
	var snap []cp4.Record
	if err := json.Unmarshal(sw.Snapshot, &snap); err != nil {
		return err
	}
	zone, err := w.mailZoneOf(ctx, src, sw)
	if err != nil {
		return err
	}
	current, err := zone.records(ctx)
	if err != nil {
		return err
	}
	var owned []cp4.Record
	for _, r := range current {
		if switchOwns(r) {
			owned = append(owned, r)
		}
	}
	added, removed := diffRecords(snap, owned)
	for _, r := range added {
		if err := zone.remove(ctx, r); err != nil {
			return fmt.Errorf("remove %s: %w", describeRecord(r), err)
		}
	}
	for _, r := range removed {
		if err := zone.create(ctx, r); err != nil {
			return fmt.Errorf("put back %s: %w", describeRecord(r), err)
		}
	}
	return nil
}

// diffRecords is what is in after and not in before, and the other way
// round, for any records (mailRecordDiff limits itself to mail records).
func diffRecords(before, after []cp4.Record) (added, removed []cp4.Record) {
	count := map[string]int{}
	for _, r := range before {
		count[recordKey(r)]++
	}
	for _, r := range after {
		if count[recordKey(r)] > 0 {
			count[recordKey(r)]--
			continue
		}
		added = append(added, r)
	}
	left := map[string]int{}
	for _, r := range after {
		left[recordKey(r)]++
	}
	for _, r := range before {
		if left[recordKey(r)] > 0 {
			left[recordKey(r)]--
			continue
		}
		removed = append(removed, r)
	}
	return added, removed
}

// ---- planning and the customer mails ---------------------------------------

// WorkingDaysUntil counts the working days (Monday to Friday) from now
// until t.
func WorkingDaysUntil(now, t time.Time) int {
	n := 0
	for d := now.AddDate(0, 0, 1); !d.After(t); d = d.AddDate(0, 0, 1) {
		if d.Weekday() != time.Saturday && d.Weekday() != time.Sunday {
			n++
		}
	}
	return n
}

// PlanMail plans the mail move of these accounts at `at` and mails each
// customer the announcement. It returns the accounts it planned, and why
// the others were not.
func (w *Worker) PlanMail(ctx context.Context, ids []int, at time.Time) (planned []int, problems map[int]string) {
	problems = map[int]string{}
	for _, id := range ids {
		job, err := w.st.Get(id)
		if err != nil {
			problems[id] = err.Error()
			continue
		}
		lg := &jobLog{st: w.st, job: job, step: store.StepMail}
		sws, err := w.mailSwitches(ctx, job)
		if err != nil {
			problems[id] = err.Error()
			continue
		}
		if revertBlocks(sws) != "" {
			if err := w.finishCopyBack(ctx, job); err != nil {
				problems[id] = err.Error()
				continue
			}
		}
		ok, err := w.st.PlanMailMove(id, at)
		if err != nil {
			problems[id] = err.Error()
			continue
		}
		if !ok {
			problems[id] = "its mail is switched or moved already"
			continue
		}
		planned = append(planned, id)
		lg.Info("mail move planned for %s", at.Local().Format("Mon 02/01/2006 15:04"))
		if err := w.sendAnnouncement(job, sws, at, lg); err != nil {
			problems[id] = "planned, but the announcement was not sent: " + err.Error()
		}
	}
	return planned, problems
}

func (w *Worker) send(job *store.Job, m mail.Message, what string, lg mailLog) (string, error) {
	if m.To == "" {
		return "", fmt.Errorf("this client has no email address")
	}
	sentTo, err := mail.Send(w.cfg.Migration.SMTP, m)
	if err != nil {
		lg.Error("%s to %s failed: %v", what, m.To, err)
		return "", err
	}
	note := fmt.Sprintf("%s sent to %s", what, m.To)
	if sentTo != m.To {
		note += " (test mode: delivered to " + sentTo + ")"
	}
	lg.Info("%s", note)
	return sentTo, nil
}

// MailAnnouncement renders the announcement for an account.
func (w *Worker) MailAnnouncement(job *store.Job, sws []store.MailSwitch, at time.Time) (mail.Message, error) {
	var domains, own []string
	for _, s := range sws {
		domains = append(domains, s.Domain)
		if !s.XeniusDNS {
			own = append(own, s.Domain)
		}
	}
	md := w.cfg.Migration.MailDNS
	return mail.MailAnnounce{To: job.ClientEmail, ClientName: job.ClientName, Language: job.ClientLanguage,
		Domains: domains, Date: at.Local(), OwnDNS: own, ClientHost: md.ClientHost, WebmailURL: md.WebmailURL}.Render()
}

func (w *Worker) sendAnnouncement(job *store.Job, sws []store.MailSwitch, at time.Time, lg mailLog) error {
	m, err := w.MailAnnouncement(job, sws, at)
	if err != nil {
		return err
	}
	if _, err := w.send(job, m, "mail move announcement", lg); err != nil {
		return err
	}
	return w.st.SetAnnounced(job.ID, m.To, time.Now())
}

// MailDNSActionMail renders the records mail (or its reminder).
func (w *Worker) MailDNSActionMail(ctx context.Context, job *store.Job, sws []store.MailSwitch, reminder bool) (mail.Message, error) {
	md := w.cfg.Migration.MailDNS
	var ips, hosts []string
	if src, ok := w.cpanelHost(job.SourceServer); ok {
		ips, hosts = w.cpanelIdentity(ctx, src, job.SourceServer)
	}
	var doms []mail.MailDomainRecords
	for _, s := range sws {
		d := mail.MailDomainRecords{Domain: s.Domain, Nameservers: s.Nameservers}
		for _, mx := range md.MX {
			d.Records = append(d.Records, mail.MailRecord{Type: "MX", Name: s.Domain, Value: fmt.Sprintf("%d %s", mx.Priority, mx.Host)})
		}
		spf := source.MergeSPF(currentSPF(ctx, s.Domain), ips, hosts, md.SPFInclude)
		d.Records = append(d.Records,
			mail.MailRecord{Type: "TXT", Name: s.Domain, Value: spf.Record},
			mail.MailRecord{Type: "SRV", Name: "_autodiscover._tcp." + s.Domain, Value: "0 5 443 " + md.Autodiscover},
			mail.MailRecord{Type: "CNAME", Name: "autoconfig." + s.Domain, Value: md.Autodiscover},
		)
		// Mail apps set up with mail.<domain> keep working through the mail
		// proxy once that name points at it (only when it exists).
		if proxy := w.proxyHost(); proxy != "" && len(resolve(ctx, "mail."+s.Domain, w.cfg.Migration.Resolvers)) > 0 {
			d.Records = append(d.Records, mail.MailRecord{Type: "CNAME", Name: "mail." + s.Domain, Value: proxy})
		}

		var published []cp4.Record
		if len(s.CP4Records) > 0 {
			_ = json.Unmarshal(s.CP4Records, &published)
		}
		for _, r := range published {
			if r.Type == "TXT" && strings.HasSuffix(strings.ToLower(r.Name), "._domainkey") {
				d.Records = append(d.Records, mail.MailRecord{Type: "TXT", Name: r.Name + "." + s.Domain, Value: strings.Trim(r.Content, `"`)})
			}
		}
		doms = append(doms, d)
	}
	sort.Slice(doms, func(i, j int) bool { return doms[i].Domain < doms[j].Domain })
	var sentOn time.Time
	if mv, err := w.st.GetMailMove(job.ID); err == nil && mv.ActionMailAt != nil {
		sentOn = mv.ActionMailAt.Local()
	}
	return mail.MailDNSAction{To: job.ClientEmail, ClientName: job.ClientName, Language: job.ClientLanguage, Domains: doms, Reminder: reminder, SentOn: sentOn}.Render()
}

// currentSPF is a domain's SPF record as the world sees it now.
func currentSPF(ctx context.Context, domain string) string {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	txts, _ := net.DefaultResolver.LookupTXT(ctx, domain)
	for _, t := range txts {
		if source.IsSPF(t) {
			return strings.Trim(t, `"`)
		}
	}
	return ""
}

// sendDNSAction mails the customer the records to set, with a help desk
// ticket the first time.
func (w *Worker) sendDNSAction(ctx context.Context, job *store.Job, sws []store.MailSwitch, reminder bool, lg mailLog) error {
	m, err := w.MailDNSActionMail(ctx, job, sws, reminder)
	if err != nil {
		return err
	}
	mv, _ := w.st.GetMailMove(job.ID)
	if sup := w.cfg.Migration.Support; sup.Ready() && mv.TicketNumber == "" && !reminder && m.To != "" {
		t := supportpal.Ticket{UserEmail: m.To, UserName: job.ClientName, Subject: m.Subject, Text: m.Text}
		if r := w.cfg.Migration.SMTP.RedirectTo; r != "" {
			t = supportpal.Ticket{UserEmail: r, Subject: "[TEST → " + m.To + "] " + m.Subject, Text: m.Text}
		}
		tctx, cancel := context.WithTimeout(ctx, time.Minute)
		tk, err := supportpal.CreateTicket(tctx, sup, t)
		cancel()
		if err != nil {
			return fmt.Errorf("help desk ticket: %w", err)
		}
		lg.Info("help desk ticket #%s opened for the mail move", tk.Number)
		if w.cfg.Migration.SMTP.RedirectTo == "" {
			_ = w.st.SetMailTicket(job.ID, tk.ID, tk.Number)
		}
	}
	if reminder {
		if _, err := w.send(job, m, fmt.Sprintf("reminder %d of the records to set", mv.Reminders+1), lg); err != nil {
			return err
		}
		return w.st.CountReminder(job.ID, time.Now())
	}
	if _, err := w.send(job, m, "mail with the records to set", lg); err != nil {
		return err
	}
	return w.st.MarkMailMove(job.ID, "action_mail_at", time.Now())
}

// MovedMail renders the mail with the new settings for these domains (all
// of the account's when domains is empty).
func (w *Worker) MovedMail(job *store.Job, domains []string) (mail.Message, error) {
	boxes, err := w.st.Mailboxes(job.ID)
	if err != nil {
		return mail.Message{}, err
	}
	if len(domains) == 0 {
		sws, err := w.st.MailSwitches(job.ID)
		if err != nil {
			return mail.Message{}, err
		}
		for _, s := range sws {
			if s.StoppedAt == nil {
				domains = append(domains, s.Domain)
			}
		}
	}
	// The mailboxes in CP4 of those domains; each logs in with its address.
	var moved []string
	for _, b := range boxes {
		if b.Status == store.ItemCreated && slices.Contains(domains, b.Domain) {
			moved = append(moved, b.Address)
		}
	}
	md := w.cfg.Migration.MailDNS
	return mail.MailMoved{To: job.ClientEmail, ClientName: job.ClientName, Language: job.ClientLanguage, Domains: domains,
		Mailboxes: moved, ClientHost: md.ClientHost, WebmailURL: md.WebmailURL}.Render()
}

func (w *Worker) sendMoved(job *store.Job, domains []string, lg mailLog) error {
	m, err := w.MovedMail(job, domains)
	if err != nil {
		return err
	}
	if _, err := w.send(job, m, "mail with the new settings", lg); err != nil {
		return err
	}
	return w.st.MarkMailMove(job.ID, "moved_mail_at", time.Now())
}

// RemindMail sends the reminder of the records now, for the domains still
// waiting.
func (w *Worker) RemindMail(ctx context.Context, id int) error {
	job, err := w.st.Get(id)
	if err != nil {
		return err
	}
	sws, err := w.st.MailSwitches(id)
	if err != nil {
		return err
	}
	var waiting []store.MailSwitch
	for _, s := range sws {
		if s.SwitchedAt == nil && !s.XeniusDNS && s.StoppedAt == nil {
			waiting = append(waiting, s)
		}
	}
	if len(waiting) == 0 {
		return fmt.Errorf("no domain waits for the customer")
	}
	return w.sendDNSAction(ctx, job, waiting, true, &jobLog{st: w.st, job: job, step: store.StepMail})
}

// SwitchMailNow moves an account's planned date to now: the schedule
// switches it at its next round (after the same checks).
func (w *Worker) SwitchMailNow(ctx context.Context, id int) error {
	job, err := w.st.Get(id)
	if err != nil {
		return err
	}
	if err := w.finishCopyBack(ctx, job); err != nil {
		return err
	}
	ok, err := w.st.PlanMailMove(id, time.Now().Add(-time.Second))
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("its mail is switched or moved already")
	}
	return nil
}
