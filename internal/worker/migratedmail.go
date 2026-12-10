package worker

import (
	"fmt"
	"log"
	"strings"

	"github.com/xenius/cpanel-migration/internal/mail"
	"github.com/xenius/cpanel-migration/internal/store"
)

const settingAutoMigratedMail = "auto_migrated_mail"

// AutoMigratedMail reports whether the "your website has moved" mail goes
// out by itself when an account's migration completes with its DNS on CP4.
func (w *Worker) AutoMigratedMail() bool { return w.autoMigratedMail.Load() }

// SetAutoMigratedMail changes AutoMigratedMail and stores it, so a restart
// keeps it.
func (w *Worker) SetAutoMigratedMail(on bool) error {
	v := "0"
	if on {
		v = "1"
	}
	if err := w.st.SetSetting(settingAutoMigratedMail, v); err != nil {
		return err
	}
	w.autoMigratedMail.Store(on)
	log.Printf("worker: automatic migrated mail turned %s", map[bool]string{true: "on", false: "off"}[on])
	return nil
}

// MigratedMail renders the mail for a job. Empty to and lang mean the
// client's own address and language.
func (w *Worker) MigratedMail(job *store.Job, to, lang string) (mail.Message, string, string, error) {
	if to == "" {
		to = job.ClientEmail
	}
	if lang == "" {
		lang = job.ClientLanguage
	}
	lang = mail.LanguageFor(lang)
	m, err := mail.Migrated{
		To: to, ClientName: job.ClientName, Domain: job.Domain,
		PanelURL: w.cfg.Migration.CustomerPanelURL, Language: lang,
		MailMove: w.MailMoveOf(job.ID, job.Domain), MailClientHosts: w.mailClientHosts(job),
	}.Render()
	return m, to, lang, err
}

// mailClientHosts are the domains whose MX the DNS step pointed at
// mail.<domain>, except those whose mail moved to CP4 since.
func (w *Worker) mailClientHosts(job *store.Job) []mail.MailClientHost {
	var out []mail.MailClientHost
	for _, h := range job.Target.Report.MailClientHosts {
		d := strings.TrimPrefix(h, "mail.")
		if d == h || w.mailSwitched(job.ID, d) {
			continue
		}
		out = append(out, mail.MailClientHost{Domain: d, Host: h})
	}
	return out
}

// SendMigratedMail mails the customer that the migration is finished and
// records it on the job (not in test mode, where it went to the redirect
// address). step is who asked: "OPERATOR", or the step that completed the
// job. It returns the address the mail went to.
func (w *Worker) SendMigratedMail(job *store.Job, to, lang, step string) (string, error) {
	m, to, lang, err := w.MigratedMail(job, to, lang)
	if err != nil {
		return "", err
	}
	if to == "" {
		return "", fmt.Errorf("no recipient: this client has no email address")
	}
	sentTo, err := mail.Send(w.cfg.Migration.SMTP, m)
	if err != nil {
		_ = w.st.AddEvent(job.ID, "error", step, "migration finished mail to "+to+" failed: "+err.Error())
		return "", err
	}
	note := fmt.Sprintf("migration finished mail sent to %s (%s)", to, lang)
	if sentTo != to {
		note += " — test mode, delivered to " + sentTo
	} else if err := w.st.MarkMigratedEmailSent(job.ID, to); err != nil {
		return sentTo, err
	}
	_ = w.st.AddEvent(job.ID, "info", step, note)
	log.Printf("job %d %s: %s", job.ID, job.Domain, note)
	return sentTo, nil
}

// NotifyMigrated sends the mail for a job that just reached DNS_UPDATED,
// when the automatic mail is on and the customer has not had it yet. A
// mail that cannot be sent is a line in the job's log, never a failed job.
func (w *Worker) NotifyMigrated(id int) {
	if !w.AutoMigratedMail() {
		return
	}
	job, err := w.st.Get(id)
	if err != nil || job.Status != store.DNSUpdated || job.MigratedEmailSentAt != nil {
		return
	}
	if missing := job.Target.Report.NoHTTPS; len(missing) > 0 {
		// Not "your site has moved" while visitors get a certificate
		// warning: retryHTTPS sends it once every name has HTTPS.
		_ = w.st.AddEvent(job.ID, "info", store.StepDNS, fmt.Sprintf("migration finished mail waits until %s has HTTPS", strings.Join(missing, ", ")))
		return
	}
	if _, err := w.SendMigratedMail(job, "", "", store.StepDNS); err != nil {
		log.Printf("job %d %s: migration finished mail: %v", job.ID, job.Domain, err)
		if job.ClientEmail == "" || !w.cfg.Migration.SMTP.Ready() {
			_ = w.st.AddEvent(job.ID, "warn", store.StepDNS, "migration finished mail not sent: "+err.Error())
		}
	}
}
