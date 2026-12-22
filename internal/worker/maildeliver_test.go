package worker

import (
	"net"
	"strings"
	"testing"
)

func TestDeliveryProblems(t *testing.T) {
	web := map[string]bool{"185.3.217.25": true}
	dns := map[string][]string{
		"bakkerputs.be":      {"185.3.217.25"},
		"mail.bakkerputs.be": {"185.3.217.25"},
		"fixed.be":           {"185.3.217.25"},
		"mail.fixed.be":      {"185.59.17.10"},
		"smtp1.xenius.be":    {"194.0.0.1"},
		"noaddr.be":          {"185.3.217.25"},
	}
	addrsOf := func(h string) []string { return dns[h] }
	mx := func(host string, pref uint16) *net.MX { return &net.MX{Host: host, Pref: pref} }

	cases := []struct {
		name    string
		domain  string
		records []*net.MX
		none    bool
		mail    bool
		want    []string // substrings, one per problem, in order
	}{
		{"apex MX on the CP4 web server", "bakkerputs.be", []*net.MX{mx("bakkerputs.be.", 0)}, false, true,
			[]string{"MX bakkerputs.be (preference 0) leads to 185.3.217.25", "mail.bakkerputs.be leads to 185.3.217.25"}},
		{"MX on mail. with its own A", "fixed.be", []*net.MX{mx("mail.fixed.be.", 0)}, false, true, nil},
		{"moved to the new mail servers", "fixed.be", []*net.MX{mx("smtp1.xenius.be.", 10)}, false, true, nil},
		{"no MX, apex on CP4, takes mail", "noaddr.be", nil, true, true, []string{"no MX record, so its mail goes to its own address 185.3.217.25"}},
		{"no MX, apex on CP4, a site's name only", "noaddr.be", nil, true, false, nil},
		{"no MX, no address", "gone.be", nil, true, true, nil},
		{"null MX", "bakkerputs.be", []*net.MX{mx(".", 0)}, false, true, []string{"mail.bakkerputs.be leads to"}},
		{"no MX host resolves", "fixed.be", []*net.MX{mx("mx1.nowhere.be.", 10), mx("mx2.nowhere.be.", 20)}, false, true,
			[]string{"none of its MX hosts (mx1.nowhere.be, mx2.nowhere.be) has an address"}},
		{"one of two resolves", "fixed.be", []*net.MX{mx("mx1.nowhere.be.", 10), mx("smtp1.xenius.be.", 20)}, false, true, nil},
		{"backup MX on the web server", "fixed.be", []*net.MX{mx("smtp1.xenius.be.", 10), mx("bakkerputs.be.", 20)}, false, false,
			[]string{"MX bakkerputs.be (preference 20)"}},
	}
	for _, c := range cases {
		got := deliveryProblems(c.domain, c.records, c.none, c.mail, addrsOf, web)
		if len(got) != len(c.want) {
			t.Errorf("%s: got %q, want %d problem(s)", c.name, got, len(c.want))
			continue
		}
		for i, w := range c.want {
			if !strings.Contains(got[i], w) {
				t.Errorf("%s: problem %d is %q, want it to contain %q", c.name, i, got[i], w)
			}
		}
	}
}
