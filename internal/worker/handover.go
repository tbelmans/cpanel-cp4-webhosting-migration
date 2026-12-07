package worker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/xenius/cpanel-migration/internal/handover"
	"github.com/xenius/cpanel-migration/internal/mail"
	"github.com/xenius/cpanel-migration/internal/remote"
	"github.com/xenius/cpanel-migration/internal/source"
	"github.com/xenius/cpanel-migration/internal/store"
)

// The handover: after a domain's mail switched, each of its mailboxes gets
// one message in its INBOX on the new mail server with what it kept on
// cPanel besides its mail (contacts, calendars, signatures) as files, and
// how to import them. It is read on the cPanel server as the account
// (source.HandoverCommand), turned into files here (package handover), and
// written into the Maildir from the cPanel server over the copy's login
// (source.MailDeliverCommand). A mailbox with nothing to bring gets no
// message. The message is named after the job and the mailbox, so running
// it again never puts it there twice; the mirror copy leaves it alone.

// handoverMu keeps the scheduler and an operator from handing over the
// same mailboxes at once.
var handoverMu sync.Mutex

// handoverID names a mailbox's message in the Maildir.
func handoverID(jobID int, address string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(address)))
	return fmt.Sprintf("%d-%s", jobID, hex.EncodeToString(sum[:6]))
}

// handOver puts the handover message into the mailboxes of the given
// domains that are in CP4, were copied and have not had it yet. A mailbox
// that fails keeps no handover time and is tried again on the next call.
func (w *Worker) handOver(ctx context.Context, job *store.Job, src remote.Host, domains map[string]bool, lg mailLog) (done, failed int) {
	if w.DryRun() {
		return 0, 0
	}
	handoverMu.Lock()
	defer handoverMu.Unlock()
	boxes, err := w.st.Mailboxes(job.ID)
	if err != nil {
		lg.Warn("handover: read the mailboxes: %v", err)
		return 0, 0
	}
	var todo []store.MailboxRow
	var addrs []string
	for _, b := range boxes {
		if !domains[b.Domain] || b.HandoverAt != nil || b.Status != store.ItemCreated || !b.OnCPanel ||
			b.CP4Username == "" || b.CP4MailgroupID == 0 || b.CopiedAt == nil {
			continue
		}
		todo = append(todo, b)
		addrs = append(addrs, b.Address)
	}
	if len(todo) == 0 {
		return 0, 0
	}
	out, err := src.RunInput(ctx, source.HandoverCommand(job.CPanelUser), strings.NewReader(source.HandoverInput(addrs)))
	if err != nil {
		lg.Warn("handover: read the contacts, calendars and signatures on %s: %v", job.SourceServer, err)
		for _, b := range todo {
			_ = w.st.SetHandover(job.ID, b.Address, nil, "could not read them on cPanel: "+clipMsg(err.Error(), 300))
		}
		return 0, len(todo)
	}
	data := source.ParseHandover(out)
	now := time.Now()
	for _, b := range todo {
		note, ok := w.handOverBox(ctx, job, src, b, data, now, lg)
		var at *time.Time
		if ok {
			t := now
			at = &t
			done++
		} else {
			failed++
		}
		if err := w.st.SetHandover(job.ID, b.Address, at, note); err != nil {
			lg.Warn("handover: store the result of %s: %v", b.Address, err)
		}
	}
	return done, failed
}

