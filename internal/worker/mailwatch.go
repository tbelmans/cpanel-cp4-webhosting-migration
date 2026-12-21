package worker

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/xenius/cpanel-migration/internal/dnscheck"
	"github.com/xenius/cpanel-migration/internal/mail"
	"github.com/xenius/cpanel-migration/internal/mailproxy"
	"github.com/xenius/cpanel-migration/internal/remote"
	"github.com/xenius/cpanel-migration/internal/source"
	"github.com/xenius/cpanel-migration/internal/store"
)

// What the mail move watches while a customer on their own nameservers is
// to change the records, and after they did: the MX (also once switched,
// until the move is done), cPanel's routing, the SPF record, the
// nameservers (a domain that moves to Xenius DNS is switched by us), the
// mailboxes and passwords on cPanel (part 1 and the hash file, again every
// day), the reminders, and what an operator has to look at (the alert).

const (
	overdueAfter    = 21 * 24 * time.Hour // a customer has not switched: an operator calls them
	mxWatchEvery    = 10 * time.Minute    // a switched own-DNS domain's MX is looked at again this often
	routeAlertAfter = time.Hour           // cPanel's routing not set this long after the switch: alert
	retryMailEvery  = time.Hour           // a customer mail that failed is tried again this often
	spfGrace        = 24 * time.Hour      // after the MX switch, the SPF record may lag this long
	dailyEvery      = 24 * time.Hour      // nameservers, part 1 and the hash file while waiting
)

// reminderAt are the reminders of the records, counted from the first
// records mail.
var reminderAt = []time.Duration{3 * 24 * time.Hour, 7 * 24 * time.Hour, 14 * 24 * time.Hour}

// ---- the MX ------------------------------------------------------------------

// mxState is where a domain's MX records send its mail.
type mxState string

const (
	mxUnknown   mxState = ""           // no answer from DNS
	mxCP4       mxState = "cp4"        // the best MX is the new mail servers; the cPanel server is not listed
	mxCP4Backup mxState = "cp4+cpanel" // the same, with the cPanel server still listed at a worse preference
	mxShared    mxState = "shared"     // the new servers and the cPanel server share the best preference
	mxCPanel    mxState = "cpanel"     // the best MX is the cPanel server
	mxElsewhere mxState = "elsewhere"  // neither
)

// switched reports whether the domain's mail arrives on the new servers.
// With the cPanel server at the same preference it does not: half the mail
// would go to cPanel, which sends it on to the MX, possibly itself.
func (s mxState) switched() bool { return s == mxCP4 || s == mxCP4Backup }

var mxStateText = map[mxState]string{
	mxCP4:       "points at the new mail servers",
	mxCP4Backup: "points at the new mail servers, with the old cPanel server still listed as a backup",
	mxShared:    "lists the new mail servers and the old cPanel server at the same preference",
	mxCPanel:    "points at the old cPanel server",
	mxElsewhere: "points at neither the new mail servers nor the old cPanel server",
}

// classifyMX says where a domain's MX records send its mail: cp4 are the
// addresses of the new MX hosts, cpanel those of the account's cPanel
// server, addrsOf resolves a host.
func classifyMX(records []*net.MX, domain string, addrsOf func(string) []string, cp4, cpanel []string) mxState {
	if len(cp4) == 0 {
		return mxUnknown
	}
	seen := map[string][]string{}
	hit := func(host string, set []string) bool {
		addrs, ok := seen[host]
		if !ok {
			addrs = addrsOf(host)
			seen[host] = addrs
		}
		for _, a := range addrs {
			if slices.Contains(set, a) {
				return true
			}
		}
		return false
	}
	var bestCP4, bestCPanel bool
	for _, h := range bestMX(records, domain) {
		bestCP4 = bestCP4 || hit(h, cp4)
		bestCPanel = bestCPanel || hit(h, cpanel)
	}
	anyCPanel := bestCPanel
	for _, r := range records {
		if h := strings.ToLower(strings.TrimSuffix(r.Host, ".")); h != "" && hit(h, cpanel) {
			anyCPanel = true
		}
	}
	switch {
	case bestCP4 && bestCPanel:
		return mxShared
	case bestCP4 && anyCPanel:
		return mxCP4Backup
	case bestCP4:
		return mxCP4
	case bestCPanel:
		return mxCPanel
	}
	return mxElsewhere
}

