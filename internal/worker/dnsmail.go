package worker

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/xenius/cpanel-migration/internal/mail"
	"github.com/xenius/cpanel-migration/internal/store"
	"github.com/xenius/cpanel-migration/internal/supportpal"
)

// The "change your DNS" mail of the website migration, for an account on
// nameservers Xenius does not run. An operator can send it from the
// dashboard; the DNS watch sends it by itself to an account that waits for
// its customer (DNS_MANUAL_REQUIRED), then reminds the customer after 3, 7
// and 14 days (reminderAt, as for the mail move) and adds a follow-up to
// call them after 21 (overdueAfter).

// minReminderGap keeps reminders apart: an account that has waited for
// weeks already gets them one at a time, and a reminder an operator sent
// pushes the next one back.
const minReminderGap = 3 * 24 * time.Hour

// overduePrefix starts the follow-up of an account whose customer has not
// changed DNS in overdueAfter.
const overduePrefix = "Overdue: the customer has not pointed"

// DNSMailable says why a job cannot get the "change your DNS" mail, or nil.
func DNSMailable(job *store.Job) error {
	if job.IsXeniusNS == nil || *job.IsXeniusNS {
		return fmt.Errorf("only for domains on nameservers Xenius does not manage (checked in the DNS step)")
	}
	if job.TargetServerIP == "" {
		return fmt.Errorf("this account has no CP4 server yet")
	}
	return nil
}

// DNSChangeMail renders the "change your DNS" mail, or its reminder, for
// the names that do not point at CP4 yet. to and lang default to the
// client's; the address and language used are returned.
func (w *Worker) DNSChangeMail(ctx context.Context, job *store.Job, to, lang string, reminder bool) (mail.Message, string, string, error) {
	if to == "" {
		to = job.ClientEmail
	}
	if lang == "" {
		lang = job.ClientLanguage
	}
	lang = mail.LanguageFor(lang)
	m := mail.DNSChange{
		To: to, ClientName: job.ClientName, Domain: job.Domain, Nameservers: job.Nameservers,
		TargetIP: job.TargetServerIP, PreviewURL: job.CP4DemoURL, Language: lang, Hosts: PendingHosts(job),
		KeepMail: w.WebsiteKeepMail(ctx, job), MailMove: w.MailMoveOf(job.ID, job.Domain),
	}
	if reminder {
		m.Reminder = true
		if job.DNSEmailSentAt != nil {
			m.SentOn = *job.DNSEmailSentAt
		}
	}
	msg, err := m.Render()
	return msg, to, lang, err
}

// DNSMailSent is how a "change your DNS" mail went.
type DNSMailSent struct {
	SentTo        string // where it was delivered: the test address in test mode
	Ticket        string // the account's help desk ticket, "" without one
	TicketCreated bool
}

// SendDNSChange sends the "change your DNS" mail (or its reminder) and
// records it on the job. The first mail opens a help desk ticket in the
// customer's name, once per account; when the help desk refuses it nothing
// is mailed. operator tells an operator's send from the DNS watch's.
//
// In test mode (smtp.redirect_to) an operator's mail is not recorded, so it
// can be sent for real later; the DNS watch's is, or it would send it
// again at every round.
func (w *Worker) SendDNSChange(ctx context.Context, job *store.Job, to, lang string, reminder, operator bool) (DNSMailSent, error) {
	var out DNSMailSent
	if err := DNSMailable(job); err != nil {
		return out, err
	}
	smtp := w.cfg.Migration.SMTP
	if !smtp.Ready() {
		return out, fmt.Errorf("mail is not configured (migration.smtp host and from)")
	}
	m, to, lang, err := w.DNSChangeMail(ctx, job, to, lang, reminder)
	if err != nil {
		return out, err
	}
	if to == "" {
		return out, fmt.Errorf("no recipient: this client has no email address")
	}
	step := store.StepDNS
	if operator {
		step = "OPERATOR"
	}
	lg := &jobLog{st: w.st, job: job, step: step}
	what := "DNS instructions mail"
	if reminder {
		what = fmt.Sprintf("reminder %d of the DNS instructions", job.DNSReminders+1)
	}

	out.Ticket = job.DNSTicketNumber
	if sup := w.cfg.Migration.Support; sup.Ready() && !reminder && (out.Ticket == "" || smtp.RedirectTo != "") {
		t := supportpal.Ticket{UserEmail: to, UserName: job.ClientName, Subject: m.Subject, Text: m.Text}
		if smtp.RedirectTo != "" {
			// Test mode, as for the mail: not in the customer's name.
			t = supportpal.Ticket{UserEmail: smtp.RedirectTo, Subject: "[TEST → " + to + "] " + m.Subject, Text: m.Text}
		}
		tctx, cancel := context.WithTimeout(ctx, time.Minute)
		tk, err := supportpal.CreateTicket(tctx, sup, t)
		cancel()
		if err != nil {
			lg.Error("help desk ticket for the DNS change failed, nothing mailed: %v", err)
			return out, fmt.Errorf("help desk ticket: %w — nothing was mailed", err)
		}
		out.Ticket, out.TicketCreated = tk.Number, true
		if tk.Warning != "" {
			lg.Warn("help desk ticket #%s: %s", tk.Number, tk.Warning)
		}
		if smtp.RedirectTo != "" {
			lg.Info("help desk ticket #%s opened for %s — test mode, not in the customer's name", tk.Number, t.UserEmail)
		} else {
			if err := w.st.MarkDNSTicket(job.ID, tk.ID, tk.Number); err != nil {
				return out, err
			}
			lg.Info("help desk ticket #%s opened for %s", tk.Number, t.UserEmail)
		}
	}

	sentTo, err := mail.Send(smtp, m)
	if err != nil {
		msg := fmt.Sprintf("%s to %s failed: %v", what, to, err)
		if out.TicketCreated {
			msg += fmt.Sprintf(" (ticket #%s was opened; send again to mail the customer)", out.Ticket)
		}
		lg.Error("%s", msg)
		return out, fmt.Errorf("%s", msg)
	}
	out.SentTo = sentTo
	note := fmt.Sprintf("%s sent to %s (%s)", what, to, lang)
	if sentTo != to {
		note += " — test mode, delivered to " + sentTo
	}
	lg.Info("%s", note)
	switch {
	case reminder:
		err = w.st.CountDNSReminder(job.ID, time.Now())
	case sentTo == to || !operator:
		err = w.st.MarkDNSEmailSent(job.ID, to)
	}
	return out, err
}

