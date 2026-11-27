package worker

import (
	"net/http"
	"testing"
	"time"
)

func TestOnlyTarget(t *testing.T) {
	ips := []string{"194.32.155.74", "2a02:5b41:0004:0440:0000:0000:0000:0074"}
	cases := []struct {
		name    string
		answers [][]string
		want    bool
	}{
		{"no nameserver answers", nil, false},
		{"all on the target", [][]string{{"194.32.155.74"}, {"194.32.155.74", "2a02:5b41:4:440::74"}}, true},
		{"one nameserver still gives the old address", [][]string{{"194.32.155.74"}, {"185.59.17.106"}}, false},
		{"an AAAA left on the old server", [][]string{{"194.32.155.74", "2a02:1::1"}}, false},
	}
	for _, c := range cases {
		if got := onlyTarget(c.answers, ips); got != c.want {
			t.Errorf("%s: onlyTarget = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestBillingEnd(t *testing.T) {
	d, _ := time.Parse("2006-01-02", "2027-05-08")
	got := billingEnd(d)
	if got.Unix() != 1809777600 || got.UTC().Format(time.RFC3339) != "2027-05-08T12:00:00Z" {
		t.Fatalf("billingEnd = %d %s", got.Unix(), got.UTC().Format(time.RFC3339))
	}
}

func TestSameContent(t *testing.T) {
	for _, c := range []struct {
		typ, have, want string
		same            bool
	}{
		{"AAAA", "2a02:5b41:4:440::74", "2a02:5b41:0004:0440:0000:0000:0000:0074", true},
		{"AAAA", "2a02:5b41:4:440::75", "2a02:5b41:0004:0440:0000:0000:0000:0074", false},
		{"A", "194.32.155.74", "194.32.155.74", true},
		{"A", "185.59.17.106", "194.32.155.74", false},
		{"CNAME", "a.example.", "a.example.", true},
		{"AAAA", "not an address", "2a02::1", false},
	} {
		if got := sameContent(c.typ, c.have, c.want); got != c.same {
			t.Errorf("sameContent(%s, %q, %q) = %v, want %v", c.typ, c.have, c.want, got, c.same)
		}
	}
}

func TestPointsAway(t *testing.T) {
	ours := []string{"185.59.17.106", "194.32.155.74", "2a02:5b41:0004:0440:0000:0000:0000:0074"}
	for _, c := range []struct {
		name    string
		answers [][]string
		away    bool
	}{
		{"elsewhere", [][]string{{"76.76.21.21"}, {"76.76.21.21"}}, true},
		{"on cPanel", [][]string{{"185.59.17.106"}, {"185.59.17.106"}}, false},
		{"www still on cPanel", [][]string{{"76.76.21.21"}, {"185.59.17.106"}}, false},
		{"already on CP4", [][]string{{"194.32.155.74", "2a02:5b41:4:440::74"}}, false},
		{"does not resolve", [][]string{{}, {"76.76.21.21"}}, false},
		{"no www", [][]string{{"76.76.21.21"}, {}}, true},
	} {
		if _, away := pointsAway(c.answers, ours); away != c.away {
			t.Errorf("%s: away = %v, want %v", c.name, away, c.away)
		}
	}
}

func TestProxyHeaders(t *testing.T) {
	if !proxyHeaders(http.Header{"Server": {"cloudflare"}}) || !proxyHeaders(http.Header{"Cf-Ray": {"x"}}) {
		t.Error("Cloudflare not recognised")
	}
	if proxyHeaders(http.Header{"Server": {"Apache"}}) {
		t.Error("Apache taken for a proxy")
	}
}