// mxStateOf looks a domain's MX up and classifies it; mxUnknown when DNS
// gave no usable answer.
func (w *Worker) mxStateOf(ctx context.Context, domain string, cp4, cpanel []string) mxState {
	records, _, err := lookupMX(ctx, domain, w.cfg.Migration.Resolvers)
	if err != nil {
		return mxUnknown
	}
	return classifyMX(records, domain, func(h string) []string { return resolve(ctx, h, w.cfg.Migration.Resolvers) }, cp4, cpanel)
}

type cachedAddrs struct {
	addrs []string
	at    time.Time
}

var addrCache = struct {
	sync.Mutex
	m map[string]cachedAddrs
}{m: map[string]cachedAddrs{}}

// cached keeps a non-empty answer of f for an hour under key.
func cached(key string, f func() []string) []string {
	addrCache.Lock()
	c, ok := addrCache.m[key]
	addrCache.Unlock()
	if ok && time.Since(c.at) < time.Hour {
		return c.addrs
	}
	addrs := f()
	if len(addrs) > 0 {
		addrCache.Lock()
		addrCache.m[key] = cachedAddrs{addrs, time.Now()}
		addrCache.Unlock()
	}
	return addrs
}

// cpanelAddrs are the cPanel server's addresses (cached).
func (w *Worker) cpanelAddrs(ctx context.Context, src remote.Host, server string) []string {
	return cached("cpanel:"+server, func() []string {
		ips, _ := w.cpanelIdentity(ctx, src, server)
		return ips
	})
}

// newMXAddrs are the addresses of the configured MX hosts (cached).
func (w *Worker) newMXAddrs(ctx context.Context) []string {
	return cached("mx", func() []string { return w.mailMXAddrs(ctx) })
}

// watchMX looks at a domain's MX and stores what it found when that
// changed (or the last stored look is old). It returns the state, the last
// known one when DNS gave no answer.
func (w *Worker) watchMX(ctx context.Context, sw *store.MailSwitch, cp4, cpanel []string, now time.Time, lg mailLog) mxState {
	st := w.mxStateOf(ctx, sw.Domain, cp4, cpanel)
	if st == mxUnknown {
		return mxState(sw.MXState)
	}
	changed := string(st) != sw.MXState
	if changed && sw.MXState != "" {
		if sw.SwitchedAt != nil && !st.switched() {
			lg.Error("the MX of %s now %s, after its switch: its mail may bounce", sw.Domain, mxStateText[st])
		} else {
			lg.Info("the MX of %s now %s", sw.Domain, mxStateText[st])
		}
	}
	if changed || sw.MXCheckedAt == nil || now.Sub(*sw.MXCheckedAt) >= mxWatchEvery {
		t := now
		sw.MXState, sw.MXCheckedAt = string(st), &t
		_ = w.st.SaveMailSwitch(*sw)
	}
	return st
}

// ---- once a domain switched ---------------------------------------------------

// tries remembers when a retried action was last tried (job and what), so
// a failing one is not tried every minute.
var tries sync.Map

func tryDue(key string, now time.Time, every time.Duration) bool {
	if v, ok := tries.Load(key); ok && now.Sub(v.(time.Time)) < every {
		return false
	}
	tries.Store(key, now)
	return true
}

