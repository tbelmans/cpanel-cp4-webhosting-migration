package worker

import (
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/xenius/cpanel-migration/internal/config"
	"github.com/xenius/cpanel-migration/internal/cp4"
)

func testMailDNS() config.MailDNS {
	return config.MailDNS{
		MX:         []config.MXHost{{Host: "smtp1.xenius.be", Priority: 10}, {Host: "smtp2.xenius.be", Priority: 20}},
		SPFInclude: "_spf.xenius.be", Autodiscover: "autodiscover.level27.eu", ClientHost: "mail.xenius.be", WebmailURL: "https://webmail.xenius.be",
	}
}

// A zone as the website migration leaves it: mail still on cPanel.
func cpanelZone() []cp4.Record {
	return []cp4.Record{
		{ID: 1, Type: "MX", Content: "mail.example.be.", Priority: 0},
		{ID: 2, Type: "TXT", Content: "v=spf1 +a +mx ip4:185.59.17.20 ~all"},
		{ID: 3, Type: "TXT", Content: "google-site-verification=abc"},
		{ID: 4, Type: "A", Name: "mail", Content: "185.59.17.20"},
		{ID: 5, Type: "A", Name: "autodiscover", Content: "185.59.17.20"},
		{ID: 6, Type: "A", Name: "autoconfig", Content: "185.59.17.20"},
		{ID: 7, Type: "CNAME", Name: "webmail", Content: "mail.example.be."},
		{ID: 8, Type: "SRV", Name: "_autodiscover._tcp", Content: "0 0 443 cpanelemaildiscovery.cpanel.net."},
		{ID: 9, Type: "TXT", Name: "default._domainkey", Content: "v=DKIM1; k=rsa; p=CPANEL"},
		{ID: 10, Type: "A", Content: "194.32.155.74"},
		{ID: 11, Type: "A", Name: "www", Content: "194.32.155.74"},
		{ID: 12, Type: "A", Name: "cpanel", Content: "185.59.17.20"},
	}
}

func cp4Published() []cp4.Record {
	return []cp4.Record{
		{Type: "MX", Content: "smtp1.level27.eu.", Priority: 10},
		{Type: "TXT", Content: "v=spf1 include:_spf.level27.be ?all"},
		{Type: "TXT", Name: "level27-cp4._domainkey", Content: "v=DKIM1;h=sha256;k=rsa;p=CP4KEY"},
		{Type: "TXT", Name: "_dmarc", Content: "v=DMARC1; p=none;"},
	}
}

// apply does what planMailRecords decided to a copy of the zone.
func apply(zone, del, upd, add []cp4.Record) []cp4.Record {
	gone := map[int]bool{}
	for _, r := range del {
		gone[r.ID] = true
	}
	var out []cp4.Record
	next := 100
	for _, r := range zone {
		if gone[r.ID] {
			continue
		}
		for _, u := range upd {
			if u.ID == r.ID {
				r = u
			}
		}
		out = append(out, r)
	}
	for _, r := range add {
		next++
		r.ID = next
		out = append(out, r)
	}
	return out
}

func keys(rs []cp4.Record) []string {
	var out []string
	for _, r := range rs {
		out = append(out, recordKey(r))
	}
	sort.Strings(out)
	return out
}

func TestPlanMailRecords(t *testing.T) {
	spf := "v=spf1 +a +mx include:_spf.xenius.be ~all"
	zone := cpanelZone()
	del, upd, add := planMailRecords(testMailDNS(), zone, cp4Published(), spf, "")
	after := apply(zone, del, upd, add)
	got := strings.Join(keys(after), "\n")
	for _, want := range []string{
		"MX||smtp1.xenius.be|10", "MX||smtp2.xenius.be|20",
		"TXT||" + spf + "|0", "TXT||google-site-verification=abc|0",
		"SRV|_autodiscover._tcp|0 5 443 autodiscover.level27.eu|0",
		"CNAME|autoconfig|autodiscover.level27.eu|0",
		"CNAME|mail|mail.xenius.be|0", "CNAME|imap|mail.xenius.be|0", "CNAME|smtp|mail.xenius.be|0", "CNAME|pop|mail.xenius.be|0",
		"CNAME|webmail|webmail.xenius.be|0",
		"TXT|level27-cp4._domainkey|v=DKIM1;h=sha256;k=rsa;p=CP4KEY|0",
		"TXT|default._domainkey|v=DKIM1; k=rsa; p=CPANEL|0", // another sender's key stays
		"TXT|_dmarc|v=DMARC1; p=none;|0",
		"A||194.32.155.74|0", "A|www|194.32.155.74|0", "A|cpanel|185.59.17.20|0", // not mail: untouched
	} {
		if !strings.Contains(got, want) {
			t.Errorf("after the switch the zone lacks %q:\n%s", want, got)
		}
	}
	for _, gone := range []string{"mail.example.be", "A|mail|", "A|autodiscover|", "A|autoconfig|", "cpanelemaildiscovery", "smtp1.level27.eu", "_spf.level27.be"} {
		if strings.Contains(got, gone) {
			t.Errorf("after the switch the zone still has %q:\n%s", gone, got)
		}
	}
	if len(upd) != 1 || upd[0].ID != 2 {
		t.Errorf("the SPF record must be updated in place: %+v", upd)
	}
	// A second switch changes nothing.
	if d, u, a := planMailRecords(testMailDNS(), after, cp4Published(), spf, ""); len(d)+len(u)+len(a) != 0 {
		t.Errorf("not idempotent: del %v upd %v add %v", d, u, a)
	}

	// Undo: the records the switch owns go back to the snapshot.
	var snap, owned []cp4.Record
	for _, r := range zone {
		if switchOwns(r) {
			snap = append(snap, r)
		}
	}
	for _, r := range after {
		if switchOwns(r) {
			owned = append(owned, r)
		}
	}
	added, removed := diffRecords(snap, owned)
	restored := apply(after, added, nil, removed)
	if strings.Join(keys(restored), "\n") != strings.Join(keys(zone), "\n") {
		t.Errorf("undo does not give the zone back:\n%s\nwant\n%s", strings.Join(keys(restored), "\n"), strings.Join(keys(zone), "\n"))
	}
}

