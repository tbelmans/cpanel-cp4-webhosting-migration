package worker

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/xenius/cpanel-migration/internal/cp4"
	"github.com/xenius/cpanel-migration/internal/dnscheck"
	"github.com/xenius/cpanel-migration/internal/remote"
	"github.com/xenius/cpanel-migration/internal/source"
	"github.com/xenius/cpanel-migration/internal/store"
)

// The mail migration, part 1: for one hosting account, create its mailboxes
// and forwarders in CP4 and write its server's hash file.
//
//   - The mail is migrated apart from the website: an account with only
//     mail, or whose website is not migrated (yet), works the same. It needs
//     the client's CP4 organisation. The mailgroup is the one the website's
//     package made (named after the account's domain), or one this run
//     creates with that name, which a later website migration leaves alone.
//   - It reads the account on cPanel (MailInventoryCommand: mailboxes,
//     forwarders, autoresponders and what needs a person).
//   - Each mail domain whose MX points at the cPanel server is linked to the
//     project's mailgroup. CP4 might publish its own mail DNS when a domain is
//     linked; the zone's mail records are compared before and after, and any
//     change is put back, because mail must keep going to cPanel until it is
//     copied.
//   - Mailboxes are created with a random password nobody knows: the hash
//     file carries the customers' own passwords to the mail server. An active
//     autoresponder becomes the mailbox's out-of-office reply.
//   - The hash file of the account's server is written again: one
//     "address:hash" line per mailbox in CP4, mode 0600, under the state
//     directory. Hashes go into that file and nowhere else (not the
//     database, not the log, not the API).
//
// Every part looks up before it creates, so a run can be repeated. Dry run
// only reads.

const (
	mailRunTimeout     = 2 * time.Hour
	mailboxReady       = 3 * time.Minute
	mailgroupReady     = 2 * time.Minute
	mailPasswordLength = 24
)

// mailLog is where a mail run writes its log: the job's events.
type mailLog interface {
	Info(f string, a ...any)
	Warn(f string, a ...any)
	Error(f string, a ...any)
}

// RunMail takes mail migrations off their queue, one at a time, until ctx
// is done.
func (w *Worker) RunMail(ctx context.Context) {
	if n, err := w.st.RequeueMailInterrupted(); err != nil {
		log.Printf("mail: requeue interrupted runs: %v", err)
	} else if n > 0 {
		log.Printf("mail: %d interrupted mail run(s) queued again", n)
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
		id, err := w.st.ClaimMail()
		if err != nil {
			log.Printf("mail: claim: %v", err)
			continue
		}
		if id == 0 {
			continue
		}
		job, err := w.st.Get(id)
		if err != nil {
			_ = w.st.FinishMail(id, store.MailFailed, err.Error(), nil)
			continue
		}
		if webBusy[job.Status] {
			// Its website step may be changing the same DNS zone: the mail
			// run's check of the mail records would take that for CP4's doing.
			if err := w.st.WaitMail(id, fmt.Sprintf("waits until the website migration step (%s) has finished", job.Status)); err != nil {
				log.Printf("mail: job %d: put back in the queue: %v", id, err)
			}
			continue
		}
		jctx, cancel := context.WithTimeout(ctx, mailRunTimeout)
		status, msg, rep := w.provisionMail(jctx, job)
		cancel()
		if ctx.Err() != nil {
			return // left running: queued again on the next start
		}
		if err := w.st.FinishMail(id, status, msg, rep); err != nil {
			log.Printf("mail: job %d: store the result: %v", id, err)
		}
	}
}

// webBusy are the website statuses during which a mail run waits.
var webBusy = map[string]bool{store.Queued: true, store.Provisioning: true, store.MigratingData: true, store.Verifying: true, store.Repairing: true}