// ensureRouted makes cPanel deliver a switched domain's mail to its MX,
// trying again every few minutes until it works. A domain on Xenius DNS
// waits until every Xenius nameserver serves its new MX: before that its
// mail still arrives on cPanel, which would refuse it as a relay.
func (w *Worker) ensureRouted(ctx context.Context, job *store.Job, src remote.Host, sw *store.MailSwitch, now time.Time, lg mailLog) (alert string) {
	if sw.RoutedAt != nil || sw.SwitchedAt == nil {
		return ""
	}
	if sw.XeniusDNS {
		if ok, why := w.mxServed(ctx, sw.Domain, sw.Nameservers); !ok {
			if now.Sub(*sw.SwitchedAt) >= routeAlertAfter {
				return fmt.Sprintf("the Xenius nameservers do not serve the new MX of %s yet, %s after its switch (%s): cPanel keeps its mail meanwhile and the catch-ups copy it",
					sw.Domain, now.Sub(*sw.SwitchedAt).Round(time.Minute), why)
			}
			return ""
		}
		// Resolvers may still hand out the old MX for its TTL: cPanel keeps
		// accepting the domain's mail until that has run out.
		first, seen := servedSince.LoadOrStore(fmt.Sprintf("%d:%s", job.ID, sw.Domain), now)
		if !seen {
			lg.Info("the nameservers of %s serve its new MX, %s after its switch: cPanel delivers it remotely in %s, once the old MX has expired in resolvers",
				sw.Domain, now.Sub(*sw.SwitchedAt).Round(time.Minute), routeGrace(sw))
		}
		if now.Sub(first.(time.Time)) < routeGrace(sw) {
			return ""
		}
	}
	if tryDue(fmt.Sprintf("%d:route:%s", job.ID, sw.Domain), now, 5*time.Minute) {
		if err := w.routeRemote(ctx, job, src, sw, lg); err != nil {
			if !strings.Contains(sw.Note, "routing") {
				lg.Warn("%s: %v (tried again every 5 minutes)", sw.Domain, err)
			}
			sw.Note = "cPanel routing: " + clipMsg(err.Error(), 300)
		} else {
			t := now
			sw.RoutedAt = &t
			if strings.HasPrefix(sw.Note, "cPanel routing") {
				sw.Note = ""
			}
		}
		_ = w.st.SaveMailSwitch(*sw)
	}
	if sw.RoutedAt == nil && now.Sub(*sw.SwitchedAt) >= routeAlertAfter {
		return fmt.Sprintf("cPanel still delivers mail for %s locally: its routing could not be set to remote since the switch (%s), so mail sent from the cPanel server stays there", sw.Domain, sw.Note)
	}
	return ""
}

// spfOK remembers the last SPF check of a switched own-DNS domain.
var spfOK sync.Map

// checkSPF asks the customer once more for the SPF record when, a day
// after their MX switch, it still lacks the new include.
func (w *Worker) checkSPF(ctx context.Context, job *store.Job, sw *store.MailSwitch, now time.Time, lg mailLog) (alert string) {
	include := w.cfg.Migration.MailDNS.SPFInclude
	if sw.XeniusDNS || sw.MXSeenAt == nil || include == "" || now.Sub(*sw.MXSeenAt) < spfGrace {
		return ""
	}
	key := fmt.Sprintf("%d:spf:%s", job.ID, sw.Domain)
	if tryDue(key, now, time.Hour) {
		spfOK.Store(key, spfHasInclude(currentSPF(ctx, sw.Domain), include))
	}
	ok, _ := spfOK.Load(key)
	if ok == true {
		return ""
	}
	if sw.SPFMailAt == nil && tryDue(key+":mail", now, retryMailEvery) {
		if err := w.sendSPFMail(ctx, job, *sw, lg); err == nil {
			t := now
			sw.SPFMailAt = &t
			_ = w.st.SaveMailSwitch(*sw)
		}
	}
	asked := "the customer was asked for it"
	if sw.SPFMailAt == nil {
		asked = "the mail asking for it could not be sent"
	}
	return fmt.Sprintf("the SPF record of %s still lacks include:%s (%s): mail sent from the new platform may be refused", sw.Domain, include, asked)
}

