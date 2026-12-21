package worker

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/xenius/cpanel-migration/internal/config"
	"github.com/xenius/cpanel-migration/internal/mail"
	"github.com/xenius/cpanel-migration/internal/source"
	"github.com/xenius/cpanel-migration/internal/store"
)

// Revert to cPanel: an operator puts an account's mail back on its cPanel
// server after (some of) its domains switched. The switched domains get
// their records (Xenius DNS) and cPanel's routing back as they were before
// the switch, and the domains still waited for are stopped. The mailboxes
// in CP4 stay as they are: what arrived there since the switch is copied
// back to cPanel (followRevert), never deleted on the mail server. The
// account is ROLLED_BACK and can be planned again once that is done.

const (
	// copyBackWhileWaiting is how often a reverted domain whose MX still
	// points at the new servers (own DNS) has its mail copied back.
	copyBackWhileWaiting = time.Hour
	// mxBackAlertAfter: the customer has not pointed the MX back this long
	// after the revert: an operator calls them.
	mxBackAlertAfter = 3 * 24 * time.Hour
	// copyBackFailed starts the BackNote of a copy back that failed.
	copyBackFailed = "copy back failed"
)

// backPending reports whether a reverted domain's mail is still being
// copied back to cPanel.
func backPending(sw store.MailSwitch) bool {
	return sw.UndoneAt != nil && sw.SwitchedAt == nil && sw.BackCopies < len(catchUpAt)
}

// mxBack reports whether a domain's mail no longer arrives on the new
// servers.
func mxBack(st mxState) bool { return st == mxCPanel || st == mxElsewhere }

// backCopyDue says whether a reverted domain's next copy back is due, and
// whether it counts: every hour while its MX still points at the new
// servers, then on the catch-up schedule from when it points at cPanel
// again (at once for a domain on Xenius DNS).
func backCopyDue(sw store.MailSwitch, now time.Time) (due, counts bool) {
	if !backPending(sw) {
		return false, false
	}
	if sw.MXBackAt == nil {
		return sw.BackCopyAt == nil || now.Sub(*sw.BackCopyAt) >= copyBackWhileWaiting, false
	}
	return !now.Before(sw.MXBackAt.Add(catchUpAt[sw.BackCopies])), true
}

// revertBlocks says why an account cannot be planned again yet ("" when it
// can): a new mirror to CP4 would delete there what is not copied back
// (see finishCopyBack).
func revertBlocks(sws []store.MailSwitch) string {
	var doms []string
	for _, s := range sws {
		if backPending(s) {
			doms = append(doms, s.Domain)
		}
	}
	if len(doms) == 0 {
		return ""
	}
	return fmt.Sprintf("the mail of %s is still being copied back to cPanel after the revert: plan the move again once that is done", strings.Join(doms, ", "))
}

// finishCopyBack ends the copy back of a reverted account early, when an
// operator plans its move again: for each domain still copied back it runs
// the last copy back now and marks it done. Only for domains whose mail no
// longer arrives on the new servers (MXBackAt); one whose MX still points
// there, or whose last copy back fails, keeps the move from being planned.
func (w *Worker) finishCopyBack(ctx context.Context, job *store.Job) error {
	sws, err := w.st.MailSwitches(job.ID)
	if err != nil {
		return err
	}
	lg := &jobLog{st: w.st, job: job, step: store.StepMail}
	for i := range sws {
		sw := &sws[i]
		if !backPending(*sw) {
			continue
		}
		if sw.MXBackAt == nil {
			return fmt.Errorf("the MX of %s still points at the new mail servers since the revert: its mail is copied back to cPanel every hour until it points at cPanel, and the move cannot be planned again before", sw.Domain)
		}
		w.copyBackDomain(ctx, job, sw, true, time.Now(), lg)
		if strings.HasPrefix(sw.BackNote, copyBackFailed) {
			return fmt.Errorf("the last copy back of %s before planning again failed: %s", sw.Domain, sw.BackNote)
		}
		sw.BackCopies = len(catchUpAt)
		if err := w.st.SaveMailSwitch(*sw); err != nil {
			return err
		}
		lg.Info("copy back of %s finished early: the move is planned again (%s)", sw.Domain, sw.BackNote)
	}
	return nil
}

