package mail

import (
	"strings"
	"testing"
	"time"
)

func TestMailReverted(t *testing.T) {
	since := time.Date(2026, 12, 3, 11, 20, 0, 0, time.Local)
	own := RevertRecords{Domain: "voorbeeld.be", Nameservers: []string{"ns1.other.net"},
		Set:    []MailRecord{{"MX", "voorbeeld.be", "0 mail.voorbeeld.be"}, {"A", "mail.voorbeeld.be", "192.0.2.8"}},
		Remove: []MailRecord{{"MX", "voorbeeld.be", "10 smtp1.xenius.be"}, {"CNAME", "mail.voorbeeld.be", "mailproxy.xenius.be"}}}
	for _, lang := range []string{"nl", "fr", "en"} {
		m, err := MailReverted{To: "klant@voorbeeld.be", ClientName: "Jan", Language: lang, Domains: []string{"voorbeeld.be"}, Since: since,
			OwnDNS: []RevertRecords{own}, Ignore: []string{"ander.be"}}.Render()
		if err != nil {
			t.Fatalf("%s: %v", lang, err)
		}
		for _, part := range []string{m.Subject, m.HTML, m.Text} {
			if strings.Contains(part, "%!") {
				t.Errorf("%s: format leftover in %q", lang, part)
			}
		}
		for _, want := range []string{"voorbeeld.be", "mail.xenius.be", "mail.voorbeeld.be", "192.0.2.8", "10 smtp1.xenius.be", "mailproxy.xenius.be", "ander.be", "2026"} {
			if !strings.Contains(m.Text, want) || !strings.Contains(m.HTML, want) {
				t.Errorf("%s: %q missing", lang, want)
			}
		}
	}
	// Xenius DNS only: no records, the host for several domains.
	m, err := MailReverted{Language: "en", Domains: []string{"a.be", "b.be"}, Since: since, ClientHost: "mail.example.net"}.Render()
	if err != nil || !strings.Contains(m.Text, "mail.example.net") || !strings.Contains(m.Text, "for example mail.a.be") || strings.Contains(m.Text, "Set:") {
		t.Errorf("%v\n%s", err, m.Text)
	}
	if _, err := (MailReverted{Language: "nl", Since: since}).Render(); err == nil {
		t.Error("a mail without domains was built")
	}
}