func spfHasInclude(spf, include string) bool {
	for _, f := range strings.Fields(strings.ToLower(spf)) {
		if strings.TrimLeft(f, "+") == "include:"+strings.ToLower(include) {
			return true
		}
	}
	return false
}

// sendSPFMail mails the customer the SPF record alone.
func (w *Worker) sendSPFMail(ctx context.Context, job *store.Job, sw store.MailSwitch, lg mailLog) error {
	var ips, hosts []string
	if src, ok := w.cpanelHost(job.SourceServer); ok {
		ips, hosts = w.cpanelIdentity(ctx, src, job.SourceServer)
	}
	spf := source.MergeSPF(currentSPF(ctx, sw.Domain), ips, hosts, w.cfg.Migration.MailDNS.SPFInclude)
	m, err := mail.MailDNSAction{To: job.ClientEmail, ClientName: job.ClientName, Language: job.ClientLanguage, SPFOnly: true,
		Domains: []mail.MailDomainRecords{{Domain: sw.Domain, Nameservers: sw.Nameservers, Records: []mail.MailRecord{{Type: "TXT", Name: sw.Domain, Value: spf.Record}}}},
	}.Render()
	if err != nil {
		return err
	}
	_, err = w.send(job, m, "mail asking for the SPF record of "+sw.Domain, lg)
	return err
}

// ---- while the customer's DNS is waited for ----------------------------------

// checkNameservers looks at a waiting domain's nameservers once a day: when
// it moved to Xenius DNS, cpmigrate switches its records itself.
func (w *Worker) checkNameservers(ctx context.Context, job *store.Job, src remote.Host, sw *store.MailSwitch, now time.Time, lg mailLog) {
	if sw.NSCheckedAt != nil && now.Sub(*sw.NSCheckedAt) < dailyEvery {
		return
	}
	r, err := dnscheck.Lookup(ctx, sw.Domain, w.cfg.Migration.Resolvers, w.cfg.Migration.XeniusNameservers, w.cfg.Migration.XeniusNSMin)
	t := now
	sw.NSCheckedAt = &t
	if err == nil {
		sw.Nameservers = r.Nameservers
	}
	_ = w.st.SaveMailSwitch(*sw)
	if err != nil || !r.IsXenius {
		return
	}
	lg.Info("%s moved to Xenius nameservers while its MX change was waited for: cpmigrate switches its records itself", sw.Domain)
	sw.XeniusDNS = true
	if err := w.switchMailDNS(ctx, job, src, sw, lg); err != nil {
		sw.XeniusDNS = false
		sw.Note = "switch after the move to Xenius DNS: " + clipMsg(err.Error(), 300)
		_ = w.st.SaveMailSwitch(*sw)
		lg.Warn("%s: %v", sw.Domain, err)
	}
}