// provisionMail runs part 1 for one account and says how it ended.
func (w *Worker) provisionMail(ctx context.Context, job *store.Job) (status, errMsg string, rep *store.MailReport) {
	lg := &jobLog{st: w.st, job: job, step: store.StepMail}
	failed := func(format string, a ...any) (string, string, *store.MailReport) {
		msg := fmt.Sprintf(format, a...)
		lg.Error("%s", msg)
		return store.MailFailed, msg, rep
	}
	if job.CP4OrganisationID == nil {
		return failed("the client has no CP4 organisation: import the client into CP4 first, the mailboxes belong to its organisation")
	}
	domains, err := w.st.AccountMailDomains(job.SourceServer, job.CPanelUser)
	if err != nil {
		return failed("read the mail domains: %v", err)
	}
	var valid []string
	for _, d := range domains {
		if source.ValidDomain(d) {
			valid = append(valid, d)
		}
	}
	rep = &store.MailReport{At: time.Now().UTC(), NeedsPerson: []string{}, Autoresponders: []store.MailReportAutoresponder{}, Domains: []store.MailReportDomain{}}
	if len(valid) == 0 {
		lg.Info("no mail domain of %s has its MX on %s (from the last mail scan): nothing to create", job.CPanelUser, job.SourceServer)
		return store.MailProvisioned, "", rep
	}
	lg.Info("reading the mail of %s on %s: %s", job.CPanelUser, job.SourceServer, strings.Join(valid, ", "))
	src, err := w.sourceHost(ctx, job, lg)
	if err != nil {
		return failed("%v", err)
	}
	out, err := src.RunInput(ctx, source.MailInventoryCommand(job.CPanelUser), strings.NewReader(strings.Join(valid, "\n")+"\n"))
	if err != nil {
		return failed("read the account's mail on cPanel: %v", err)
	}
	inv, err := source.ParseMailInventory(out, valid, time.Now())
	if err != nil {
		return failed("%v", err)
	}
	rep.MainMailMessages = inv.MainMailMessages
	rep.NeedsPerson = append(rep.NeedsPerson, inv.NeedsPerson...)
	active := map[string]bool{}
	for _, a := range inv.Autoresponders {
		rep.Autoresponders = append(rep.Autoresponders, store.MailReportAutoresponder{Address: a.Address, Subject: a.Subject, Active: a.Active, Note: a.Note})
		active[a.Address] = a.Active
	}
	var boxes []store.MailboxRow
	for _, b := range inv.Mailboxes {
		boxes = append(boxes, store.MailboxRow{JobID: job.ID, Address: b.Address, Domain: b.Domain, QuotaBytes: b.QuotaBytes, Unlimited: b.Unlimited,
			UsedBytes: b.UsedBytes, Suspended: b.SuspendedLogin, HashKind: b.HashKind, Autoresponder: active[b.Address]})
	}
	var fws []store.ForwarderRow
	for _, f := range inv.Forwarders {
		fws = append(fws, store.ForwarderRow{JobID: job.ID, Address: f.Address, Destinations: f.Destinations, KeepCopy: f.KeepCopy})
	}
	if err := w.st.SyncMailboxes(job.ID, boxes); err != nil {
		return failed("store the mailboxes: %v", err)
	}
	if err := w.st.SyncForwarders(job.ID, fws); err != nil {
		return failed("store the forwarders: %v", err)
	}
	lg.Info("found %d mailbox(es), %d forwarder(s), %d autoresponder(s); %d thing(s) need a person",
		len(boxes), len(fws), len(inv.Autoresponders), len(rep.NeedsPerson))

	if w.DryRun() {
		rep.DryRun = true
		lg.Info("dry run: nothing created in CP4")
		return store.MailPending, "", rep
	}

	rows, err := w.st.Mailboxes(job.ID)
	if err != nil {
		return failed("read the mailboxes: %v", err)
	}
	frows, err := w.st.MailForwarders(job.ID)
	if err != nil {
		return failed("read the forwarders: %v", err)
	}
	org := *job.CP4OrganisationID
	if mj, err := w.st.GetMailJob(job.ID); err == nil && mj.MailOrg != 0 && mj.MailOrg != org {
		lg.Info("the mail of this account goes to CP4 organisation %d, as an operator chose (the hosting client's is %d)", mj.MailOrg, org)
		org = mj.MailOrg
	}
	run := &mailRun{
		org: org, clientID: job.ClientID, project: job.Domain, domains: valid, autoresponders: inv.Autoresponders,
		boxes: rows, forwarders: frows, report: rep, lg: lg,
		saveBox: w.st.UpdateMailbox, saveForwarder: w.st.UpdateForwarder, password: randomPassword,
		saveCP4Records: func(domain string, records []cp4.Record) {
			b, err := json.Marshal(records)
			if err == nil {
				err = w.st.SetCP4MailRecords(job.ID, domain, b)
			}
			if err != nil {
				lg.Warn("keep CP4's mail records of %s: %v", domain, err)
			}
		},
	}
	runErr := w.runMailCP4(ctx, run)

	// Can the cPanel server log in on the mail servers the mailboxes are on?
	// The copy needs it; a failure shows as an alert on the Mail page.
	checked := map[string]bool{}
	for _, b := range run.boxes {
		if b.Status != store.ItemCreated || b.MailServer == "" || checked[b.MailServer] {
			continue
		}
		checked[b.MailServer] = true
		c := w.checkMailSSH(ctx, job.SourceServer, src, b.MailServer)
		if c.OK {
			lg.Info("%s can log in on mail server %s with the mail key: ready to copy", job.SourceServer, b.MailServer)
		} else {
			lg.Warn("%s", c.Message)
		}
	}

	// The hash file carries what was created, also after a partial run.
	if hf, err := w.WriteHashFile(ctx, job.SourceServer); err != nil {
		lg.Warn("hash file of %s not written: %v", job.SourceServer, err)
	} else {
		lg.Info("hash file of %s written: %d mailbox(es) in it, %d left out (no usable hash on cPanel)", job.SourceServer, hf.Count, hf.LeftOut)
	}
	switch {
	case runErr != nil:
		return failed("%v", runErr)
	case run.createdBoxes == 0 && run.createdForwarders == 0 && len(boxes)+len(fws) > 0:
		why := "every mail domain was left out"
		if len(run.skipped) > 0 {
			why = strings.Join(run.skipped, "; ")
		}
		return failed("nothing was created in CP4: %s", why)
	case run.failed > 0:
		return failed("%d mailbox(es) or forwarder(s) could not be created; the rest is in CP4. Run it again after the cause is fixed", run.failed)
	}
	lg.Info("mail part 1 done: %d mailbox(es) and %d forwarder(s) in CP4", run.createdBoxes, run.createdForwarders)
	return store.MailProvisioned, "", rep
}

