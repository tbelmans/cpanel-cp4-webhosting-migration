package worker

import (
	"net"
	"net/netip"
	"reflect"
	"testing"
)

func TestBestMX(t *testing.T) {
	cases := []struct {
		name    string
		records []*net.MX
		want    []string
	}{
		{"no MX: the domain itself", nil, []string{"example.be"}},
		{"one", []*net.MX{{Host: "mail.example.be.", Pref: 0}}, []string{"mail.example.be"}},
		{"backup MX is not where mail goes first", []*net.MX{{Host: "backup.spam.net.", Pref: 20}, {Host: "Mail.Example.be.", Pref: 10}}, []string{"mail.example.be"}},
		{"two with the same preference", []*net.MX{{Host: "b.mx.net.", Pref: 5}, {Host: "a.mx.net.", Pref: 5}, {Host: "a.mx.net.", Pref: 5}, {Host: "c.mx.net.", Pref: 9}}, []string{"a.mx.net", "b.mx.net"}},
	}
	for _, c := range cases {
		if got := bestMX(c.records, "example.be"); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestServerAddrsAndAnyOf(t *testing.T) {
	// What the server reports, what its config name resolves to, and that name itself.
	server := serverAddrs([]string{"185.59.17.106", "10.0.0.8", "2a02:5b41:0:0::106", "127.0.0.1", "185.59.17.106", "not-an-address"}, "web8.example.be")
	want := []netip.Addr{netip.MustParseAddr("185.59.17.106"), netip.MustParseAddr("10.0.0.8"), netip.MustParseAddr("2a02:5b41::106")}
	if !reflect.DeepEqual(server, want) {
		t.Fatalf("server addresses: %v", server)
	}
	if got := serverAddrs(nil, "185.59.17.21"); len(got) != 1 {
		t.Errorf("a config host that is an address: %v", got)
	}
	for _, c := range []struct {
		addrs []string
		here  bool
	}{
		{[]string{"185.59.17.106"}, true},
		{[]string{"142.250.1.27", "2a02:5b41:0000:0000:0000:0000:0000:0106"}, true}, // the same IPv6 address written out
		{[]string{"::ffff:185.59.17.106"}, true},                                    // IPv4 mapped
		{[]string{"142.250.1.27", "2a00:1450::1b"}, false},
		{nil, false},
		{[]string{"garbage"}, false},
	} {
		if got := anyOf(c.addrs, server); got != c.here {
			t.Errorf("anyOf(%v) = %v", c.addrs, got)
		}
	}
}
