package worker

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/xenius/cpanel-migration/internal/remote"
	"github.com/xenius/cpanel-migration/internal/source"
	"github.com/xenius/cpanel-migration/internal/store"
)

// The mail copy, parts 2 and 3: for one account, every mailbox that is in
// CP4 is copied from cPanel to the mail server CP4 put it on (the
// mailgroup's mailboxSystem), into migration.mail_target.path (default
// /data/vmail/<mailbox login>/), and its messages are then counted per
// folder on both sides.
//
// The copy runs on the cPanel server: rsync pushes the Maildir straight to
// the mail server, so the mail does not pass through this machine, which
// has room for a fraction of it. It logs in on the mail server with the
// mail key kept on the cPanel servers (migration.mail_target.private_key,
// default /root/.ssh/cpmigrate_mail), whose public half the CP4 mail
// servers accept. Before it copies, it checks that login (checkMailSSH).
//
// rsync is incremental and deletes what is gone on cPanel, so the copy can
// run again (after a failure, and once more after the MX switch) and only
// moves what changed. Dovecot's caches and quota file are left out; its
// UID list and keywords are copied, so mail apps keep their state.

const mailCopyTimeout = 24 * time.Hour

// RunMailCopy takes mail copies off their queue, one account at a time,
// until ctx is done. It runs beside RunMail: a long copy does not hold up
// the creation of other accounts' mailboxes.
func (w *Worker) RunMailCopy(ctx context.Context) {
	if n, err := w.st.RequeueCopyInterrupted(); err != nil {
		log.Printf("mail copy: requeue interrupted copies: %v", err)
	} else if n > 0 {
		log.Printf("mail copy: %d interrupted copy(ies) queued again", n)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
		if w.Paused() {
			continue
		}
		id, err := w.st.ClaimCopy()
		if err != nil {
			log.Printf("mail copy: claim: %v", err)
			continue
		}
		if id == 0 {
			continue
		}
		job, err := w.st.Get(id)
		if err != nil {
			_ = w.st.FinishCopy(id, store.CopyFailed, err.Error())
			continue
		}
		jctx, cancel := context.WithTimeout(ctx, mailCopyTimeout)
		status, msg := w.copyMail(jctx, job)
		cancel()
		if ctx.Err() != nil {
			return // left copying: queued again on the next start
		}
		if err := w.st.FinishCopy(id, status, msg); err != nil {
			log.Printf("mail copy: job %d: store the result: %v", id, err)
		}
	}
}