// mailRun is one run of an account's mail migration against CP4.
type mailRun struct {
	org            int
	clientID       int    // the hosting client, whose details make a licensee contact when needed
	project        string // the account's domain: the website's package names its mailgroup after it
	domains        []string
	autoresponders []source.Autoresponder
	boxes          []store.MailboxRow
	forwarders     []store.ForwarderRow
	report         *store.MailReport
	lg             mailLog
	saveBox        func(store.MailboxRow) error
	saveForwarder  func(store.ForwarderRow) error
	password       func() (string, error)
	// saveCP4Records keeps the mail records CP4 published for a domain
	// when it was linked (and that were put back), for the switch.
	saveCP4Records func(domain string, records []cp4.Record)

	failed, createdBoxes, createdForwarders int
	// skipped says per mail domain why it was left out.
	skipped []string
}

// errToPay stops a run: CP4 holds new mailboxes until the mailgroup is paid.
var errToPay = errors.New("CP4 holds the new mailboxes until the mailgroup is paid for (to_pay): set its billing first, then run it again")

// runMailCP4 links the domains and creates the mailboxes and forwarders. An
// error stops the run; a mailbox or forwarder that fails is counted and the
// run goes on.
func (w *Worker) runMailCP4(ctx context.Context, r *mailRun) error {
	domainMG := map[string]int{}      // mail domain → its mailgroup
	domainNote := map[string]string{} // why a domain has none
	projectMG := 0
	for _, d := range r.domains {
		zone, sub, err := w.findZone(ctx, d)
		var noZone *stepError
		if err != nil && !errors.As(err, &noZone) {
			return fmt.Errorf("find the CP4 zone of %s: %w", d, err)
		}
		if err != nil {
			added, why := w.addMailDomain(ctx, r, d)
			if added == nil {
				domainNote[d] = "not in CP4, and it could not be added: " + why
				r.skipped = append(r.skipped, d+" is not in CP4 ("+why+")")
				r.note("Mail domain %s is not in CP4 and could not be added (%s): add it by hand, then run the mail part again", d, why)
				continue
			}
			zone, sub = added, ""
		}
		if sub != "" {
			domainNote[d] = "a subdomain: CP4 links whole domains to a mailgroup"
			r.skipped = append(r.skipped, d+" is a subdomain")
			r.note("Mail on the subdomain %s: CP4 links whole domains to a mailgroup; not taken along", d)
			continue
		}
		org, mg, err := w.cp4.DomainMail(ctx, zone.ID)
		if err != nil {
			return fmt.Errorf("read CP4 domain %s: %w", d, err)
		}
		if org != 0 && org != r.org {
			name, _ := w.cp4.OrganisationName(ctx, org)
			label := fmt.Sprintf("%d", org)
			if name != "" {
				label = fmt.Sprintf("%d (%s)", org, name)
			}
			domainNote[d] = fmt.Sprintf("belongs to CP4 organisation %s, not %d", label, r.org)
			r.skipped = append(r.skipped, fmt.Sprintf("%s belongs to CP4 organisation %s, not to the client's (%d)", d, label, r.org))
			r.note("Mail domain %s belongs to another CP4 organisation (%s): not taken along. If that organisation is the same customer, choose it for this account's mail in its panel", d, label)
			r.report.Domains = append(r.report.Domains, store.MailReportDomain{Domain: d, OtherOrg: org, OtherOrgName: name,
				Note: "belongs to organisation " + label})
			continue
		}
		rd := store.MailReportDomain{Domain: d, MailgroupID: mg}
		if mg == 0 {
			if projectMG == 0 {
				if projectMG, err = w.projectMailgroup(ctx, r); err != nil {
					return err
				}
			}
			changes, published, err := w.linkMailDomain(ctx, projectMG, zone, r.lg)
			r.report.DNSChanges = append(r.report.DNSChanges, changes...)
			if len(published) > 0 && r.saveCP4Records != nil {
				r.saveCP4Records(d, published)
			}
			if err != nil {
				return fmt.Errorf("link %s to mailgroup %d: %w", d, projectMG, err)
			}
			mg, rd.MailgroupID, rd.Linked = projectMG, projectMG, true
		} else {
			r.lg.Info("%s is in mailgroup %d already", d, mg)
		}
		domainMG[d] = mg
		r.report.Domains = append(r.report.Domains, rd)
	}

	// Mailbox names are labels; two mailboxes with the same local part on
	// different domains of one mailgroup get the domain added.
	local := func(addr string) string { return addr[:strings.LastIndex(addr, "@")] }
	sameLocal := map[string]int{}
	for _, b := range r.boxes {
		sameLocal[fmt.Sprintf("%d/%s", domainMG[b.Domain], local(b.Address))]++
	}
	ooo := map[string]source.Autoresponder{}
	for _, a := range r.autoresponders {
		if a.Active {
			ooo[a.Address] = a
		}
	}

	// The mail server of each mailgroup (its mailboxSystem): where the copy
	// goes, and what the cPanel server must be able to log in on.
	mailHost := map[int]string{}
	hostOf := func(mg int) string {
		if h, ok := mailHost[mg]; ok {
			return h
		}
		h := ""
		if g, err := w.cp4.GetMailgroup(ctx, mg); err != nil {
			r.lg.Warn("read mailgroup %d for its mail server: %v", mg, err)
		} else if host, err := w.cp4.MailServerHost(ctx, g.MailboxSystem); err != nil {
			r.lg.Warn("mailgroup %d: %v", mg, err)
		} else if source.ValidDomain(host) {
			h = host
		}
		mailHost[mg] = h
		return h
	}

	existing := map[int]map[string]cp4.Mailbox{} // mailgroup → address → mailbox
	mailboxesOf := func(mg int) (map[string]cp4.Mailbox, error) {
		if m, ok := existing[mg]; ok {
			return m, nil
		}
		list, err := w.cp4.Mailboxes(ctx, mg)
		if err != nil {
			return nil, err
		}
		m := map[string]cp4.Mailbox{}
		for _, b := range list {
			for _, a := range b.AddressList() {
				m[a] = b
			}
		}
		existing[mg] = m
		return m, nil
	}

	for i := range r.boxes {
		b := &r.boxes[i]
		if !b.OnCPanel {
			continue
		}
		mg := domainMG[b.Domain]
		switch {
		case mg == 0:
			b.Status, b.Note = store.ItemSkipped, "domain "+orDash(domainNote[b.Domain])
			r.saveB(b)
			continue
		case !source.MailboxNameOK(local(b.Address)):
			b.Status, b.Note = store.ItemSkipped, "CP4 does not take this name"
			r.saveB(b)
			continue
		}
		byAddr, err := mailboxesOf(mg)
		if err != nil {
			return fmt.Errorf("list the mailboxes of mailgroup %d: %w", mg, err)
		}
		mb, err := w.ensureMailbox(ctx, r, b, mg, byAddr, sameLocal[fmt.Sprintf("%d/%s", mg, local(b.Address))] > 1)
		if errors.Is(err, errToPay) {
			b.Status, b.Note = store.ItemFailed, "waits for payment (to_pay)"
			r.saveB(b)
			return err
		}
		if err != nil {
			b.Status, b.Note = store.ItemFailed, err.Error()
			r.failed++
			r.lg.Warn("mailbox %s: %v", b.Address, err)
			r.saveB(b)
			continue
		}
		b.CP4MailgroupID, b.CP4MailboxID, b.CP4Username, b.CP4QuotaMB, b.CP4Status = mg, mb.ID, mb.Username, mb.Quota, mb.Status
		b.Status, b.Note = store.ItemCreated, ""
		if h := hostOf(mg); h != "" {
			b.MailServer = h
		}
		var notes []string
		if mb.Quota > 0 && b.UsedBytes > int64(mb.Quota)<<20 {
			notes = append(notes, fmt.Sprintf("uses %d MB, more than its CP4 quota of %d MB: copied mail would fill it", b.UsedBytes>>20, mb.Quota))
		}
		if a, ok := ooo[b.Address]; ok {
			if !mb.OOOEnabled {
				if err := w.cp4.SetMailboxOOO(ctx, mg, *mb, a.Subject, a.Body); err != nil {
					notes = append(notes, "out-of-office not set: "+err.Error())
					r.lg.Warn("mailbox %s: set out-of-office: %v", b.Address, err)
				} else {
					r.lg.Info("mailbox %s: out-of-office set from its cPanel autoresponder", b.Address)
				}
			}
			if a.Note != "" {
				notes = append(notes, "out-of-office: "+a.Note)
			}
		}
		if b.Suspended {
			notes = append(notes, "login suspended on cPanel: its hash is left out of the hash file, so nobody can log in")
		}
		b.Note = strings.Join(notes, "; ")
		r.createdBoxes++
		r.saveB(b)
	}

	forwardersOf := map[int]map[string]cp4.MailForwarder{}
	for i := range r.forwarders {
		f := &r.forwarders[i]
		if !f.OnCPanel {
			continue
		}
		d := f.Address[strings.LastIndex(f.Address, "@")+1:]
		mg := domainMG[d]
		if mg == 0 {
			f.Status, f.Note = store.ItemSkipped, "domain "+orDash(domainNote[d])
			r.saveF(f)
			continue
		}
		list, ok := forwardersOf[mg]
		if !ok {
			got, err := w.cp4.MailForwarders(ctx, mg)
			if err != nil {
				return fmt.Errorf("list the forwarders of mailgroup %d: %w", mg, err)
			}
			list = map[string]cp4.MailForwarder{}
			for _, x := range got {
				list[strings.ToLower(x.Address)] = x
			}
			forwardersOf[mg] = list
		}
		f.CP4MailgroupID = mg
		if x, ok := list[f.Address]; ok {
			f.Status, f.Note = store.ItemCreated, ""
			if !sameSet(x.Destinations(), f.Destinations) {
				f.Note = "in CP4 already, to " + strings.Join(x.Destinations(), ", ") + " (left as it is)"
			}
			r.createdForwarders++
			r.saveF(f)
			continue
		}
		if err := w.cp4.CreateMailForwarder(ctx, mg, f.Address, f.Destinations); err != nil {
			f.Status, f.Note = store.ItemFailed, err.Error()
			r.failed++
			r.lg.Warn("forwarder %s: %v", f.Address, err)
			r.saveF(f)
			continue
		}
		f.Status, f.Note = store.ItemCreated, ""
		if f.KeepCopy {
			f.Note = "on cPanel the address also kept a copy in its own mailbox"
		}
		r.lg.Info("forwarder %s → %s created", f.Address, strings.Join(f.Destinations, ", "))
		r.createdForwarders++
		r.saveF(f)
	}
	return nil
}