// whileWaiting is what runs while some domains wait for the customer: part
// 1 and the mirror copy once a day, the hash file check, the reminders, and
// the overdue alert.
func (w *Worker) whileWaiting(ctx context.Context, job *store.Job, mv store.MailMove, waiting []store.MailSwitch, now time.Time, lg mailLog) (alerts []string) {
	mj, err := w.st.GetMailJob(job.ID)
	if err != nil {
		return nil
	}
	// Part 1 again (new or removed mailboxes, forwarders), then the mirror,
	// which then sees the new mailboxes.
	busy := mj.Status == store.MailQueued || mj.Status == store.MailProvisioning
	if !busy && (mj.FinishedAt == nil || now.Sub(*mj.FinishedAt) >= dailyEvery) {
		if n, err := w.st.QueueMail([]int{job.ID}); err == nil && n > 0 {
			lg.Info("the mailboxes are checked again on cPanel (new or removed mailboxes, forwarders) while the customer's DNS is waited for")
			busy = true
		}
	}
	copyBusy := mj.CopyStatus == store.CopyQueued || mj.CopyStatus == store.CopyRunning
	last := mj.CopyFinishedAt
	if last == nil {
		last = mv.LastCopyAt
	}
	if !busy && !copyBusy && (last == nil || now.Sub(*last) >= mirrorWhileWaiting) {
		if n, err := w.st.QueueCopy([]int{job.ID}); err == nil && n > 0 {
			lg.Info("mirror copy queued for the domains still waiting for the customer's DNS")
		}
	}
	if mj.CopyStatus == store.CopyFailed {
		alerts = append(alerts, "the last mirror copy failed: "+clipMsg(mj.CopyError, 300))
	}
	if a := w.checkHashFile(ctx, job, now, lg); a != "" {
		alerts = append(alerts, a)
	}

	if mv.ActionMailAt == nil {
		// The records mail failed at the start: again every hour.
		if tryDue(fmt.Sprintf("%d:action", job.ID), now, retryMailEvery) {
			if err := w.sendDNSAction(ctx, job, waiting, false, lg); err != nil {
				lg.Warn("the mail with the records to set was not sent: %v (tried again every hour)", err)
			}
		}
		return append(alerts, "the customer has not received the records to set: the mail could not be sent (see the log; tried again every hour)")
	}
	if reminderDue(mv, now) && tryDue(fmt.Sprintf("%d:reminder", job.ID), now, retryMailEvery) {
		if err := w.sendDNSAction(ctx, job, waiting, true, lg); err != nil {
			lg.Warn("reminder %d of the records not sent: %v (tried again every hour)", mv.Reminders+1, err)
		}
	}
	if since := now.Sub(*mv.ActionMailAt); since >= overdueAfter {
		var names []string
		for _, s := range waiting {
			names = append(names, s.Domain)
		}
		alerts = append(alerts, fmt.Sprintf("overdue: the customer has not changed the MX of %s in %d days (records sent %s, %d reminder(s)): call them, or stop waiting",
			strings.Join(names, ", "), int(since.Hours()/24), mv.ActionMailAt.Local().Format("02/01/2006"), mv.Reminders))
	}
	return alerts
}

// reminderDue reports whether the next reminder of the records is due: 3,
// 7 and 14 days after the first records mail, a reminder an operator sent
// counting as one.
func reminderDue(mv store.MailMove, now time.Time) bool {
	return mv.ActionMailAt != nil && mv.Reminders < len(reminderAt) && now.Sub(*mv.ActionMailAt) >= reminderAt[mv.Reminders]
}

// moveProgress is where the move's domains are: the ones switched and
// caught up once without their "moved" mail yet, and how many domains move
// (those an operator stopped waiting for do not) and are done.
func moveProgress(sws []store.MailSwitch) (moved []string, active, done int) {
	for _, sw := range sws {
		if sw.StoppedAt != nil {
			continue
		}
		active++
		if sw.SwitchedAt != nil && sw.CatchUps >= len(catchUpAt) {
			done++
		}
		if sw.SwitchedAt != nil && sw.CatchUps >= 1 && sw.MovedMailAt == nil {
			moved = append(moved, sw.Domain)
		}
	}
	return moved, active, done
}

// skipReason says why a domain's mailbox must not be mirrored ("" when it
// may): see mirrorSkip.
func skipReason(sws []store.MailSwitch, domain string, mxCheck func(string) mxState) string {
	for _, s := range sws {
		if s.Domain != domain {
			continue
		}
		if s.SwitchedAt != nil {
			return "its domain switched to CP4 during the copy: catch-up copies take over"
		}
		if backPending(s) {
			return "its mail is being copied back to cPanel after a revert: a mirror would delete on the mail server what is not copied back yet"
		}
		if !s.XeniusDNS && s.StoppedAt == nil && mxCheck(domain).switched() {
			return "the customer just pointed the MX at the new mail servers: catch-up copies take over"
		}
	}
	return ""
}

