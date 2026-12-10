package mail

import (
	"fmt"
	"html/template"
	"strings"
	"testing"
)

// The website move pointed the MX at mail.<domain>: the "migrated" mail asks
// to change mail apps set up with the domain itself, in every language.
func TestMigratedAsksToChangeMailApps(t *testing.T) {
	hosts := []MailClientHost{{Domain: "intter.be", Host: "mail.intter.be"}}
	for _, lang := range Languages {
		c, mc := migratedLanguages[lang], mailClientLanguages[lang]
		pair := fmt.Sprintf(mc.Pair, "intter.be", "mail.intter.be")
		m, err := Migrated{To: "k@x.be", Domain: "intter.be", Language: lang, MailClientHosts: hosts}.Render()
		if err != nil {
			t.Fatal(err)
		}
		for i, part := range []string{m.Text, m.HTML} {
			for _, want := range []string{pair, mc.After} {
				if i == 1 {
					want = template.HTMLEscapeString(want)
				}
				if !strings.Contains(part, want) {
					t.Errorf("%s: misses %q:\n%s", lang, want, part)
				}
			}
			if strings.Contains(part, c.Mail) || strings.Contains(part, "%!") {
				t.Errorf("%s: still says nothing changed for email, or a format leftover:\n%s", lang, part)
			}
		}
		if !strings.Contains(m.Text, mc.Done) || !strings.Contains(m.Text, fmt.Sprintf(c.DoneAct, "intter.be")) || strings.Contains(m.Text, fmt.Sprintf(c.Done, "intter.be")) {
			t.Errorf("%s: intro still says there is nothing to do:\n%s", lang, m.Text)
		}

		// Mail already moved to CP4: no request; without hosts: as before.
		for _, mm := range []Migrated{
			{To: "k@x.be", Domain: "intter.be", Language: lang, MailClientHosts: hosts, MailMove: MailMoveState{Moved: true}},
			{To: "k@x.be", Domain: "intter.be", Language: lang},
		} {
			m, _ := mm.Render()
			if strings.Contains(m.Text, pair) || !strings.Contains(m.Text, fmt.Sprintf(c.Done, "intter.be")) {
				t.Errorf("%s: request where none is due:\n%s", lang, m.Text)
			}
		}
	}
}

// The DNS mail that asks for MX → mail.<domain> says the same, before the
// records change; other mail records alone do not.
func TestDNSChangeAsksToChangeMailApps(t *testing.T) {
	for _, lang := range Languages {
		mc := mailClientLanguages[lang]
		pair := fmt.Sprintf(mc.Pair, "voorbeeld.be", "mail.voorbeeld.be")
		m := DNSChange{To: "k@x.be", Domain: "voorbeeld.be", TargetIP: "185.3.217.25", Language: lang, KeepMail: []MailRecord{
			{Type: "A", Name: "mail.voorbeeld.be", Value: "1.2.3.4"}, {Type: "MX", Name: "voorbeeld.be", Value: "0 mail.voorbeeld.be"}}}
		r, err := m.Render()
		if err != nil {
			t.Fatal(err)
		}
		for i, part := range []string{r.Text, r.HTML} {
			intro := mc.DNS
			if i == 1 {
				intro = template.HTMLEscapeString(intro)
			}
			if !strings.Contains(part, intro) || !strings.Contains(part, pair) || strings.Contains(part, "%!") {
				t.Errorf("%s: no request to change mail apps:\n%s", lang, part)
			}
		}
		m.KeepMail = m.KeepMail[:1]
		if r, _ := m.Render(); strings.Contains(r.Text, pair) {
			t.Errorf("%s: request without an MX to mail.<domain>", lang)
		}
		m.KeepMail = []MailRecord{{Type: "MX", Name: "voorbeeld.be", Value: "0 mail.voorbeeld.be"}}
		m.MailMove = MailMoveState{Moved: true}
		if r, _ := m.Render(); strings.Contains(r.Text, pair) {
			t.Errorf("%s: request after the mail moved", lang)
		}
	}
}

func TestMailClientNotice(t *testing.T) {
	hosts := []MailClientHost{{Domain: "a.be", Host: "mail.a.be"}, {Domain: "b.be", Host: "mail.b.be"}}
	for _, lang := range Languages {
		m, err := MailClientNotice{To: "k@x.be", ClientName: "Jan", Language: lang, Domain: "a.be", Hosts: hosts}.Render()
		if err != nil {
			t.Fatal(err)
		}
		mc := mailClientLanguages[lang]
		for _, want := range []string{fmt.Sprintf(mc.Pair, "a.be", "mail.a.be"), fmt.Sprintf(mc.Pair, "b.be", "mail.b.be"), "Jan", "a.be"} {
			if !strings.Contains(m.Text, want) || !strings.Contains(m.HTML, template.HTMLEscapeString(want)) {
				t.Errorf("%s: misses %q:\n%s", lang, want, m.Text)
			}
		}
		if m.Subject == "" || m.To != "k@x.be" || strings.Contains(m.Text+m.HTML+m.Subject, "%!") {
			t.Errorf("%s: %q %q", lang, m.Subject, m.Text)
		}
	}
	if _, err := (MailClientNotice{To: "k@x.be", Domain: "a.be"}).Render(); err == nil {
		t.Error("rendered without hosts")
	}
}