func (r *mailRun) note(format string, a ...any) {
	r.report.NeedsPerson = append(r.report.NeedsPerson, fmt.Sprintf(format, a...))
}

func (r *mailRun) saveB(b *store.MailboxRow) {
	if err := r.saveBox(*b); err != nil {
		r.lg.Warn("store mailbox %s: %v", b.Address, err)
	}
}

func (r *mailRun) saveF(f *store.ForwarderRow) {
	if err := r.saveForwarder(*f); err != nil {
		r.lg.Warn("store forwarder %s: %v", f.Address, err)
	}
}

// ensureMailbox returns the CP4 mailbox for b, creating it (and its
// address) when it is not there. A mailbox a run created before it was
// stopped is picked up by its id.
func (w *Worker) ensureMailbox(ctx context.Context, r *mailRun, b *store.MailboxRow, mg int, byAddr map[string]cp4.Mailbox, sharedLocal bool) (*cp4.Mailbox, error) {
	if mb, ok := byAddr[b.Address]; ok {
		if mb.Status == "to_pay" {
			return nil, errToPay
		}
		return &mb, nil
	}
	var mb *cp4.Mailbox
	created := false
	if b.CP4MailboxID != 0 && b.CP4MailgroupID == mg {
		got, err := w.cp4.GetMailbox(ctx, mg, b.CP4MailboxID)
		if err != nil && !cp4.IsNotFound(err) {
			return nil, err
		}
		mb = got
	}
	if mb == nil {
		name := b.Address[:strings.LastIndex(b.Address, "@")]
		if sharedLocal {
			name += "." + b.Domain
		}
		pass, err := r.password()
		if err != nil {
			return nil, err
		}
		mb, err = w.cp4.CreateMailbox(ctx, mg, name, pass)
		if err != nil {
			return nil, err
		}
		// Kept at once, so a stopped run finds it again instead of making a second one.
		b.CP4MailgroupID, b.CP4MailboxID, b.CP4Status, b.Status = mg, mb.ID, mb.Status, store.ItemPending
		r.saveB(b)
		r.lg.Info("mailbox %s created in mailgroup %d (id %d); waiting for CP4", b.Address, mg, mb.ID)
		created = true
	}
	ready, err := w.cp4.WaitMailbox(ctx, mg, mb.ID, mailboxReady)
	if err != nil {
		if ready != nil && ready.Status == "to_pay" {
			return nil, errToPay
		}
		return nil, err
	}
	has := false
	for _, a := range ready.AddressList() {
		if a == b.Address {
			has = true
		}
	}
	if !has {
		if err := w.cp4.AddMailboxAddress(ctx, mg, ready.ID, b.Address); err != nil {
			return nil, fmt.Errorf("mailbox %d is there, but its address was refused: %w", ready.ID, err)
		}
	}
	r.lg.Info("mailbox %s ready: login %s", b.Address, ready.Username)
	if created && !w.cfg.Migration.BillNewMailboxes {
		w.mailboxFree(ctx, mg, *ready, b.Address, r.lg)
	}
	byAddr[b.Address] = *ready
	return ready, nil
}

