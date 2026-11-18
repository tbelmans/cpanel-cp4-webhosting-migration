package dnscheck

import (
	"reflect"
	"testing"
)

func TestClassify(t *testing.T) {
	x := []string{"ns1.xenius.be", "NS2.xenius.be."}
	cases := []struct {
		ns              []string
		xenius, partial bool
		want            []string
	}{
		{[]string{"ns2.xenius.be.", "ns1.xenius.be"}, true, false, []string{"ns1.xenius.be", "ns2.xenius.be"}},
		{[]string{"ns1.cloudflare.com", "ns2.cloudflare.com"}, false, false, []string{"ns1.cloudflare.com", "ns2.cloudflare.com"}},
		{[]string{"ns1.xenius.be", "ns1.other.net"}, false, true, []string{"ns1.other.net", "ns1.xenius.be"}},
		// Two of three are enough.
		{[]string{"ns1.xenius.be", "ns2.xenius.be", "ns1.other.net"}, true, true, []string{"ns1.other.net", "ns1.xenius.be", "ns2.xenius.be"}},
		// A single nameserver must be Xenius'.
		{[]string{"ns1.xenius.be"}, true, false, []string{"ns1.xenius.be"}},
		{nil, false, false, nil},
	}
	for _, c := range cases {
		r := Classify(c.ns, x, 2)
		if r.IsXenius != c.xenius || r.Partial != c.partial || !reflect.DeepEqual(r.Nameservers, c.want) {
			t.Errorf("Classify(%v) = %+v", c.ns, r)
		}
	}
}