func TestPlanMailRecordsKeepsDMARCAndAddsSPF(t *testing.T) {
	zone := []cp4.Record{{ID: 1, Type: "TXT", Name: "_dmarc", Content: "v=DMARC1; p=reject;"}, {ID: 2, Type: "MX", Content: "mail.example.be.", Priority: 0}}
	del, upd, add := planMailRecords(testMailDNS(), zone, cp4Published(), "v=spf1 a mx include:_spf.xenius.be ?all", "")
	after := strings.Join(keys(apply(zone, del, upd, add)), "\n")
	if !strings.Contains(after, "TXT|_dmarc|v=DMARC1; p=reject;|0") || strings.Contains(after, "p=none") {
		t.Errorf("the customer's DMARC must stay:\n%s", after)
	}
	if !strings.Contains(after, "TXT||v=spf1 a mx include:_spf.xenius.be ?all|0") {
		t.Errorf("a zone without SPF gets one:\n%s", after)
	}
}

func TestWorkingDaysUntil(t *testing.T) {
	fri := time.Date(2026, 12, 4, 15, 0, 0, 0, time.UTC)
	if n := WorkingDaysUntil(fri, time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)); n != 4 {
		t.Errorf("Friday to the next Friday 09:00: %d working days", n)
	}
	if n := WorkingDaysUntil(fri, time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)); n != 5 {
		t.Errorf("Friday to Monday after next: %d", n)
	}
}

func TestSwitchOwns(t *testing.T) {
	for _, c := range []struct {
		r    cp4.Record
		want bool
	}{
		{cp4.Record{Type: "MX"}, true},
		{cp4.Record{Type: "TXT", Content: "v=spf1 a ~all"}, true},
		{cp4.Record{Type: "TXT", Content: "google-site-verification=x"}, false},
		{cp4.Record{Type: "A"}, false},
		{cp4.Record{Type: "A", Name: "mail"}, true},
		{cp4.Record{Type: "A", Name: "cpanel"}, false},
		{cp4.Record{Type: "TXT", Name: "x._domainkey"}, true},
		{cp4.Record{Type: "MX", Name: "sub"}, false},
	} {
		if switchOwns(c.r) != c.want {
			t.Errorf("switchOwns(%+v) = %v", c.r, !c.want)
		}
	}
}

// With the mail proxy, mail. points at it; imap., smtp. and pop. stay on
// the client host.
func TestPlanMailRecordsWithProxy(t *testing.T) {
	_, _, add := planMailRecords(testMailDNS(), nil, nil, "v=spf1 a mx include:_spf.xenius.be ?all", "mailproxy.xenius.be")
	got := map[string]string{}
	for _, r := range add {
		if r.Type == "CNAME" {
			got[r.Name] = r.Content
		}
	}
	if got["mail"] != "mailproxy.xenius.be." || got["imap"] != dot(testMailDNS().ClientHost) || got["smtp"] != dot(testMailDNS().ClientHost) {
		t.Errorf("CNAMEs with the proxy: %v", got)
	}
	_, _, add = planMailRecords(testMailDNS(), nil, nil, "v=spf1 a mx include:_spf.xenius.be ?all", "")
	for _, r := range add {
		if r.Type == "CNAME" && r.Name == "mail" && r.Content != dot(testMailDNS().ClientHost) {
			t.Errorf("without the proxy mail. goes to the client host: %+v", r)
		}
	}
}