// checkHashFile compares the server's hash file with cPanel once a day
// (it is rewritten only when a password or mailbox changed), and says when
// the version on the mail server is behind.
func (w *Worker) checkHashFile(ctx context.Context, job *store.Job, now time.Time, lg mailLog) (alert string) {
	server := job.SourceServer
	hf, ok, err := w.st.HashFileOf(server)
	if err != nil {
		return ""
	}
	checked := hf.CheckedAt
	if checked.IsZero() {
		checked = hf.At
	}
	if (!ok || now.Sub(checked) >= dailyEvery) && tryDue("hash:"+server, now, time.Hour) {
		before := hf.At
		if h, err := w.WriteHashFile(ctx, server); err == nil {
			if h.At.After(before) {
				lg.Warn("the hash file of %s changed (a new mailbox or a changed password on cPanel): load it on the mail server again and confirm on the Mail page", server)
			}
			hf, ok = h, true
		}
	}
	if !ok || hf.Error != "" {
		return ""
	}
	loaded, okL, err := w.st.HashLoaded(server)
	if err == nil && (!okL || loaded.Before(hf.At)) {
		return fmt.Sprintf("the hash file of %s changed since it was confirmed loaded (written %s): load it on the mail server and confirm, or changed passwords and new mailboxes do not work after the customer's switch",
			server, hf.At.Local().Format("02/01 15:04"))
	}
	return ""
}

// storeAlerts keeps the move's alert up to date, logging lines that are new.
func (w *Worker) storeAlerts(job *store.Job, mv store.MailMove, alerts []string, lg mailLog) {
	text := strings.Join(alerts, "\n")
	if text == mv.Alert {
		return
	}
	old := strings.Split(mv.Alert, "\n")
	for _, a := range alerts {
		if !slices.Contains(old, a) {
			lg.Warn("%s", a)
		}
	}
	_ = w.st.SetMailAlert(job.ID, text)
}

// notInCP4 names the account's mailboxes on cPanel (of domains still
// moving) that are not in CP4: their mail bounces after the switch.
func (w *Worker) notInCP4(job *store.Job, sws []store.MailSwitch) string {
	boxes, err := w.st.Mailboxes(job.ID)
	if err != nil {
		return ""
	}
	stopped := map[string]bool{}
	for _, s := range sws {
		if s.StoppedAt != nil {
			stopped[s.Domain] = true
		}
	}
	var missing []string
	for _, b := range boxes {
		if b.OnCPanel && b.Status != store.ItemCreated && !stopped[b.Domain] {
			missing = append(missing, b.Address)
		}
	}
	if len(missing) == 0 {
		return ""
	}
	return fmt.Sprintf("%d mailbox(es) on cPanel are not in CP4, so their mail bounces once their domain switched: %s", len(missing), strings.Join(missing, ", "))
}

// StopWaiting stops a move for the domains that have not switched: they
// stay on cPanel. An operator's call when a customer does not change their
// records, or the move should not happen; it can be planned again.
func (w *Worker) StopWaiting(id int) ([]string, error) {
	job, err := w.st.Get(id)
	if err != nil {
		return nil, err
	}
	mv, err := w.st.GetMailMove(id)
	if err != nil {
		return nil, err
	}
	switch mv.Phase {
	case store.MovePlanned, store.MoveWaiting, store.MoveWaitingDNS, store.MoveCatchingUp:
	default:
		return nil, fmt.Errorf("no mail move to stop (phase %q)", mv.Phase)
	}
	if mv.Phase == store.MovePlanned || mv.Phase == store.MoveWaiting {
		// Nothing switched yet: the switch rows may not exist.
		if _, err := w.st.StopWaiting(id, time.Now()); err != nil {
			return nil, err
		}
		if err := w.st.SetMailPhase(id, store.MoveStopped, ""); err != nil {
			return nil, err
		}
		(&jobLog{st: w.st, job: job, step: store.StepMail}).Warn("mail move stopped by an operator before its switch: the mail stays on cPanel")
		return nil, nil
	}
	domains, err := w.st.StopWaiting(id, time.Now())
	if err != nil {
		return nil, err
	}
	(&jobLog{st: w.st, job: job, step: store.StepMail}).Warn("an operator stopped waiting for the customer's records of %s: their mail stays on cPanel (plan the move again to restart)", strings.Join(domains, ", "))
	return domains, nil
}

