package mail

import (
	"strings"
	"testing"
	"time"
)

// The website mails never contradict the domain's own mail move, and never
// tell a customer to leave an MX alone that would take their mail along.
func TestWebsiteMailsFollowTheMailMove(t *testing.T) {
	planned := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	sent := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	keep := []MailRecord{{Type: "A", Name: "mail.voorbeeld.be", Value: "192.0.2.8"}, {Type: "MX", Name: "voorbeeld.be", Value: "0 mail.voorbeeld.be"}}
	for _, lang := range []string{"nl", "fr", "en"} {
		c := dnsChangeLanguages[lang]
		base := DNSChange{To: "klant@example.be", Domain: "voorbeeld.be", TargetIP: "203.0.113.5", Language: lang}

		m, err := base.Render()
		if err != nil || !strings.Contains(m.Text, c.NoteMail) {
			t.Fatalf("%s: plain: %v\n%s", lang, err, m.Text)
		}

		withKeep := base
		withKeep.KeepMail = keep
		m, _ = withKeep.Render()
		if !strings.Contains(m.Text, c.NoteMailKeep) || strings.Contains(m.Text, c.NoteMail) || !strings.Contains(m.Text, "0 mail.voorbeeld.be") || !strings.Contains(m.HTML, "192.0.2.8") {
			t.Errorf("%s: keep-mail records:\n%s", lang, m.Text)
		}

		withPlan := withKeep
		withPlan.MailMove = MailMoveState{Planned: planned}
		m, _ = withPlan.Render()
		if date := mailMoveCopyFor(lang).longDate(planned); !strings.Contains(m.Text, date) || !strings.Contains(m.Text, "192.0.2.8") {
			t.Errorf("%s: a planned move names its date (%s):\n%s", lang, date, m.Text)
		}

		moved := withKeep
		moved.MailMove = MailMoveState{Moved: true}
		m, _ = moved.Render()
		if !strings.Contains(m.Text, c.NoteMailMoved) || strings.Contains(m.Text, "192.0.2.8") {
			t.Errorf("%s: mail moved already: no keep-mail records:\n%s", lang, m.Text)
		}

		waiting := base
		waiting.MailMove = MailMoveState{Waiting: true, SentOn: sent}
		m, _ = waiting.Render()
		if !strings.Contains(m.Text, mailMoveCopyFor(lang).longDate(sent)) || strings.Contains(m.Text, c.NoteMail) {
			t.Errorf("%s: waiting for the mail records:\n%s", lang, m.Text)
		}

		mc := migratedLanguages[lang]
		for state, want := range map[string]MailMoveState{"none": {}, "moved": {Moved: true}, "waiting": {Waiting: true, SentOn: sent}, "planned": {Planned: planned}} {
			mm, err := Migrated{To: "klant@example.be", Domain: "voorbeeld.be", Language: lang, MailMove: want}.Render()
			if err != nil {
				t.Fatal(err)
			}
			says := strings.Contains(mm.Text, mc.Mail)
			if (state == "none") != says {
				t.Errorf("%s migrated mail (%s) says nothing changed for email: %v\n%s", lang, state, says, mm.Text)
			}
			for _, part := range []string{mm.Text, mm.HTML} {
				if strings.Contains(part, "%!") || strings.Contains(part, "%s") {
					t.Errorf("%s migrated mail (%s): format leftover", lang, state)
				}
			}
		}
	}
}