// projectMailgroup finds the account's mailgroup: the one the website's
// package made (named after the account's domain, same organisation), or
// one an earlier mail run created with that name. Without one it creates
// it: an account with only mail has no project.
func (w *Worker) projectMailgroup(ctx context.Context, r *mailRun) (int, error) {
	list, err := w.cp4.FindMailgroups(ctx, r.project)
	if err != nil {
		return 0, fmt.Errorf("find the project's mailgroup: %w", err)
	}
	best := 0
	for _, g := range list {
		if !strings.EqualFold(strings.TrimSpace(g.Name), r.project) || (g.Organisation.ID != 0 && g.Organisation.ID != r.org) {
			continue
		}
		if best == 0 || g.ID < best {
			best = g.ID
		}
	}
	if best != 0 {
		r.lg.Info("mailgroup %d (%s)", best, r.project)
		return best, nil
	}
	id, err := w.cp4.CreateMailgroup(ctx, r.org, r.project)
	if err != nil {
		return 0, fmt.Errorf("the project has no mailgroup and creating one failed: %w", err)
	}
	r.lg.Info("no mailgroup %s in CP4 yet (no website project): created mailgroup %d", r.project, id)
	return id, nil
}

// mailRecord reports whether a record is part of how a domain's mail works.
func mailRecord(r cp4.Record) bool {
	name := strings.ToLower(r.Name)
	first := name
	if i := strings.IndexByte(name, '.'); i >= 0 {
		first = name[:i]
	}
	switch {
	case r.Type == "MX", r.Type == "SRV":
		return true
	case r.Type == "TXT" && (strings.Contains(strings.ToLower(r.Content), "v=spf1") || strings.Contains(name, "_domainkey") || strings.HasPrefix(name, "_dmarc")):
		return true
	}
	for _, h := range mailHosts {
		if first == h {
			return true
		}
	}
	return false
}

func recordKey(r cp4.Record) string {
	return fmt.Sprintf("%s|%s|%s|%d", r.Type, strings.ToLower(r.Name), strings.TrimSuffix(r.Content, "."), r.Priority)
}