// ---- the website mails ---------------------------------------------------------

// MailMoveOf says where a domain's mail move is, for the website mails.
func (w *Worker) MailMoveOf(jobID int, domain string) mail.MailMoveState {
	var s mail.MailMoveState
	mv, err := w.st.GetMailMove(jobID)
	if err != nil {
		return s
	}
	sws, _ := w.st.MailSwitches(jobID)
	for _, sw := range sws {
		if !strings.EqualFold(sw.Domain, domain) {
			continue
		}
		switch {
		case sw.SwitchedAt != nil:
			s.Moved = true
			return s
		case sw.StoppedAt != nil:
			return s
		case !sw.XeniusDNS && mv.Phase == store.MoveWaitingDNS && mv.ActionMailAt != nil:
			s.Waiting, s.SentOn = true, mv.ActionMailAt.Local()
			return s
		}
	}
	if (mv.Phase == store.MovePlanned || mv.Phase == store.MoveWaiting) && mv.PlannedAt != nil {
		s.Planned = mv.PlannedAt.Local()
	}
	return s
}

// mailNames are the mail host names a customer's zone may lead through the
// domain itself (as cPanel sets them up).
var mailNames = []string{"mail", "webmail", "smtp", "imap", "pop", "pop3", "autodiscover", "autoconfig"}

// WebsiteKeepMail are the records a customer on their own nameservers must
// add with the website records to keep the domain's mail on the cPanel
// server: like keepMail, for a zone we cannot change ourselves. Nothing
// when the mail moved or waits for its own records, or DNS cannot tell.
func (w *Worker) WebsiteKeepMail(ctx context.Context, job *store.Job) []mail.MailRecord {
	domain := strings.ToLower(job.Domain)
	if st := w.MailMoveOf(job.ID, domain); st.Moved || st.Waiting {
		return nil
	}
	resolvers := w.cfg.Migration.Resolvers
	cpIP := job.Target.SourceIP
	if cpIP == "" {
		for _, a := range resolve(ctx, domain, resolvers) {
			if ip := net.ParseIP(a); ip != nil && ip.To4() != nil && a != job.TargetServerIP {
				cpIP = a
				break
			}
		}
	}
	if cpIP == "" {
		return nil
	}
	moving := []string{domain, "www." + domain}
	records, none, err := lookupMX(ctx, domain, resolvers)
	if err != nil {
		return nil
	}
	needMX := none
	for _, r := range records {
		if slices.Contains(moving, strings.ToLower(strings.TrimSuffix(r.Host, "."))) {
			needMX = true
		}
	}
	var out []mail.MailRecord
	mailCovered := false
	for _, h := range mailNames {
		name := h + "." + domain
		if slices.Contains(moving, lookupCNAME(ctx, name, resolvers)) {
			out = append(out, mail.MailRecord{Type: "A", Name: name, Value: cpIP})
			mailCovered = mailCovered || h == "mail"
		}
	}
	if needMX {
		if !mailCovered && !slices.Contains(resolve(ctx, "mail."+domain, resolvers), cpIP) {
			out = append(out, mail.MailRecord{Type: "A", Name: "mail." + domain, Value: cpIP})
		}
		out = append(out, mail.MailRecord{Type: "MX", Name: domain, Value: "0 mail." + domain})
	}
	return out
}