// copyMail copies and counts one account's mailboxes and says how it went.
func (w *Worker) copyMail(ctx context.Context, job *store.Job) (status, errMsg string) {
	lg := &jobLog{st: w.st, job: job, step: store.StepMail}
	failed := func(format string, a ...any) (string, string) {
		msg := fmt.Sprintf(format, a...)
		lg.Error("copy: %s", msg)
		return store.CopyFailed, msg
	}
	if w.DryRun() {
		return failed("dry run is on: nothing is copied")
	}
	started := time.Now()
	rows, err := w.st.Mailboxes(job.ID)
	if err != nil {
		return failed("read the mailboxes: %v", err)
	}
	// A domain that switched to CP4 is never mirrored again: its mail now
	// arrives on the mail server, and a mirror would delete it there. The
	// catch-up copies of the mail move take over.
	sws, err := w.st.MailSwitches(job.ID)
	if err != nil {
		return failed("read the mail switch: %v", err)
	}
	switched := map[string]bool{}
	for _, s := range sws {
		if s.SwitchedAt != nil {
			switched[s.Domain] = true
		}
	}
	var boxes []store.MailboxRow
	skipped := 0
	for _, b := range rows {
		if b.Status == store.ItemCreated && b.OnCPanel && b.CP4MailgroupID != 0 && b.CP4MailboxID != 0 {
			if switched[b.Domain] {
				skipped++
				continue
			}
			boxes = append(boxes, b)
		}
	}
	if skipped > 0 {
		lg.Info("copy: %d mailbox(es) of domains already switched to CP4 are left alone (they get catch-up copies)", skipped)
	}
	if len(boxes) == 0 {
		return failed("no mailbox of this account to copy: none in CP4 yet, or every domain has switched")
	}

	// The mail server of each mailgroup.
	hosts := map[int]string{}
	for _, b := range boxes {
		if _, ok := hosts[b.CP4MailgroupID]; ok {
			continue
		}
		g, err := w.cp4.GetMailgroup(ctx, b.CP4MailgroupID)
		if err != nil {
			return failed("read mailgroup %d: %v", b.CP4MailgroupID, err)
		}
		host, err := w.cp4.MailServerHost(ctx, g.MailboxSystem)
		if err != nil {
			return failed("mailgroup %d: %v", b.CP4MailgroupID, err)
		}
		if !source.ValidDomain(host) {
			return failed("mailgroup %d: CP4 names mail server %q, which is not a hostname", b.CP4MailgroupID, host)
		}
		hosts[b.CP4MailgroupID] = host
	}

	src, err := w.sourceHost(ctx, job, lg)
	if err != nil {
		return failed("%v", err)
	}
	checked := map[string]bool{}
	for _, host := range hosts {
		if checked[host] {
			continue
		}
		checked[host] = true
		if c := w.checkMailSSH(ctx, job.SourceServer, src, host); !c.OK {
			return failed("%s", c.Message)
		}
	}

	mxCheck := w.mxChecker(ctx, src, job.SourceServer)
	var nFailed, nDiffer, nDone, nGone, nSkipped int
	for i := range boxes {
		b := &boxes[i]
		// Looked at again before each mailbox: a domain that switched since
		// the copy started must not be mirrored (see mirrorSkip).
		if why := w.mirrorSkip(job, b.Domain, mxCheck); why != "" {
			lg.Info("copy: %s skipped: %s", b.Address, why)
			nSkipped++
			continue
		}
		res := w.copyMailbox(ctx, job, src, hosts[b.CP4MailgroupID], b, lg)
		switch res {
		case store.CopyDone:
			nDone++
		case store.CopyDiffers:
			nDiffer++
		case copyGone:
			nGone++
		default:
			nFailed++
		}
		if ctx.Err() != nil {
			return failed("stopped: %v", ctx.Err())
		}
	}
	if nFailed == 0 && nSkipped == 0 {
		// The catch-up copies after the switch take what arrived since this
		// start. Not after a skipped mailbox: its catch-up must start from
		// the copy before, or what arrived in between is never taken.
		_ = w.st.MarkMailMove(job.ID, "last_copy_at", started)
	}
	switch {
	case nFailed > 0:
		return failed("%d of %d mailbox(es) could not be copied or counted; the others are copied. Copy again after the cause is fixed: only what changed is sent", nFailed, len(boxes))
	case nDiffer > 0:
		msg := fmt.Sprintf("%d of %d mailbox(es) have folders whose message count differs: mail that came in or was moved during the copy, usually. Copy again: only what changed is sent", nDiffer, len(boxes))
		lg.Warn("copy: %s", msg)
		return store.CopyDiffers, msg
	}
	lg.Info("copy: all %d mailbox(es) copied; every folder has as many messages on the mail server as on cPanel", nDone)
	return store.CopyDone, ""
}

