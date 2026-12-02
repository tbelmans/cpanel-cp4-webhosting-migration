package source

import (
	"reflect"
	"testing"
)

func TestMergeSPF(t *testing.T) {
	ips := []string{"185.59.17.20", "2a02:1:2::20"}
	hosts := []string{"web8.hostedby.eu"}
	for _, c := range []struct {
		old, want string
		removed   []string
		lookups   int
	}{
		{"v=spf1 +a +mx ip4:185.59.17.20 ~all", "v=spf1 +a +mx include:_spf.level27.be ~all", []string{"ip4:185.59.17.20"}, 3},
		{"v=spf1 a mx ip4:185.59.17.20/32 ip6:2a02:1:2::20 include:spf.protection.outlook.com -all",
			"v=spf1 a mx include:spf.protection.outlook.com include:_spf.level27.be -all", []string{"ip4:185.59.17.20/32", "ip6:2a02:1:2::20"}, 4},
		{"v=spf1 include:web8.hostedby.eu a:web8.hostedby.eu ip4:185.59.17.0/24 ?all",
			"v=spf1 ip4:185.59.17.0/24 include:_spf.level27.be ?all", []string{"include:web8.hostedby.eu", "a:web8.hostedby.eu"}, 1},
		{"v=spf1 include:_spf.level27.be ~all", "v=spf1 include:_spf.level27.be ~all", nil, 1},
		{"v=spf1 mx redirect=_spf.example.be", "v=spf1 mx redirect=_spf.example.be include:_spf.level27.be", nil, 3},
	} {
		got := MergeSPF(c.old, ips, hosts, "_spf.level27.be")
		if got.Record != c.want || !reflect.DeepEqual(got.Removed, c.removed) || got.Lookups != c.lookups || got.Created {
			t.Errorf("%q:\n got  %+v\n want %q removed %v lookups %d", c.old, got, c.want, c.removed, c.lookups)
		}
		if got.Changed != (c.want != c.old) {
			t.Errorf("%q: changed = %v", c.old, got.Changed)
		}
	}
	if got := MergeSPF("", ips, hosts, "_spf.level27.be."); !got.Created || got.Record != "v=spf1 a mx include:_spf.level27.be ?all" {
		t.Errorf("no record: %+v", got)
	}
	for txt, want := range map[string]bool{`"v=spf1 a ~all"`: true, "v=spf1": true, "v=spf10 x": false, "google-site-verification=x": false} {
		if IsSPF(txt) != want {
			t.Errorf("IsSPF(%q) = %v", txt, !want)
		}
	}
}