// RevertMail puts an account's mail back on its cPanel server, keeping the
// mailboxes in CP4. notify mails the customer what changes for them (the
// records to set back for domains on their own DNS).
func (w *Worker) RevertMail(ctx context.Context, id int, notify bool) error {
	job, err := w.st.Get(id)
	if err != nil {
		return err
	}
	if webBusy[job.Status] {
		return fmt.Errorf("the website migration of this account is in a step: revert the mail when it is done (both change the DNS zone)")
	}
	lg := &jobLog{st: w.st, job: job, step: store.StepMail}
	src, ok := w.cpanelHost(job.SourceServer)
	if !ok {
		return fmt.Errorf("the cPanel server %s is not configured", job.SourceServer)
	}
	sws, err := w.st.MailSwitches(id)
	if err != nil {
		return err
	}
	switched := 0
	for _, sw := range sws {
		if sw.SwitchedAt != nil {
			switched++
		}
	}
	if switched == 0 {
		return fmt.Errorf("no domain of this account switched: stop the move instead")
	}
	// What the customer is told comes from the state before the revert.
	var msg mail.Message
	var msgErr error
	if notify {
		msg, msgErr = w.RevertedMail(ctx, job, sws)
	}
	var problems []string
	now := time.Now()
	reverted := 0
	for i := range sws {
		sw := &sws[i]
		if sw.SwitchedAt == nil {
			if sw.StoppedAt == nil && sw.UndoneAt == nil {
				t := now
				sw.StoppedAt = &t
				_ = w.st.SaveMailSwitch(*sw)
				lg.Info("%s: no longer waiting for the customer's records (the move was reverted); its mail stays on cPanel", sw.Domain)
			}
			continue
		}
		restored := false
		switch {
		case sw.XeniusDNS && len(sw.Snapshot) > 0:
			if err := w.restoreMailRecords(ctx, src, sw); err != nil {
				problems = append(problems, fmt.Sprintf("%s: %v", sw.Domain, err))
				continue
			}
			restored = true
			lg.Info("mail records of %s put back as they were before the switch", sw.Domain)
			// The website may have moved to CP4 since the switch (a zone on
			// the cPanel DNS cluster was put back whole: nothing to keep).
			if sw.CPanelDNS {
				break
			}
			if err := w.keepMailAfterUndo(ctx, job, w.cpanelAddrs(ctx, src, job.SourceServer), sw.Domain, lg); err != nil {
				problems = append(problems, fmt.Sprintf("%s: %v", sw.Domain, err))
			}
		case sw.XeniusDNS:
			problems = append(problems, fmt.Sprintf("%s: its records before the switch were not kept: point its MX back at cPanel by hand", sw.Domain))
		default:
			lg.Warn("%s uses the customer's own nameservers: its MX is theirs to change back; until then its mail is copied back to cPanel every hour", sw.Domain)
		}
		if routing := sw.RoutingBefore; routing != "" {
			cmd, err := source.SetMailRoutingCommand(job.CPanelUser, sw.Domain, routing)
			if err == nil {
				var out string
				if out, err = src.Run(ctx, cmd); err == nil {
					_, err = source.ParseMailRouting(out)
				}
			}
			if err != nil {
				problems = append(problems, fmt.Sprintf("%s: cPanel routing: %v", sw.Domain, err))
			} else {
				lg.Info("cPanel delivers mail for %s as before (%s)", sw.Domain, routing)
			}
		}
		t := now
		sw.SwitchedAt, sw.MXSeenAt, sw.UndoneAt, sw.CatchUps, sw.Snapshot = nil, nil, &t, 0, nil
		sw.RoutedAt, sw.MovedMailAt, sw.MXState, sw.MXCheckedAt, sw.SPFMailAt = nil, nil, "", nil, nil
		sw.ProxyAt, sw.ProxyNote = nil, "" // the proxy keeps the name; a new switch finds it there
		sw.BackCopies, sw.BackCopyAt, sw.BackNote, sw.MXBackAt = 0, nil, "", nil
		if restored {
			sw.MXBackAt = &t
		}
		_ = w.st.SaveMailSwitch(*sw)
		reverted++
	}
	if reverted > 0 {
		if err := w.st.ResetMailMove(id); err != nil {
			problems = append(problems, err.Error())
		}
		lg.Warn("mail reverted to cPanel by an operator: the mailboxes in CP4 stay, and what arrived there since the switch is copied back to cPanel")
		switch {
		case !notify:
		case msgErr != nil:
			problems = append(problems, "the mail to the customer: "+msgErr.Error())
		default:
			if _, err := w.send(job, msg, "mail about the revert to cPanel", lg); err != nil {
				problems = append(problems, "the mail to the customer: "+err.Error())
			}
		}
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

// followRevert copies back to cPanel what arrives on the mail server for
// the reverted domains, watches the MX of those on the customer's own DNS
// until it points at cPanel again, and keeps the operator's alert.
func (w *Worker) followRevert(ctx context.Context, job *store.Job, mv store.MailMove, now time.Time, lg mailLog) {
	sws, err := w.st.MailSwitches(job.ID)
	if err != nil {
		return
	}
	var alerts []string
	var cp4Addrs, cpAddrs []string
	for i := range sws {
		sw := &sws[i]
		if sw.SwitchedAt != nil {
			alerts = append(alerts, fmt.Sprintf("%s is still switched to CP4: its revert failed. Revert again", sw.Domain))
			continue
		}
		if !backPending(*sw) {
			continue
		}
		if revertMXDue(*sw, now) {
			if cp4Addrs == nil {
				src, ok := w.cpanelHost(job.SourceServer)
				if !ok {
					return
				}
				cp4Addrs, cpAddrs = w.newMXAddrs(ctx), w.cpanelAddrs(ctx, src, job.SourceServer)
			}
			if msg, warn := applyRevertMX(sw, w.mxStateOf(ctx, sw.Domain, cp4Addrs, cpAddrs), now); warn {
				lg.Warn("%s", msg)
			} else if msg != "" {
				lg.Info("%s", msg)
			}
			_ = w.st.SaveMailSwitch(*sw)
		}
		if a := revertMXAlert(*sw); a != "" {
			alerts = append(alerts, a)
		}
		if due, counts := backCopyDue(*sw, now); due && tryDue(fmt.Sprintf("%d:back:%s", job.ID, sw.Domain), now, copyBackWhileWaiting) {
			w.copyBackDomain(ctx, job, sw, counts, now, lg)
		}
		if strings.HasPrefix(sw.BackNote, copyBackFailed) {
			alerts = append(alerts, fmt.Sprintf("copying the mail of %s back to cPanel: %s", sw.Domain, sw.BackNote))
		}
		if sw.MXBackAt == nil && now.Sub(*sw.UndoneAt) >= mxBackAlertAfter {
			alerts = append(alerts, fmt.Sprintf("the MX of %s still points at the new mail servers since the revert of %s: ask the customer to set the records back (its mail is copied back to cPanel every hour until then)",
				sw.Domain, sw.UndoneAt.Local().Format("02/01")))
		}
	}
	w.storeAlerts(job, mv, alerts, lg)
}

// revertMXDue says whether a reverted domain's MX is looked at now: every
// few minutes while its mail is copied back, until it points at cPanel.
func revertMXDue(sw store.MailSwitch, now time.Time) bool {
	if !backPending(sw) || (sw.MXBackAt != nil && mxState(sw.MXState) == mxCPanel) {
		return false
	}
	return sw.MXCheckedAt == nil || now.Sub(*sw.MXCheckedAt) >= mxWatchEvery
}

// applyRevertMX records what a look at a reverted domain's MX found: once
// the mail no longer arrives on the new servers the counted copies back
// start; if the MX points at them again, the hourly copies come back. It
// returns what to log ("" for nothing), and whether as a warning.
func applyRevertMX(sw *store.MailSwitch, st mxState, now time.Time) (msg string, warn bool) {
	t := now
	sw.MXCheckedAt = &t
	if st == mxUnknown {
		return "", false
	}
	before := mxState(sw.MXState)
	sw.MXState = string(st)
	switch {
	case mxBack(st) && sw.MXBackAt == nil:
		sw.MXBackAt = &t
		msg = fmt.Sprintf("the MX of %s %s: its mail no longer arrives on the new mail servers and is copied back %d more times over the next days", sw.Domain, mxStateText[st], len(catchUpAt)-sw.BackCopies)
		return msg, st == mxElsewhere
	case !mxBack(st) && sw.MXBackAt != nil:
		sw.MXBackAt = nil
		return fmt.Sprintf("the MX of %s %s again: its mail is copied back to cPanel every hour until it points at cPanel", sw.Domain, mxStateText[st]), true
	case st != before && before != "":
		return fmt.Sprintf("the MX of %s now %s", sw.Domain, mxStateText[st]), st == mxElsewhere
	}
	return "", false
}

// revertMXAlert is the alert for a reverted domain whose MX points at
// neither the new servers nor cPanel: its mail may not arrive at all.
func revertMXAlert(sw store.MailSwitch) string {
	if !backPending(sw) || mxState(sw.MXState) != mxElsewhere {
		return ""
	}
	return fmt.Sprintf("the MX of %s %s since the revert: its mail may not arrive. Check the customer's records: the MX at mail.%s, and mail.%s an A record on the cPanel server",
		sw.Domain, mxStateText[mxElsewhere], sw.Domain, sw.Domain)
}

// copyBackDomain copies what arrived on the mail server for a reverted
// domain's mailboxes back to cPanel. A copy that counts moves the schedule
// on only when every mailbox worked; a failed one is tried again in an hour.
func (w *Worker) copyBackDomain(ctx context.Context, job *store.Job, sw *store.MailSwitch, counts bool, now time.Time, lg mailLog) {
	t := now
	sw.BackCopyAt = &t
	src, err := w.sourceHost(ctx, job, &jobLog{st: w.st, job: job, step: store.StepMail})
	if err != nil {
		sw.BackNote = clipMsg(copyBackFailed+": "+err.Error(), 400)
		_ = w.st.SaveMailSwitch(*sw)
		return
	}
	boxes, err := w.st.Mailboxes(job.ID)
	if err != nil {
		return
	}
	// The mail server held both sides alike at the last mirror before the
	// switch: what changed there after it is listed (0: everything).
	var since int64
	if sw.CopiedBefore != nil {
		since = sw.CopiedBefore.Unix()
	}
	mt := w.cfg.Migration.MailTarget
	copied, failed := 0, 0
	var gone []string
	for _, b := range boxes {
		if b.Domain != sw.Domain || b.Status != store.ItemCreated || b.CP4Username == "" {
			continue
		}
		if !b.OnCPanel {
			gone = append(gone, b.Address)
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
			Dest:       mt.MailboxPath(b.CP4Username), BWLimitKBps: mt.BWLimitKBps,
		}
		cmd, err := source.MailCopyBackCommand(c, since)
		if err != nil {
			failed++
			lg.Warn("copy back of %s: %v", b.Address, err)
			continue
		}
		out, err := src.Run(ctx, cmd)
		if err != nil && strings.Contains(err.Error(), "no Maildir at") {
			gone = append(gone, b.Address)
			continue
		}
		if err != nil {
			failed++
			lg.Warn("copy back of %s: %v", b.Address, err)
			continue
		}
		_, n := source.ParseCopyBack(out)
		copied += n
	}
	note := fmt.Sprintf("%d message(s) copied back to cPanel", copied)
	if len(gone) > 0 {
		note += fmt.Sprintf("; not on cPanel any more, so their mail stays on the mail server: %s", strings.Join(gone, ", "))
	}
	if failed > 0 {
		note = fmt.Sprintf("%s for %d mailbox(es), tried again in an hour; %s", copyBackFailed, failed, note)
	} else if counts {
		sw.BackCopies++
	}
	sw.BackNote = clipMsg(note, 480)
	_ = w.st.SaveMailSwitch(*sw)
	switch {
	case counts && failed == 0:
		lg.Info("copy back %d of %d for %s: %s", sw.BackCopies, len(catchUpAt), sw.Domain, note)
	case copied > 0 || failed > 0:
		lg.Info("copy back for %s (its MX still points at the new mail servers): %s", sw.Domain, note)
	}
}

// RevertedMail renders the mail about a revert for these domains (the
// switched ones go back; own-DNS ones still waited for are told to leave
// their DNS alone).
func (w *Worker) RevertedMail(ctx context.Context, job *store.Job, sws []store.MailSwitch) (mail.Message, error) {
	md := w.cfg.Migration.MailDNS
	mv, _ := w.st.GetMailMove(job.ID)
	var domains, ignore []string
	var since time.Time
	var own []mail.RevertRecords
	ip := ""
	for _, s := range sws {
		switch {
		case s.SwitchedAt != nil:
			domains = append(domains, s.Domain)
			if since.IsZero() || s.SwitchedAt.Before(since) {
				since = *s.SwitchedAt
			}
			if s.XeniusDNS {
				continue
			}
			if ip == "" {
				if ip = w.cpanelIPv4(ctx, job); ip == "" {
					return mail.Message{}, fmt.Errorf("the public address of %s is not known, so the records to set back cannot be given", job.SourceServer)
				}
			}
			own = append(own, w.revertRecords(ctx, md, s, ip))
		case !s.XeniusDNS && s.StoppedAt == nil && s.UndoneAt == nil && mv.ActionMailAt != nil:
			ignore = append(ignore, s.Domain)
		}
	}
	if len(domains) == 0 {
		return mail.Message{}, fmt.Errorf("no domain of this account switched")
	}
	return mail.MailReverted{To: job.ClientEmail, ClientName: job.ClientName, Language: job.ClientLanguage, Domains: domains,
		Since: since.Local(), ClientHost: md.ClientHost, OwnDNS: own, Ignore: ignore}.Render()
}

// revertRecords are the records a customer sets and removes to point a
// domain's mail back at the cPanel server (ip): as cPanel sets them up,
// the MX at mail.<domain>, which points at the server. What the switch
// asked for goes: the new MX, and the mail proxy, autodiscover and
// autoconfig names where they point at ours.
func (w *Worker) revertRecords(ctx context.Context, md config.MailDNS, s store.MailSwitch, ip string) mail.RevertRecords {
	d := s.Domain
	r := mail.RevertRecords{Domain: d, Nameservers: s.Nameservers, Set: []mail.MailRecord{
		{Type: "MX", Name: d, Value: "0 mail." + d},
		{Type: "A", Name: "mail." + d, Value: ip},
	}}
	for _, mx := range md.MX {
		r.Remove = append(r.Remove, mail.MailRecord{Type: "MX", Name: d, Value: fmt.Sprintf("%d %s", mx.Priority, mx.Host)})
	}
	resolvers := w.cfg.Migration.Resolvers
	if proxy := w.proxyHost(); proxy != "" && lookupCNAME(ctx, "mail."+d, resolvers) == strings.ToLower(strings.TrimSuffix(proxy, ".")) {
		r.Remove = append(r.Remove, mail.MailRecord{Type: "CNAME", Name: "mail." + d, Value: proxy})
	}
	if ad := strings.TrimSuffix(md.Autodiscover, "."); ad != "" {
		if _, srvs, err := net.DefaultResolver.LookupSRV(ctx, "autodiscover", "tcp", d); err == nil && len(srvs) > 0 && strings.EqualFold(strings.TrimSuffix(srvs[0].Target, "."), ad) {
			r.Remove = append(r.Remove, mail.MailRecord{Type: "SRV", Name: "_autodiscover._tcp." + d, Value: fmt.Sprintf("%d %d %d %s", srvs[0].Priority, srvs[0].Weight, srvs[0].Port, ad)})
		}
		if lookupCNAME(ctx, "autoconfig."+d, resolvers) == strings.ToLower(ad) {
			r.Remove = append(r.Remove, mail.MailRecord{Type: "CNAME", Name: "autoconfig." + d, Value: ad})
		}
	}
	return r
}

// cpanelIPv4 is the public IPv4 address mail reaches the account's cPanel
// server on ("" when unknown).
func (w *Worker) cpanelIPv4(ctx context.Context, job *store.Job) string {
	if ip := job.Target.SourceIP; ip != "" {
		return ip
	}
	src, ok := w.cpanelHost(job.SourceServer)
	if !ok {
		return ""
	}
	for _, a := range w.cpanelAddrs(ctx, src, job.SourceServer) {
		if ip := net.ParseIP(a); ip != nil && ip.To4() != nil && !ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
			return a
		}
	}
	return ""
}