// lookupCNAME is the name a host is an alias of, lower case without the
// dot; the host itself when it is not an alias (or DNS gave no answer).
func lookupCNAME(ctx context.Context, host string, servers []string) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for _, srv := range servers {
		r := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, network, srv)
		}}
		if c, err := r.LookupCNAME(ctx, host); err == nil && c != "" {
			return strings.ToLower(strings.TrimSuffix(c, "."))
		}
	}
	return strings.ToLower(host)
}

// ---- the mail proxy -------------------------------------------------------------

const (
	proxyEvery      = 10 * time.Minute // a name not on the proxy yet is tried again this often
	proxyAlertAfter = 6 * time.Hour    // ... and an alert after this long (own DNS: after the MX switch, a day)
)

// proxyHost is what mail.<domain> points at when the mail proxy is used ("" otherwise).
func (w *Worker) proxyHost() string {
	if p := w.cfg.Migration.MailProxy; p.Enabled() {
		return p.Host
	}
	return ""
}

// ensureProxy puts mail.<domain> of a switched domain on the mail proxy,
// once it points there: the switch sets it for Xenius DNS, the customer
// for their own (the records mail asks, when the name exists). Tried
// again every 10 minutes; the API is idempotent.
func (w *Worker) ensureProxy(ctx context.Context, job *store.Job, sw *store.MailSwitch, now time.Time, lg mailLog) (alert string) {
	p := w.cfg.Migration.MailProxy
	if !p.Enabled() || sw.SwitchedAt == nil || sw.ProxyAt != nil {
		return ""
	}
	host := "mail." + strings.ToLower(sw.Domain)
	since := *sw.SwitchedAt
	grace := proxyAlertAfter
	if !sw.XeniusDNS {
		grace = 24 * time.Hour
	}
	late := now.Sub(since) >= grace
	if !tryDue(fmt.Sprintf("%d:proxy:%s", job.ID, sw.Domain), now, proxyEvery) {
		if late && sw.ProxyNote != "" {
			return fmt.Sprintf("%s is not on the mail proxy yet (%s): mail apps set up with it do not reach the new server", host, sw.ProxyNote)
		}
		return ""
	}
	resolvers := w.cfg.Migration.Resolvers
	at := resolve(ctx, host, resolvers)
	proxyAddrs := cached("proxy:"+p.Host, func() []string { return resolve(ctx, p.Host, resolvers) })
	pointed := false
	for _, a := range at {
		pointed = pointed || slices.Contains(proxyAddrs, a)
	}
	note := ""
	switch {
	case len(at) == 0 && !sw.XeniusDNS:
		// The customer has no mail.<domain>: no mail app uses it.
		return ""
	case !pointed:
		note = "it does not point at " + p.Host + " yet"
		if !sw.XeniusDNS {
			note += " (the customer was asked for the CNAME)"
		}
	default:
		pctx, cancel := context.WithTimeout(ctx, mailproxy.Timeout)
		action, err := mailproxy.New(p.APIURL, p.Token).Provision(pctx, host)
		cancel()
		if err == nil {
			t := now
			sw.ProxyAt, sw.ProxyNote = &t, action
			_ = w.st.SaveMailSwitch(*sw)
			lg.Info("%s is on the mail proxy (%s): mail apps set up with it keep working", host, action)
			return ""
		}
		note = clipMsg(err.Error(), 300)
		if !errors.Is(err, mailproxy.ErrBusy) && !errors.Is(err, mailproxy.ErrDNS) && note != sw.ProxyNote {
			lg.Warn("%s: %v (tried again every 10 minutes)", host, err)
		}
	}
	if note != sw.ProxyNote {
		sw.ProxyNote = note
		_ = w.st.SaveMailSwitch(*sw)
	}
	if late {
		return fmt.Sprintf("%s is not on the mail proxy yet (%s): mail apps set up with it do not reach the new server", host, note)
	}
	return ""
}