// mailRecordDiff returns the mail records that are in after but not in
// before, and the other way round.
func mailRecordDiff(before, after []cp4.Record) (added, removed []cp4.Record) {
	group := func(list []cp4.Record) map[string][]cp4.Record {
		m := map[string][]cp4.Record{}
		for _, r := range list {
			if mailRecord(r) {
				m[recordKey(r)] = append(m[recordKey(r)], r)
			}
		}
		return m
	}
	b, a := group(before), group(after)
	for _, k := range sortedKeys(a) {
		if extra := len(a[k]) - len(b[k]); extra > 0 {
			added = append(added, a[k][len(a[k])-extra:]...)
		}
	}
	for _, k := range sortedKeys(b) {
		if gone := len(b[k]) - len(a[k]); gone > 0 {
			removed = append(removed, b[k][len(b[k])-gone:]...)
		}
	}
	return added, removed
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func describeRecord(r cp4.Record) string {
	s := fmt.Sprintf("%s %s %s", orAt(r.Name), r.Type, r.Content)
	if r.Type == "MX" {
		s += fmt.Sprintf(" (priority %d)", r.Priority)
	}
	return s
}

// MailBillingNeeded is why a mail domain could not be added to the
// client's organisation: CP4 wants billing information for it. An operator
// can then choose another organisation for the account's mail (the API
// allows any one in that case).
const MailBillingNeeded = "CP4 wants billing information for it, and none is given"

// CP4OrganisationName is the name of a CP4 organisation; an error when CP4
// does not know it.
func (w *Worker) CP4OrganisationName(ctx context.Context, id int) (string, error) {
	return w.cp4.OrganisationName(ctx, id)
}

// addMailDomain adds a mail domain that is not in CP4 to the client's
// organisation, only so its mailgroup can carry it: not registered (action
// "none"), DNS left with its own nameservers (CP4 does not serve it), the
// organisation's most used licensee contact, no billing information. It
// returns the new domain, or why it could not.
func (w *Worker) addMailDomain(ctx context.Context, r *mailRun, d string) (*cp4.Domain, string) {
	name, ext, ok := strings.Cut(d, ".")
	if !ok || name == "" || ext == "" {
		return nil, "not a domain name"
	}
	ns, err := dnscheck.Lookup(ctx, d, w.cfg.Migration.Resolvers, w.cfg.Migration.XeniusNameservers, w.cfg.Migration.XeniusNSMin)
	if err != nil || len(ns.Nameservers) == 0 {
		return nil, fmt.Sprintf("its nameservers are not known (%v)", err)
	}
	typeID, err := w.cp4.DomainTypeID(ctx, name, ext, r.org)
	if err != nil {
		return nil, fmt.Sprintf("no CP4 domain type for it: %v", err)
	}
	licensee, err := w.cp4.MostUsedLicensee(ctx, r.org)
	if err != nil {
		return nil, fmt.Sprintf("read the organisation's licensee contact: %v", err)
	}
	if licensee == 0 {
		if licensee, err = w.createLicensee(ctx, r); err != nil {
			return nil, fmt.Sprintf("CP4 organisation %d has no licensee contact, and creating one from the client's details failed: %v", r.org, err)
		}
	}
	dom, err := w.cp4.AddDomainWithoutDNS(ctx, d, typeID, licensee, r.org, ns.Nameservers)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "externalinfo") || strings.Contains(strings.ToLower(err.Error()), "billable") {
			return nil, MailBillingNeeded
		}
		return nil, fmt.Sprintf("CP4 refused to add it: %v", err)
	}
	if dom.Fullname == "" {
		dom.Fullname = d
	}
	r.lg.Info("%s added to CP4 organisation %d for its mail only (not registered, DNS stays with %s, licensee contact %d)", d, r.org, strings.Join(ns.Nameservers, ", "), licensee)
	if billed, err := w.cp4.DomainBilled(ctx, dom.ID); err != nil {
		r.lg.Warn("%s: billing of the added domain not checked: %v", d, err)
	} else if billed {
		r.note("CP4 put an active billable item on the added domain %s: deactivate it, the domain was only added for its mail", d)
		r.lg.Warn("CP4 bills the added domain %s: deactivate its billable item", d)
	}
	return dom, ""
}

// createLicensee makes a licensee contact for the organisation from the
// hosting client's contact on the legacy platform (the same one discovery
// takes), for an organisation that has none.
func (w *Worker) createLicensee(ctx context.Context, r *mailRun) (int, error) {
	if r.clientID == 0 {
		return 0, fmt.Errorf("the hosting client is not known")
	}
	c, err := w.st.ClientContactOf(r.clientID)
	if err != nil {
		return 0, fmt.Errorf("read client %d's contact: %w", r.clientID, err)
	}
	l := licenseeFrom(c)
	if l.FirstName == "" || l.LastName == "" || l.Email == "" || l.Phone == "" {
		return 0, fmt.Errorf("client %d's contact lacks a name, email or phone", r.clientID)
	}
	id, err := w.cp4.CreateLicensee(ctx, r.org, l)
	if err != nil {
		return 0, err
	}
	r.lg.Info("licensee contact %d created in CP4 organisation %d from hosting client %d's details", id, r.org, r.clientID)
	return id, nil
}

var houseNumber = regexp.MustCompile(`^(.*?)[\s,]+(\d+[\w/-]*)$`)

// licenseeFrom maps a legacy contact on a CP4 licensee: "Street 12b" split
// in street and number, the company (or the person) as organisation name.
func licenseeFrom(c store.ClientContact) cp4.Licensee {
	l := cp4.Licensee{FirstName: c.FirstName, LastName: c.LastName, OrganisationName: c.Company, Email: c.Email, Phone: c.Phone,
		Street: c.Address, Zip: c.Zip, City: c.Town, Country: strings.ToUpper(c.Country), TaxNumber: strings.ReplaceAll(c.VAT, " ", "")}
	if m := houseNumber.FindStringSubmatch(c.Address); m != nil {
		l.Street, l.HouseNumber = m[1], m[2]
	}
	if l.OrganisationName == "" {
		l.OrganisationName = strings.TrimSpace(c.FirstName + " " + c.LastName)
	}
	if l.LastName == "" {
		l.LastName = l.FirstName
	}
	return l
}