// remindCustomerDNS is the DNS watch's part for an account that still
// waits for its customer: the first mail when nobody sent it, the
// reminders, and the overdue follow-up. A mail that fails is tried again
// every hour.
func (w *Worker) remindCustomerDNS(ctx context.Context, job *store.Job, now time.Time) {
	if DNSMailable(job) != nil || len(PendingHosts(job)) == 0 || !w.cfg.Migration.SMTP.Ready() {
		return
	}
	lg := &jobLog{st: w.st, job: job, step: store.StepDNS}
	if job.ClientEmail == "" {
		if tryDue(fmt.Sprintf("web:%d:no-address", job.ID), now, dailyEvery) {
			lg.Warn("the customer cannot be mailed the DNS instructions or reminders: the client has no email address")
		}
		return
	}
	if job.DNSEmailSentAt == nil {
		if tryDue(fmt.Sprintf("web:%d:dns-mail", job.ID), now, retryMailEvery) {
			if _, err := w.SendDNSChange(ctx, job, "", "", false, false); err != nil {
				lg.Warn("the DNS instructions were not mailed: %v (tried again every hour)", err)
			}
		}
		return
	}
	if dnsReminderDue(job, now) && tryDue(fmt.Sprintf("web:%d:dns-reminder", job.ID), now, retryMailEvery) {
		if _, err := w.SendDNSChange(ctx, job, "", "", true, false); err != nil {
			lg.Warn("reminder %d of the DNS instructions not sent: %v (tried again every hour)", job.DNSReminders+1, err)
		}
	}
	if since := now.Sub(*job.DNSEmailSentAt); since >= overdueAfter {
		r := &job.Target.Report
		for _, f := range r.FollowUps {
			if strings.HasPrefix(f, overduePrefix) {
				return
			}
		}
		var names []string
		for _, h := range PendingHosts(job) {
			if !strings.HasPrefix(h, "www.") {
				names = append(names, h)
			}
		}
		r.AddFollowUp(fmt.Sprintf("%s %s at CP4 in %d days (DNS instructions mailed %s, %d reminder(s)): call them",
			overduePrefix, strings.Join(names, ", "), int(since.Hours()/24), job.DNSEmailSentAt.Local().Format("02/01/2006"), job.DNSReminders))
		if err := w.st.SaveTarget(job.ID, job.Target); err != nil {
			lg.Error("save: %v", err)
			return
		}
		lg.Warn("overdue: the customer has not changed DNS in %d days: call them", int(since.Hours()/24))
	}
}

// dnsReminderDue reports whether the next reminder of the DNS mail is due:
// 3, 7 and 14 days after the mail, and at least minReminderGap after the
// last reminder.
func dnsReminderDue(job *store.Job, now time.Time) bool {
	if job.DNSEmailSentAt == nil || job.DNSReminders >= len(reminderAt) || now.Sub(*job.DNSEmailSentAt) < reminderAt[job.DNSReminders] {
		return false
	}
	return job.DNSReminderAt == nil || now.Sub(*job.DNSReminderAt) >= minReminderGap
}

// NextDNSReminder is when the DNS watch sends the next reminder of the DNS
// mail, or nil when it sends none: the account does not wait for its
// customer, the mail was never sent, the reminders are all sent, or the
// watch does not run (dry run, dns_watch_interval off).
func (w *Worker) NextDNSReminder(job *store.Job) *time.Time {
	if job.Status != store.DNSManualRequired || job.DNSEmailSentAt == nil || job.DNSReminders >= len(reminderAt) ||
		DNSMailable(job) != nil || len(PendingHosts(job)) == 0 || w.DryRun() || w.cfg.DNSWatchInterval() <= 0 {
		return nil
	}
	at := job.DNSEmailSentAt.Add(reminderAt[job.DNSReminders])
	if job.DNSReminderAt != nil {
		if gap := job.DNSReminderAt.Add(minReminderGap); gap.After(at) {
			at = gap
		}
	}
	return &at
}
