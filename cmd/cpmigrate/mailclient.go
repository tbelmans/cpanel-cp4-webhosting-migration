package main

import (
	"bufio"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/xenius/cpanel-migration/internal/config"
	"github.com/xenius/cpanel-migration/internal/mail"
	"github.com/xenius/cpanel-migration/internal/store"
)

// mailClientSentPrefix starts the job log line of a notice that went to
// the customer (not one redirected in test mode): it is sent once.
const mailClientSentPrefix = "mail-client notice sent to "

// mailClientNotice is a one-off for accounts whose website moved before the
// "migrated" mail asked to change mail apps set up with the domain itself
// to mail.<domain>. file holds "<job id> TAB <domain>[,<domain>…]": the
// domains whose MX the DNS step pointed at mail.<domain>. Every job gets
// those names in its report, so a later "migrated" mail carries the
// request. A job whose "migrated" mail went out gets the separate notice,
// once; domains whose mail moved to CP4 since are left out. Without send
// nothing is written or sent: each mail is listed with its text. demo
// sends the first notice that would go out to that address instead, and
// writes nothing.
func mailClientNotice(cfg *config.Config, st *store.Store, file string, send bool, demo string) error {
	if demo != "" {
		send = false
	}
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	var sent, skipped, failed int
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		idStr, list, ok := strings.Cut(line, "\t")
		id, err := strconv.Atoi(strings.TrimSpace(idStr))
		if !ok || err != nil {
			return fmt.Errorf("bad line %q: want <job id> TAB <domains>", line)
		}
		job, err := st.Get(id)
		if err != nil {
			return fmt.Errorf("job %d: %w", id, err)
		}
		switched := map[string]bool{}
		sws, err := st.MailSwitches(id)
		if err != nil {
			return fmt.Errorf("job %d: %w", id, err)
		}
		for _, s := range sws {
			if s.SwitchedAt != nil {
				switched[strings.ToLower(s.Domain)] = true
			}
		}
		var hosts []mail.MailClientHost
		for _, d := range strings.Split(list, ",") {
			d = strings.ToLower(strings.TrimSpace(d))
			if d == "" || switched[d] {
				continue
			}
			hosts = append(hosts, mail.MailClientHost{Domain: d, Host: "mail." + d})
		}
		if len(hosts) == 0 {
			fmt.Printf("job %d %s: mail moved to CP4, nothing to do\n", id, job.Domain)
			skipped++
			continue
		}

		// The names on the job, for a "migrated" mail still to come.
		if send {
			changed := false
			for _, h := range hosts {
				if !slices.Contains(job.Target.Report.MailClientHosts, h.Host) {
					job.Target.Report.MailClientHosts = append(job.Target.Report.MailClientHosts, h.Host)
					changed = true
				}
			}
			if changed {
				if err := st.Save(job); err != nil {
					return fmt.Errorf("job %d: save: %w", id, err)
				}
			}
		}

		if job.MigratedEmailSentAt == nil {
			fmt.Printf("job %d %s: no \"migrated\" mail yet; it will carry the request\n", id, job.Domain)
			skipped++
			continue
		}
		events, err := st.Events(id)
		if err != nil {
			return fmt.Errorf("job %d: %w", id, err)
		}
		if slices.ContainsFunc(events, func(e store.Event) bool { return strings.HasPrefix(e.Message, mailClientSentPrefix) }) {
			fmt.Printf("job %d %s: notice already sent\n", id, job.Domain)
			skipped++
			continue
		}
		to := job.MigratedEmailTo
		if to == "" {
			to = job.ClientEmail
		}
		m, err := mail.MailClientNotice{To: to, ClientName: job.ClientName, Language: job.ClientLanguage, Domain: job.Domain, Hosts: hosts}.Render()
		if err != nil {
			return fmt.Errorf("job %d: %w", id, err)
		}
		if demo != "" {
			m.Subject = "[DEMO → " + to + "] " + m.Subject
			m.To = demo
			sentTo, err := mail.Send(cfg.Migration.SMTP, m)
			if err != nil {
				return fmt.Errorf("demo: %w", err)
			}
			fmt.Printf("demo of job %d %s (for %s, %s) sent to %s\n", id, job.Domain, to, mail.LanguageFor(job.ClientLanguage), sentTo)
			return nil
		}
		if !send {
			fmt.Printf("=== job %d %s → %s (%s)\nSubject: %s\n\n%s\n", id, job.Domain, to, mail.LanguageFor(job.ClientLanguage), m.Subject, m.Text)
			continue
		}
		sentTo, err := mail.Send(cfg.Migration.SMTP, m)
		if err != nil {
			fmt.Printf("job %d %s: FAILED: %v\n", id, job.Domain, err)
			_ = st.AddEvent(id, "error", "OPERATOR", fmt.Sprintf("mail-client notice to %s failed: %v", to, err))
			failed++
			continue
		}
		msg := mailClientSentPrefix + to
		if sentTo != to {
			msg = fmt.Sprintf("mail-client notice to %s (test mode: delivered to %s)", to, sentTo)
		}
		_ = st.AddEvent(id, "info", "OPERATOR", msg)
		fmt.Printf("job %d %s: %s\n", id, job.Domain, msg)
		sent++
	}
	if err := sc.Err(); err != nil {
		return err
	}
	if send {
		fmt.Printf("%d sent, %d skipped, %d failed\n", sent, skipped, failed)
	}
	return nil
}
