package mail

import (
	"strings"
	"testing"
	"time"
)

func TestMailMoveMails(t *testing.T) {
	date := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC) // a Monday
	for _, lang := range Languages {
		ann, err := MailAnnounce{To: "klant@example.be", ClientName: "Jan", Language: lang, Domains: []string{"example.be", "voorbeeld.be"},
			Date: date, OwnDNS: []string{"voorbeeld.be"}}.Render()
		if err != nil {
			t.Fatal(err)
		}
		act, err := MailDNSAction{To: "klant@example.be", Language: lang, Domains: []MailDomainRecords{{
			Domain: "voorbeeld.be", Nameservers: []string{"ns1.other.net"},
			Records: []MailRecord{{"MX", "voorbeeld.be", "10 smtp1.xenius.be"}, {"TXT", "voorbeeld.be", "v=spf1 a mx include:_spf.xenius.be ~all"}},
		}}}.Render()
		if err != nil {
			t.Fatal(err)
		}
		rem, err := MailDNSAction{To: "klant@example.be", Language: lang, Reminder: true, Domains: []MailDomainRecords{{Domain: "voorbeeld.be"}}}.Render()
		if err != nil {
			t.Fatal(err)
		}
		mov, err := MailMoved{To: "klant@example.be", ClientName: "Jan", Language: lang, Domains: []string{"example.be"},
			Mailboxes: []MailboxLogin{{"info@example.be", "mb09582"}}, ClientHost: "mail.xenius.be", WebmailURL: "webmail.xenius.be"}.Render()
		if err != nil {
			t.Fatal(err)
		}
		for name, m := range map[string]Message{"announce": ann, "action": act, "reminder": rem, "moved": mov} {
			for _, part := range []string{m.Subject, m.HTML, m.Text} {
				if strings.Contains(part, "%!") || strings.Contains(part, "%s") || strings.Contains(part, "%d") {
					t.Errorf("%s/%s has a format leftover:\n%s", lang, name, part)
				}
			}
			if m.To != "klant@example.be" || m.Subject == "" || !strings.Contains(m.HTML, "<html") {
				t.Errorf("%s/%s: %+v", lang, name, m.Subject)
			}
		}
		wantDate := map[string]string{"nl": "maandag 14 december 2026", "fr": "lundi 14 décembre 2026", "en": "Monday 14 December 2026"}[lang]
		if !strings.Contains(ann.Subject, wantDate) || !strings.Contains(ann.Text, "voorbeeld.be") || !strings.Contains(ann.Text, "example.be & voorbeeld.be") {
			t.Errorf("%s announcement: %q\n%s", lang, ann.Subject, ann.Text)
		}
		if !strings.Contains(act.Text, "include:_spf.xenius.be") || !strings.Contains(act.Text, "ns1.other.net") || !strings.Contains(act.HTML, "10 smtp1.xenius.be") {
			t.Errorf("%s action:\n%s", lang, act.Text)
		}
		if act.Subject == rem.Subject {
			t.Errorf("%s: the reminder has the same subject", lang)
		}
		if !strings.Contains(mov.Text, "mb09582") || !strings.Contains(mov.Text, "mail.xenius.be, p") || !strings.Contains(mov.Text, "993") || !strings.Contains(mov.HTML, `href="https://webmail.xenius.be"`) {
			t.Errorf("%s moved:\n%s", lang, mov.Text)
		}
	}
	if _, err := (MailAnnounce{To: "x@example.be"}).Render(); err == nil {
		t.Error("an announcement without date and domains was rendered")
	}
}
