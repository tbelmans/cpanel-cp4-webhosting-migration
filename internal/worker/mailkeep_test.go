package worker

import (
	"strings"
	"testing"

	"github.com/xenius/cpanel-migration/internal/cp4"
)

func describe(cs []recordChange) string {
	var b []string
	for _, c := range cs {
		switch {
		case c.Old != nil && c.New != nil:
			b = append(b, "update "+c.Old.Type+" "+orAt(c.Old.Name)+" "+c.Old.Content+" → "+c.New.Content)
		case c.Old != nil:
			b = append(b, "delete "+c.Old.Type+" "+orAt(c.Old.Name)+" "+c.Old.Content)
		default:
			b = append(b, "create "+c.New.Type+" "+orAt(c.New.Name)+" "+c.New.Content)
		}
	}
	return strings.Join(b, "; ")
}

func TestKeepMail(t *testing.T) {
	moving := []string{"example.be", "www.example.be"}
	cases := []struct {
		name    string
		records []cp4.Record
		want    string
	}{
		{"MX to the apex: MX to mail., which gets an A", []cp4.Record{
			{Type: "A", Name: "", Content: "185.59.17.49"},
			{Type: "MX", Name: "", Content: "example.be.", Priority: 0},
		}, "update MX @ example.be. → mail.example.be.; create A mail 185.59.17.49"},
		{"MX to mail, mail a CNAME to the apex: the CNAME becomes an A", []cp4.Record{
			{Type: "MX", Name: "", Content: "mail.example.be.", Priority: 10},
			{Type: "CNAME", Name: "mail", Content: "example.be."},
			{Type: "CNAME", Name: "webmail", Content: "example.be."},
		}, "delete CNAME mail example.be.; create A mail 185.59.17.49; delete CNAME webmail example.be.; create A webmail 185.59.17.49"},
		{"MX elsewhere: nothing", []cp4.Record{
			{Type: "MX", Name: "", Content: "aspmx.l.google.com.", Priority: 1},
			{Type: "A", Name: "mail", Content: "185.59.17.49"},
		}, ""},
		{"MX to mail with its own A: nothing", []cp4.Record{
			{Type: "MX", Name: "", Content: "mail.example.be.", Priority: 0},
			{Type: "A", Name: "mail", Content: "185.59.17.49"},
		}, ""},
		{"MX to www: rerouted, mail A kept", []cp4.Record{
			{Type: "MX", Name: "", Content: "www.example.be.", Priority: 0},
			{Type: "A", Name: "mail", Content: "185.59.17.50"},
		}, "update MX @ www.example.be. → mail.example.be."},
	}
	for _, c := range cases {
		got := describe(keepMail(c.records, "example.be", "", "185.59.17.49", moving, 300))
		if got != c.want {
			t.Errorf("%s\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}

func TestKeepMailSubdomain(t *testing.T) {
	// shop.example.be moves; its MX points at itself.
	recs := []cp4.Record{{Type: "MX", Name: "shop", Content: "shop.example.be.", Priority: 0}}
	got := describe(keepMail(recs, "example.be", "shop", "185.59.17.49", []string{"shop.example.be", "www.shop.example.be"}, 300))
	if got != "update MX shop shop.example.be. → mail.shop.example.be.; create A mail.shop 185.59.17.49" {
		t.Errorf("got %s", got)
	}
}

func TestChangesText(t *testing.T) {
	moving := []string{"c-tunes.be", "www.c-tunes.be"}
	cases := []struct {
		name    string
		records []cp4.Record
		want    string
	}{
		{"MX to the apex, mail a CNAME to the apex", []cp4.Record{
			{Type: "A", Name: "", Content: "185.59.17.113"},
			{Type: "MX", Name: "", Content: "c-tunes.be.", Priority: 0},
			{Type: "CNAME", Name: "mail", Content: "c-tunes.be."},
		}, "mail.c-tunes.be A 185.59.17.113 instead of the CNAME to c-tunes.be., c-tunes.be MX 0 mail.c-tunes.be. instead of c-tunes.be."},
		{"MX to the apex, no mail name", []cp4.Record{
			{Type: "A", Name: "", Content: "185.59.17.113"},
			{Type: "MX", Name: "", Content: "c-tunes.be.", Priority: 10},
		}, "c-tunes.be MX 10 mail.c-tunes.be. instead of c-tunes.be., mail.c-tunes.be A 185.59.17.113"},
		{"mail already elsewhere: nothing", []cp4.Record{
			{Type: "A", Name: "", Content: "185.59.17.113"},
			{Type: "MX", Name: "", Content: "mx.example.net.", Priority: 10},
		}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := changesText(keepMail(c.records, "c-tunes.be", "", "185.59.17.113", moving, 300), "c-tunes.be")
			if got != c.want {
				t.Errorf("got  %q\nwant %q", got, c.want)
			}
		})
	}
}