// linkMailDomain links a zone to a mailgroup and makes sure that did not
// change the zone's mail records: whatever CP4 added, removed or changed is
// put back. It returns what CP4 had changed, and the records CP4 added
// (its MX, SPF, DKIM, …): the switch sets those later.
func (w *Worker) linkMailDomain(ctx context.Context, mg int, zone *cp4.Domain, lg mailLog) ([]string, []cp4.Record, error) {
	before, err := w.cp4.Records(ctx, zone.ID)
	if err != nil {
		return nil, nil, fmt.Errorf("read the zone before linking: %w", err)
	}
	if err := w.cp4.LinkMailgroupDomain(ctx, mg, zone.ID); err != nil {
		return nil, nil, err
	}
	lg.Info("%s linked to mailgroup %d", zone.Fullname, mg)
	if _, err := w.cp4.WaitMailgroup(ctx, mg, mailgroupReady); err != nil {
		lg.Warn("mailgroup %d after linking %s: %v", mg, zone.Fullname, err)
	}
	after, err := w.cp4.Records(ctx, zone.ID)
	if err != nil {
		return nil, nil, fmt.Errorf("read the zone after linking: %w", err)
	}
	added, removed := mailRecordDiff(before, after)
	if len(added) == 0 && len(removed) == 0 {
		lg.Info("%s: linking it left the mail records alone", zone.Fullname)
		return nil, nil, nil
	}
	var changes []string
	for _, r := range added {
		changes = append(changes, zone.Fullname+": CP4 added "+describeRecord(r))
	}
	for _, r := range removed {
		changes = append(changes, zone.Fullname+": CP4 removed "+describeRecord(r))
	}
	lg.Warn("CP4 changed the mail records of %s when it was linked; putting them back (mail stays on cPanel until it is copied): %s", zone.Fullname, strings.Join(changes, "; "))
	for _, r := range added {
		if err := w.cp4.DeleteRecord(ctx, zone.ID, r.ID); err != nil {
			return changes, added, fmt.Errorf("remove the record CP4 added (%s): %w", describeRecord(r), err)
		}
	}
	for _, r := range removed {
		r.ID = 0
		if err := w.cp4.CreateRecord(ctx, zone.ID, r); err != nil {
			return changes, added, fmt.Errorf("put back %s: %w", describeRecord(r), err)
		}
	}
	final, err := w.cp4.Records(ctx, zone.ID)
	if err != nil {
		return changes, added, fmt.Errorf("read the zone after putting it back: %w", err)
	}
	if a, rm := mailRecordDiff(before, final); len(a)+len(rm) > 0 {
		return changes, added, fmt.Errorf("the mail records of %s are still not as before: check the zone by hand", zone.Fullname)
	}
	lg.Info("%s: mail records put back as they were; CP4's are kept for the switch", zone.Fullname)
	return changes, added, nil
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	x := append([]string(nil), a...)
	y := append([]string(nil), b...)
	sort.Strings(x)
	sort.Strings(y)
	for i := range x {
		if !strings.EqualFold(x[i], y[i]) {
			return false
		}
	}
	return true
}

// randomPassword is a password CP4 takes (at least one capital and one
// digit; no whitespace, ':' or quotes) that nobody gets to see: the hash
// file sets the customer's own password on the mail server.
func randomPassword() (string, error) {
	const (
		upper  = "ABCDEFGHJKLMNPQRSTUVWXYZ"
		lower  = "abcdefghijkmnopqrstuvwxyz"
		digits = "23456789"
		all    = upper + lower + digits
	)
	pick := func(set string) (byte, error) {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(set))))
		if err != nil {
			return 0, err
		}
		return set[n.Int64()], nil
	}
	b := make([]byte, mailPasswordLength)
	for i, set := range []string{upper, lower, digits} {
		c, err := pick(set)
		if err != nil {
			return "", err
		}
		b[i] = c
	}
	for i := 3; i < len(b); i++ {
		c, err := pick(all)
		if err != nil {
			return "", err
		}
		b[i] = c
	}
	// Shuffle, so the first three are not always a capital, a small letter and a digit.
	for i := len(b) - 1; i > 0; i-- {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return "", err
		}
		j := n.Int64()
		b[i], b[j] = b[j], b[i]
	}
	return string(b), nil
}

// ---- the hash files --------------------------------------------------------

var hashFileMu sync.Mutex