// copyMailbox copies one mailbox and counts it on both sides. It stores
// the result on the mailbox and returns its copy status.
func (w *Worker) copyMailbox(ctx context.Context, job *store.Job, src remote.Host, host string, b *store.MailboxRow, lg mailLog) string {
	mt := w.cfg.Migration.MailTarget
	save := func(status, note string) string {
		now := time.Now().UTC()
		b.MailServer, b.CopyStatus, b.CopyNote, b.CopiedAt = host, status, note, &now
		if err := w.st.UpdateMailboxCopy(*b); err != nil {
			lg.Warn("copy: store %s: %v", b.Address, err)
		}
		return status
	}
	// The login is read again: it names the Maildir on the mail server.
	mb, err := w.cp4.GetMailbox(ctx, b.CP4MailgroupID, b.CP4MailboxID)
	if err != nil {
		lg.Warn("copy: %s: read the mailbox in CP4: %v", b.Address, err)
		return save(store.CopyFailed, "read the mailbox in CP4: "+err.Error())
	}
	if mb.Username == "" || mb.Status != "ok" {
		return save(store.CopyFailed, fmt.Sprintf("the mailbox is not ready in CP4 (status %q)", mb.Status))
	}
	if mb.Username != b.CP4Username {
		b.CP4Username = mb.Username
		if err := w.st.UpdateMailbox(*b); err != nil {
			lg.Warn("copy: store the login of %s: %v", b.Address, err)
		}
	}
	if mb.System != nil && mb.System.Name != "" && strings.Contains(mb.System.Name, ".") && !strings.EqualFold(strings.TrimSuffix(mb.System.Name, "."), host) {
		lg.Warn("copy: %s: CP4 says the mailbox is on %s, its mailgroup on %s; copying to the mailgroup's", b.Address, mb.System.Name, host)
	}
	c := source.MailCopy{
		User: job.CPanelUser, Domain: b.Domain, Local: b.Address[:strings.LastIndex(b.Address, "@")],
		MailServer: w.mailServer(host),
		Dest:       mt.MailboxPath(mb.Username), Owner: mt.Owner, BWLimitKBps: mt.BWLimitKBps,
	}
	cmd, err := source.MailCopyCommand(c)
	if err != nil {
		return save(store.CopyFailed, err.Error())
	}
	start := time.Now()
	out, err := src.Run(ctx, cmd)
	if err != nil && strings.Contains(err.Error(), "no Maildir at") {
		note := "its Maildir is gone on cPanel (the mailbox was removed there): it is not copied again"
		lg.Warn("copy: %s: %s", b.Address, note)
		_ = w.st.SetMailboxGone(job.ID, b.Address, note)
		return copyGone
	}
	if err != nil {
		lg.Warn("copy: %s → %s:%s: %v", b.Address, host, c.Dest, err)
		return save(store.CopyFailed, "rsync: "+clipMsg(err.Error(), 600))
	}
	files, bytes := source.ParseRsyncStats(out)
	lg.Info("copy: %s → %s:%s: %d message file(s), %s sent in %s", b.Address, host, c.Dest, files, humanBytes(bytes), time.Since(start).Round(time.Second))

	count, err := source.MailCountCommand(c)
	if err != nil {
		return save(store.CopyFailed, err.Error())
	}
	out, err = src.Run(ctx, count)
	if err != nil {
		return save(store.CopyFailed, "count: "+clipMsg(err.Error(), 600))
	}
	mc, err := source.ParseMailCount(out)
	if err != nil {
		return save(store.CopyFailed, "count: "+err.Error())
	}
	b.SrcMessages, b.SrcBytes = source.Totals(mc.Source)
	b.DstMessages, b.DstBytes = source.Totals(mc.Target)
	if mc.TargetMissing {
		return save(store.CopyFailed, "the Maildir is not on the mail server after the copy")
	}
	diffs := mc.Differences()
	if len(diffs) == 0 {
		lg.Info("copy: %s checked: %d message(s) in %d folder(s), the same on both sides", b.Address, b.SrcMessages, len(mc.Source))
		return save(store.CopyDone, "")
	}
	if len(diffs) > 5 {
		diffs = append(diffs[:5], fmt.Sprintf("and %d more folder(s)", len(diffs)-5))
	}
	note := strings.Join(diffs, "; ")
	lg.Warn("copy: %s differs: %s", b.Address, note)
	return save(store.CopyDiffers, note)
}

// copyGone is copyMailbox's result for a mailbox whose Maildir is gone on
// cPanel: not a failure, the mailbox was removed there.
const copyGone = "gone"

// mxChecker looks a domain's MX state up, at most once a minute per domain
// during one copy.
func (w *Worker) mxChecker(ctx context.Context, src remote.Host, server string) func(string) mxState {
	type seen struct {
		st mxState
		at time.Time
	}
	memo := map[string]seen{}
	return func(domain string) mxState {
		if s, ok := memo[domain]; ok && time.Since(s.at) < time.Minute {
			return s.st
		}
		st := w.mxStateOf(ctx, domain, w.newMXAddrs(ctx), w.cpanelAddrs(ctx, src, server))
		memo[domain] = seen{st, time.Now()}
		return st
	}
}

// mirrorSkip says why a mailbox must not be mirrored now ("" when it may):
// its domain switched to CP4 since the copy started, or its customer just
// pointed the MX at the new servers. A mirror deletes on the mail server
// what is not on cPanel, which would take mail that arrived there.
func (w *Worker) mirrorSkip(job *store.Job, domain string, mxCheck func(string) mxState) string {
	sws, err := w.st.MailSwitches(job.ID)
	if err != nil {
		return "read the mail switch: " + err.Error()
	}
	return skipReason(sws, domain, mxCheck)
}

func clipMsg(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}