// handOverBox hands over one mailbox. ok is false when it has to be tried
// again.
func (w *Worker) handOverBox(ctx context.Context, job *store.Job, src remote.Host, b store.MailboxRow, data source.Handover, now time.Time, lg mailLog) (note string, ok bool) {
	box := data.Boxes[b.Address]
	if box == nil {
		return "the cPanel server returned nothing for this mailbox", false
	}
	exp := handover.Build(box, data.TZ, now)
	left := ""
	if len(exp.Left) > 0 {
		left = "; " + strings.Join(exp.Left, "; ")
	}
	if exp.Empty() {
		lg.Info("handover: %s has no contacts, calendars or signatures on cPanel: no message", b.Address)
		return "nothing to bring along: no contacts, calendars or signatures" + left, true
	}
	lang := handover.Language(box.Language)
	if lang == "" {
		lang = job.ClientLanguage
	}
	msg, err := handoverMail(exp, b.Address, lang, w.cfg.Migration.MailDNS.WebmailURL).Bytes(w.cfg.Migration.SMTP, now)
	if err != nil {
		return "build the message: " + err.Error(), false
	}
	if len(msg) > mail.MaxHandoverBytes {
		lg.Warn("handover: %s: the message would be %s, over the limit: %s stay on cPanel", b.Address, humanBytes(int64(len(msg))), exp.Summary())
		return fmt.Sprintf("not put in the mailbox: the message would be %s, over the limit of %s; %s stay on cPanel%s",
			humanBytes(int64(len(msg))), humanBytes(mail.MaxHandoverBytes), exp.Summary(), left), true
	}
	host := b.MailServer
	if host == "" {
		if g, err := w.cp4.GetMailgroup(ctx, b.CP4MailgroupID); err == nil {
			host, _ = w.cp4.MailServerHost(ctx, g.MailboxSystem)
		}
	}
	if !source.ValidDomain(host) {
		return "the mailbox's mail server is not known", false
	}
	mt := w.cfg.Migration.MailTarget
	c := source.MailCopy{
		User: job.CPanelUser, Domain: b.Domain, Local: b.Address[:strings.LastIndex(b.Address, "@")],
		MailServer: w.mailServer(host), Dest: mt.MailboxPath(b.CP4Username), Owner: mt.Owner,
	}
	cmd, err := source.MailDeliverCommand(c, handoverID(job.ID, b.Address))
	if err != nil {
		return err.Error(), false
	}
	out, err := src.RunInput(ctx, cmd, bytes.NewReader(msg))
	if err != nil {
		lg.Warn("handover: %s → %s: %v", b.Address, host, err)
		return "put it in the mailbox: " + clipMsg(err.Error(), 300), false
	}
	delivered, err := source.ParseDeliver(out)
	if err != nil {
		return err.Error(), false
	}
	if delivered {
		lg.Info("handover: %s: message with %s put in the mailbox on %s", b.Address, exp.Summary(), host)
	} else {
		lg.Info("handover: %s: the message was already in the mailbox", b.Address)
	}
	return "message in the mailbox: " + exp.Summary() + left, true
}

// handoverMail is the message for an export.
func handoverMail(e handover.Export, to, lang, webmail string) mail.Handover {
	h := mail.Handover{To: to, Language: lang, Contacts: e.Contacts, VCF: e.VCF, CSV: e.CSV, WebmailURL: webmail}
	for _, c := range e.Calendars {
		h.Calendars = append(h.Calendars, mail.HandoverCalendar{Name: c.Name, Events: c.Events, ICS: c.ICS})
	}
	for _, s := range e.Signatures {
		h.Signatures = append(h.Signatures, mail.HandoverSignature{Identities: s.Identities, HTML: s.HTML, Body: s.Body, Text: s.Text})
	}
	return h
}

// HandOverNow hands over an account's copied mailboxes now, switched or
// not: an operator's action, e.g. to try the message on a test mailbox or
// after a failure. The mirror copy does not remove the message.
func (w *Worker) HandOverNow(ctx context.Context, id int) error {
	if w.DryRun() {
		return fmt.Errorf("dry run is on: nothing is put in the mailboxes")
	}
	job, err := w.st.Get(id)
	if err != nil {
		return err
	}
	boxes, err := w.st.Mailboxes(id)
	if err != nil {
		return err
	}
	domains := map[string]bool{}
	for _, b := range boxes {
		domains[b.Domain] = true
	}
	lg := &jobLog{st: w.st, job: job, step: store.StepMail}
	src, err := w.sourceHost(ctx, job, lg)
	if err != nil {
		return err
	}
	done, failed := w.handOver(ctx, job, src, domains, lg)
	lg.Info("handover by an operator: %d mailbox(es) done, %d failed", done, failed)
	return nil
}

// HandoverPreview is the handover message with made-up content, for the
// dashboard: the customer's own contacts are never shown there.
func (w *Worker) HandoverPreview(job *store.Job, lang string) (mail.Message, error) {
	if lang == "" {
		lang = job.ClientLanguage
	}
	addr := "info@example.be"
	if boxes, err := w.st.Mailboxes(job.ID); err == nil && len(boxes) > 0 {
		addr = boxes[0].Address
	}
	return mail.Handover{
		To: addr, Language: lang, Contacts: 124, VCF: []byte("x"), CSV: []byte("x"),
		Calendars: []mail.HandoverCalendar{{Events: 312, ICS: []byte("x")}, {Name: "Team", Events: 18, ICS: []byte("x")}},
		Signatures: []mail.HandoverSignature{{
			Identities: []string{"Jan Peeters <" + addr + ">"}, HTML: true,
			Body: `<p><strong>Jan Peeters</strong><br>Zaakvoerder<br><span style="color:#287870">Voorbeeld BV</span> · +32 3 123 45 67</p>`,
			Text: "Jan Peeters\nZaakvoerder\nVoorbeeld BV · +32 3 123 45 67",
		}},
		WebmailURL: w.cfg.Migration.MailDNS.WebmailURL,
	}.Render()
}