// HashFilePath is where a cPanel server's hash file is kept.
func (w *Worker) HashFilePath(server string) (string, error) {
	if _, ok := w.cfg.Migration.CPanelServers[server]; !ok || server == "" || strings.ContainsAny(server, `/\`) || strings.HasPrefix(server, ".") {
		return "", fmt.Errorf("server must be one of migration.cpanel_servers")
	}
	dir := filepath.Join(w.cfg.Migration.StateDir, "mail-hashes")
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	return filepath.Join(dir, server+".passwd"), nil
}

// WriteHashFile writes a cPanel server's hash file again: for every mailbox
// of its accounts that is in CP4 and still on cPanel, "address:hash" with
// the hash as cPanel has it now. Locked and empty hashes are left out. The
// file is replaced in one step and only the cpmigrate user can read it.
//
// It is only replaced when its content changed (a new or removed mailbox,
// a changed password): compared with the file in memory, never stored or
// logged. Otherwise only its check time moves, so an operator's
// confirmation that it is loaded stays valid.
func (w *Worker) WriteHashFile(ctx context.Context, server string) (store.HashFile, error) {
	hashFileMu.Lock()
	defer hashFileMu.Unlock()
	hf := store.HashFile{At: time.Now()}
	fail := func(err error) (store.HashFile, error) {
		hf.Error = err.Error()
		if serr := w.st.SetHashFile(server, hf); serr != nil {
			log.Printf("mail: record the hash file of %s: %v", server, serr)
		}
		return hf, err
	}
	path, err := w.HashFilePath(server)
	if err != nil {
		return hf, err
	}
	entries, err := w.st.HashFileEntries(server)
	if err != nil {
		return fail(fmt.Errorf("read the mailboxes: %w", err))
	}
	content := ""
	if len(entries) > 0 {
		pairs := make([][2]string, 0, len(entries))
		for _, e := range entries {
			pairs = append(pairs, [2]string{e.CPanelUser, e.Domain})
		}
		s := w.cfg.Migration.CPanelServers[server]
		h := remote.Host{Addr: s.Host, Port: s.Port, User: s.User, KeyFile: s.PrivateKey, KnownHosts: w.knownHosts(), Sudo: s.Sudo}
		out, err := h.RunInput(ctx, source.MailHashCommand, strings.NewReader(source.MailHashInput(pairs)))
		if err != nil {
			return fail(fmt.Errorf("read the hashes on %s: %w", server, err))
		}
		hashes, _ := source.ParseMailHashes(out)
		content, hf.Count, hf.LeftOut = hashFileContent(entries, hashes)
	}
	prev, hadPrev, err := w.st.HashFileOf(server)
	if err != nil {
		hadPrev = false
	}
	hf, err = replaceHashFile(path, content, hf, prev, hadPrev)
	if err != nil {
		return fail(err)
	}
	if err := w.st.SetHashFile(server, hf); err != nil {
		log.Printf("mail: record the hash file of %s: %v", server, err)
	}
	return hf, nil
}

// replaceHashFile writes content to path unless the file there holds it
// already (and prev, what is stored about it, is a good write): then only
// the check time moves. It returns what to store about the file.
func replaceHashFile(path, content string, hf, prev store.HashFile, hadPrev bool) (store.HashFile, error) {
	hf.CheckedAt = hf.At
	if hadPrev && prev.Error == "" && !prev.At.IsZero() {
		if old, err := os.ReadFile(path); err == nil && string(old) == content {
			prev.CheckedAt, prev.Count, prev.LeftOut = hf.At, hf.Count, hf.LeftOut
			return prev, nil
		}
	}
	return hf, writeSecretFile(path, content)
}

// hashFileContent is the hash file: one "address:hash" line per entry that
// has a hash, in address order.
func hashFileContent(entries []store.HashFileEntry, hashes map[string]string) (content string, count, leftOut int) {
	var b strings.Builder
	seen := map[string]bool{}
	for _, e := range entries {
		addr := strings.ToLower(e.Address)
		if seen[addr] {
			continue
		}
		seen[addr] = true
		h, ok := hashes[addr]
		if !ok {
			leftOut++
			continue
		}
		b.WriteString(addr + ":" + h + "\n")
		count++
	}
	return b.String(), count, leftOut
}

// writeSecretFile replaces path with content, readable by its owner only.
func writeSecretFile(path, content string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp) // no-op after the rename
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.WriteString(content); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// mailboxFree gives the billing line of a mailbox the migration just
// created price 0 (migration.bill_new_mailboxes off). Only a line still at
// the list price is changed, so a price someone set stays. A failure does
// not hold the mailbox back: it is logged for an operator to set by hand.
func (w *Worker) mailboxFree(ctx context.Context, mg int, mb cp4.Mailbox, address string, lg mailLog) {
	lines, err := w.cp4.MailgroupBilling(ctx, mg)
	if err != nil {
		lg.Warn("mailbox %s: its billing could not be read (%v): set its price to 0 in CP4 by hand", address, err)
		return
	}
	line, ok := mailboxLine(lines, mb.Username, address)
	if !ok {
		lg.Warn("mailbox %s: no line for it in the billing of mailgroup %d: set its price to 0 in CP4 by hand", address, mg)
		return
	}
	if !line.ListPrice() {
		return
	}
	if err := w.cp4.SetMailgroupLineFree(ctx, mg, line); err != nil {
		lg.Warn("mailbox %s: its price could not be set to 0 (%v): set it in CP4 by hand", address, err)
		return
	}
	lg.Info("mailbox %s is not billed: price 0 on its line in mailgroup %d", address, mg)
}

// mailboxLine finds a mailbox's line in its mailgroup's billing: its
// description ends in the mailbox's address or its login.
func mailboxLine(lines []cp4.MailboxBillingLine, username, address string) (cp4.MailboxBillingLine, bool) {
	for _, l := range lines {
		d := strings.ToLower(strings.TrimSpace(l.Description))
		if (address != "" && strings.HasSuffix(d, " "+strings.ToLower(address))) || (username != "" && strings.HasSuffix(d, " "+strings.ToLower(username))) {
			return l, true
		}
	}
	return cp4.MailboxBillingLine{}, false
}
