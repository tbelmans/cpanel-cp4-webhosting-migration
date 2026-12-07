package mail

import (
	"fmt"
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
			Mailboxes: []string{"info@example.be"}, ClientHost: "mail.xenius.be", WebmailURL: "webmail.xenius.be"}.Render()
		if err != nil {
			t.Fatal(err)
		}
		// The user name is the address: the mail names the address, never a CP4 login.
		userName := map[string]string{"nl": "je volledige e-mailadres", "fr": "votre adresse e-mail complète", "en": "your full email address"}[lang]
		for _, part := range []string{mov.HTML, mov.Text} {
			if !strings.Contains(part, userName) || !strings.Contains(part, "info@example.be") || strings.Contains(part, "mb0") {
				t.Errorf("%s moved mail: the user name is not the full address:\n%s", lang, part)
			}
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
		if !strings.Contains(mov.Text, "mail.xenius.be, p") || !strings.Contains(mov.Text, "993") || !strings.Contains(mov.HTML, `href="https://webmail.xenius.be"`) {
			t.Errorf("%s moved:\n%s", lang, mov.Text)
		}
	}
	if _, err := (MailAnnounce{To: "x@example.be"}).Render(); err == nil {
		t.Error("an announcement without date and domains was rendered")
	}
}

func TestMailDNSActionSPFOnlyAndReminderDate(t *testing.T) {
	sent := time.Date(2026, 12, 4, 9, 1, 0, 0, time.UTC)
	for lang, date := range map[string]string{"nl": "vrijdag 4 december 2026", "fr": "vendredi 4 décembre 2026", "en": "Friday 4 December 2026"} {
		rem, err := MailDNSAction{To: "klant@example.be", Language: lang, Reminder: true, SentOn: sent,
			Domains: []MailDomainRecords{{Domain: "voorbeeld.be", Records: []MailRecord{{Type: "MX", Name: "voorbeeld.be", Value: "10 smtp1.xenius.be"}}}}}.Render()
		if err != nil || !strings.Contains(rem.Text, date) || !strings.Contains(rem.HTML, date) {
			t.Errorf("%s reminder does not name %q: %v\n%s", lang, date, err, rem.Text)
		}
		spf, err := MailDNSAction{To: "klant@example.be", Language: lang, SPFOnly: true,
			Domains: []MailDomainRecords{{Domain: "voorbeeld.be", Records: []MailRecord{{Type: "TXT", Name: "voorbeeld.be", Value: "v=spf1 a mx include:_spf.xenius.be ?all"}}}}}.Render()
		if err != nil {
			t.Fatal(err)
		}
		for _, part := range []string{spf.Subject, spf.HTML, spf.Text} {
			if strings.Contains(part, "%!") || strings.Contains(part, "%s") {
				t.Errorf("%s SPF mail has a format leftover:\n%s", lang, part)
			}
		}
		noteMX := mailMoveLanguages[lang].ActNoteMX
		if !strings.Contains(spf.Subject, "voorbeeld.be") || !strings.Contains(spf.Text, "include:_spf.xenius.be") || strings.Contains(spf.Text, noteMX) || strings.Contains(spf.HTML, noteMX) {
			t.Errorf("%s SPF mail: %q\n%s", lang, spf.Subject, spf.Text)
		}
	}
}

// Mail apps keep working (the password moves along): the announcement gives
// the settings to use, with mail.xenius.be, and promises none for later.
func TestAnnouncementGivesTheSettings(t *testing.T) {
	at := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	for lang, old := range map[string]string{"nl": "nieuwe instellingen nodig", "fr": "aura besoin de nouveaux réglages", "en": "needs new settings"} {
		c := mailMoveLanguages[lang]
		for _, host := range []string{"mail.xenius.be", ""} { // "" falls back to mail.xenius.be
			m, err := MailAnnounce{To: "klant@example.be", Language: lang, Domains: []string{"voorbeeld.be"}, Date: at,
				ClientHost: host, WebmailURL: "https://webmail.xenius.be/"}.Render()
			if err != nil {
				t.Fatal(err)
			}
			for _, part := range []string{m.Text, m.HTML} {
				for _, want := range []string{"mail.xenius.be", "993", "465", "587", c.MovUserValue, c.MovPasswordValue, "webmail.xenius.be"} {
					if !strings.Contains(part, want) {
						t.Errorf("%s announcement (host %q) misses %q", lang, host, want)
					}
				}
				if strings.Contains(part, old) || strings.Contains(part, "mail.voorbeeld.be") || strings.Contains(part, "%!") {
					t.Errorf("%s announcement still promises new settings, names the customer's mail host or has a leftover:\n%s", lang, part)
				}
			}
		}
		if mv, _ := (MailMoved{To: "klant@example.be", Language: lang, Domains: []string{"voorbeeld.be"}, ClientHost: "mail.xenius.be"}).Render(); strings.Contains(strings.ToLower(mv.Subject), "settings") || strings.Contains(mv.Subject, "instellingen") || strings.Contains(mv.Subject, "réglages") {
			t.Errorf("%s moved subject still promises settings: %q", lang, mv.Subject)
		}
	}
}

// The mail proxy's CNAME for mail.<domain> comes with a note to remove an
// A or AAAA record of that name; without it, no note.
func TestRecordsMailMailHostNote(t *testing.T) {
	for _, lang := range []string{"nl", "fr", "en"} {
		m := MailDNSAction{To: "klant@example.be", Language: lang, Domains: []MailDomainRecords{{Domain: "voorbeeld.be", Records: []MailRecord{
			{Type: "MX", Name: "voorbeeld.be", Value: "10 smtp1.xenius.be"}, {Type: "CNAME", Name: "autoconfig.voorbeeld.be", Value: "autodiscover.level27.eu"},
			{Type: "CNAME", Name: "mail.voorbeeld.be", Value: "mailproxy.xenius.be"}}}}}
		r, _ := m.Render()
		note := fmt.Sprintf(mailMoveLanguages[lang].ActNoteMailHost, "mail.voorbeeld.be")
		if !strings.Contains(r.Text, note) || !strings.Contains(r.Text, "mailproxy.xenius.be") {
			t.Errorf("%s: no note for mail.voorbeeld.be:\n%s", lang, r.Text)
		}
		m.Domains[0].Records = m.Domains[0].Records[:2]
		if r, _ := m.Render(); strings.Contains(r.Text, "AAAA") {
			t.Errorf("%s: a note without a mail. CNAME", lang)
		}
	}
}
